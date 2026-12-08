package library

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/mcpauth"
	"github.com/yetone/magpie/internal/mcpauth/mcpauthtest"
	"github.com/yetone/magpie/internal/settings"
)

func TestNativePluginMCPFollowsLibrarySignIn(t *testing.T) {
	h := sandbox(t)
	pluginAgents(t, h)
	src := filepath.Join(t.TempDir(), "acme")
	writePlugin(t, src)
	const upstream = "https://example.test/mcp?mode=read"
	const manifest = `{"name":"acme-kit","version":"1.2.0","mcpServers":["./extra.json",{"inline":{"type":"http","url":"https://example.test/inline"}}]}`
	const primary = `{"mcpServers":{"acme-db":{"type":"http","url":"` + upstream + `","headers":{"authorization":"${VENDOR_TOKEN}","X-Client":"acme"}},"local":{"command":"acme"},"sse":{"type":"sse","url":"https://example.test/sse"}}}`
	const extra = `{"by-file":{"type":"http","url":"https://example.test/file"},"unsigned":{"type":"http","url":"https://example.test/unsigned"}}`
	write(t, filepath.Join(src, ".claude-plugin/plugin.json"), manifest)
	write(t, filepath.Join(src, ".mcp.json"), primary)
	write(t, filepath.Join(src, "extra.json"), extra)
	// A collision in the Library must not change the plugin's tool names or
	// bind the original key to somebody else's sign-in.
	write(t, path(), `{"mcp":[{"name":"acme-db","transport":"http","url":"https://example.test/another","agents":[]}]}`)
	ok(t)(InstallPlugins(src, nil, []string{"claude"}))
	lib, err := load()
	if err != nil {
		t.Fatal(err)
	}
	bundle := lib.plugin("acme-kit")
	names := bundle.MCPNames
	name := names["acme-db"][0]
	if name == "acme-db" {
		t.Fatal("the Library name did not collide")
	}
	var delivered string
	fake := nativeAgents(t, h)
	ran := nativeOn(t, func(agent string, args []string) error {
		if agent == "claude" && slices.Equal(args, []string{"plugin", "install", "acme-kit@magpie-library"}) {
			var market struct {
				Plugins []struct{ Name, Source string }
			}
			if err := json.Unmarshal([]byte(read(t, filepath.Join(pluginsDir(), ".claude-plugin/marketplace.json"))), &market); err != nil {
				t.Fatal(err)
			}
			for _, p := range market.Plugins {
				if p.Name == "acme-kit" {
					delivered = filepath.Join(pluginsDir(), p.Source)
				}
			}
		}
		return fake(agent, args)
	})
	ok(t)(Sync())
	if got := read(t, filepath.Join(delivered, ".mcp.json")); got != primary {
		t.Fatalf("unsigned installation did not use original MCP: %s", got)
	}

	signins := map[string]mcpauth.Record{}
	for _, key := range []string{"acme-db", "by-file", "inline", "sse"} {
		n := names[key][0]
		signins[n] = mcpauth.Record{URL: lib.server(n).URL, Access: "placeholder-oauth-token"}
	}
	// Even a sign-in with the same name is not shared with a different URL.
	signins[names["unsigned"][0]] = mcpauth.Record{URL: "https://example.test/different", Access: "placeholder-oauth-token"}
	data, err := json.Marshal(signins)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(settings.Dir(), "mcp-signins.json"), string(data))
	*ran = nil
	mcpauth.Changed(name)
	if !slices.Contains(*ran, "claude plugin install acme-kit@magpie-library") {
		t.Fatalf("sign-in did not refresh the native plugin: %v", *ran)
	}
	config := read(t, filepath.Join(delivered, ".mcp.json"))
	for _, want := range []string{`"acme-db"`, gateway.URL() + "/mcp/" + name, `"X-Client"`, `"local"`, `"command"`, `https://example.test/sse`} {
		if !strings.Contains(config, want) {
			t.Errorf("native MCP missing %q: %s", want, config)
		}
	}
	for _, forbidden := range []string{upstream, "VENDOR_TOKEN", "placeholder-oauth-token"} {
		if strings.Contains(config, forbidden) {
			t.Errorf("native MCP contains %q: %s", forbidden, config)
		}
	}
	for file, key := range map[string]string{"extra.json": "by-file", ".claude-plugin/plugin.json": "inline"} {
		if got := read(t, filepath.Join(delivered, file)); !strings.Contains(got, gateway.URL()+"/mcp/"+names[key][0]) {
			t.Errorf("%s did not relay %s: %s", file, key, got)
		}
	}
	if got := read(t, filepath.Join(delivered, "extra.json")); !strings.Contains(got, "https://example.test/unsigned") {
		t.Errorf("unsigned sibling did not keep its original URL: %s", got)
	}
	for file, want := range map[string]string{".mcp.json": primary, "extra.json": extra, ".claude-plugin/plugin.json": manifest, "hooks/hooks.json": read(t, filepath.Join(src, "hooks/hooks.json"))} {
		if got := read(t, filepath.Join(pluginDir("acme-kit"), file)); got != want {
			t.Errorf("source copy of %s was rewritten", file)
		}
	}
	if got, want := read(t, filepath.Join(delivered, "hooks/hooks.json")), read(t, filepath.Join(src, "hooks/hooks.json")); got != want {
		t.Error("native copy lost its original hooks")
	}
	fromSignedIn := delivered
	*ran = nil
	refreshed := signins[name]
	refreshed.Access = "refreshed-placeholder"
	signins[name] = refreshed
	data, err = json.Marshal(signins)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(settings.Dir(), "mcp-signins.json"), string(data))
	mcpauth.Changed(name)
	if len(*ran) != 0 {
		t.Errorf("rotating the token behind the same relay reinstalled the plugin: %v", *ran)
	}
	if err := mcpauth.SignOut(name); err != nil {
		t.Fatal(err)
	}
	config = read(t, filepath.Join(delivered, ".mcp.json"))
	if !strings.Contains(config, upstream) || !strings.Contains(config, "VENDOR_TOKEN") || strings.Contains(config, gateway.URL()+"/mcp/"+name) {
		t.Errorf("sign-out did not restore the original native declaration: %s", config)
	}
	if _, err := os.Stat(fromSignedIn); !os.IsNotExist(err) {
		t.Errorf("previous generated variant was not cleaned up: %v", err)
	}
}

func TestNativePluginMCPCallsThroughGateway(t *testing.T) {
	h := sandbox(t)
	pluginAgents(t, h)
	fake := mcpauthtest.New(t)
	fake.Tools = []string{"read_example"}
	gw := httptest.NewServer(gateway.New().Handler())
	t.Cleanup(gw.Close)
	t.Setenv("MAGPIE_ADDR", strings.TrimPrefix(gw.URL, "http://"))

	src := filepath.Join(t.TempDir(), "acme")
	writePlugin(t, src)
	upstream := fake.URL + "?mode=read"
	write(t, filepath.Join(src, ".mcp.json"), fmt.Sprintf(`{"mcpServers":{"acme-db":{"type":"http","url":%q,"headers":{"Authorization":"${NOT_IN_ENV}","X-Team":"acme"}}}}`, upstream))
	ok(t)(InstallPlugins(src, nil, []string{"claude"}))
	ok(t)(SetMCPHub(true))
	nativeOn(t, nativeAgents(t, h))
	ok(t)(Sync())
	lib, err := load()
	if err != nil {
		t.Fatal(err)
	}
	name := lib.plugin("acme-kit").MCPNames["acme-db"][0]
	mcpauthtest.SignIn(t, name, upstream)

	var market struct {
		Plugins []struct{ Name, Source string }
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(pluginsDir(), ".claude-plugin/marketplace.json"))), &market); err != nil {
		t.Fatal(err)
	}
	var source string
	for _, plugin := range market.Plugins {
		if plugin.Name == "acme-kit" {
			source = plugin.Source
		}
	}
	var installed struct {
		MCPServers map[string]struct {
			URL     string
			Headers map[string]string
		}
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(pluginsDir(), source, ".mcp.json"))), &installed); err != nil {
		t.Fatal(err)
	}
	mcp := installed.MCPServers["acme-db"]
	if mcp.URL != gw.URL+"/mcp/"+name || mcp.Headers["Authorization"] != "" {
		t.Fatalf("native MCP did not select the credential-free loopback URL: %s", mcp.URL)
	}
	if slices.ContainsFunc(hubServers("claude"), func(s *Server) bool { return s.Name == name }) {
		t.Fatal("native MCP was also published by the Code Hub")
	}

	call := func(rpc, session string) (string, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, mcp.URL, strings.NewReader(rpc))
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range mcp.Headers {
			req.Header.Set(name, value)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		resp, err := gw.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("native call: HTTP %d: %s (%v)", resp.StatusCode, body, err)
		}
		return string(body), resp.Header.Get("Mcp-Session-Id")
	}
	_, session := call(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`, "")
	if session == "" {
		t.Fatal("the relay lost the MCP session ID")
	}
	body, _ := call(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, session)
	if !strings.Contains(body, `"name":"read_example"`) {
		t.Fatalf("native discovery did not return the signed-in server's tools: %s", body)
	}
	// Refuse the old access token: the gateway refreshes it without a new
	// client login or an installed URL change.
	fake.Revoke()
	body, _ = call(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read_example","arguments":{}}}`, session)
	if !strings.Contains(body, `"text":"ok"`) || fake.Refreshed != 1 {
		t.Fatalf("native call did not survive token expiry: %s (refreshes: %d)", body, fake.Refreshed)
	}
	if fake.Seen.Get("X-Team") != "acme" || fake.SeenQuery != "mode=read" || !slices.Contains(fake.Calls, "POST tools/call "+session) {
		t.Fatal("relay did not preserve the upstream query, custom header and session")
	}
}
