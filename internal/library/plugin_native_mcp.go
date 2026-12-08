package library

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/yetone/magpie/internal/gateway"
)

const nativeMCPDir = ".native-mcp"

type nativeMCPFiles map[string]map[string]any

// nativeMCP renders only the marketplace's copy of a plugin. The original
// declaration keeps its key and options; the gateway, not the plugin cache,
// holds Magpie's OAuth token. Cowork's separate marketplace is not changed.
func (l *Library) nativeMCP(b *Plugin) nativeMCPFiles {
	base := gateway.URL()
	if !loopbackBase(base) {
		return nil
	}
	// Use the importer's name mapping, not a guess from the plugin's key:
	// a Library name can have been changed to avoid a collision.
	type relay struct{ upstream, local string }
	relays := map[string][]relay{}
	for key, names := range b.MCPNames {
		for _, name := range names {
			s := l.server(name)
			if s == nil || s.Bundle != b.Name || s.Transport != "http" || s.Plugin != "" {
				continue
			}
			relays[key] = append(relays[key], relay{s.URL, through(s, base).URL})
		}
	}
	if len(relays) == 0 {
		return nil
	}
	patch := func(doc map[string]any) (changed bool) {
		servers, ok := doc["mcpServers"].(map[string]any)
		if !ok {
			servers = doc
		}
		for key, raw := range servers {
			cfg, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			switch plStr(cfg["type"]) {
			case "", "http", "streamable-http":
			default:
				continue
			}
			upstream := pluginSub(b.Name)(plStr(cfg["url"]))
			var local string
			for _, r := range relays[pluginSlug(key)] {
				if r.upstream != upstream {
					continue
				}
				if local != "" && local != r.local {
					local = "" // ambiguous declaration: don't borrow either login
					break
				}
				local = r.local
			}
			if local == "" || local == upstream {
				continue
			}
			cfg["url"] = local
			for _, field := range []string{"headers", "http_headers", "env_http_headers"} {
				if headers, ok := cfg[field].(map[string]any); ok {
					for k := range headers {
						if strings.EqualFold(k, "Authorization") {
							delete(headers, k)
						}
					}
					if len(headers) == 0 {
						delete(cfg, field)
					}
				}
			}
			delete(cfg, "bearer_token_env_var")
			changed = true
		}
		return changed
	}

	root := realDir(pluginDir(b.Name))
	files := nativeMCPFiles{}
	read := func(name string) (string, map[string]any) {
		p, ok := inside(root, name)
		if !ok {
			return "", nil
		}
		// Don't rewrite through a symlink (including a symlinked parent).
		// That could patch the original or a file outside the plugin.
		if real, err := filepath.EvalSymlinks(p); err != nil || real != p {
			return "", nil
		}
		if info, err := os.Stat(p); err != nil || !info.Mode().IsRegular() {
			return "", nil
		}
		rel, _ := filepath.Rel(root, p)
		doc, _ := readJSONFile(p)
		return rel, doc
	}
	patchFile := func(name string) {
		if rel, doc := read(name); doc != nil && patch(doc) {
			files[rel] = doc
		}
	}
	patchFile(".mcp.json")
	if rel, manifest := read(".claude-plugin/plugin.json"); manifest != nil {
		for _, item := range manifestList(manifest["mcpServers"]) {
			switch v := item.(type) {
			case string:
				patchFile(v)
			case map[string]any:
				if patch(v) {
					files[rel] = manifest
				}
			}
		}
	}
	return files
}

// nativeMCPSource is the immutable relative path of a rendered plugin. It
// changes when the source files or their relayed declarations change, but
// not when Magpie renews or switches the account behind the same endpoint.
func nativeMCPSource(b *Plugin, files nativeMCPFiles) string {
	data, _ := json.Marshal(files) // decoded JSON and strings only
	h := sha256.New()
	h.Write([]byte(nativeToken(b)))
	h.Write(data)
	return "./" + nativeMCPDir + "/" + b.Name + "/" + fmt.Sprintf("%x", h.Sum(nil))
}

func renderNativeMCP(b *Plugin, source string, files nativeMCPFiles) error {
	dst := filepath.Join(pluginsDir(), filepath.FromSlash(source))
	if isFile(filepath.Join(dst, ".claude-plugin", "plugin.json")) {
		return nil
	}
	parent := filepath.Dir(dst)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(realDir(parent), ".stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := copyDir(realDir(pluginDir(b.Name)), stage); err != nil {
		return err
	}
	for rel, doc := range files {
		data, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return err
		}
		p := filepath.Join(stage, rel)
		if real, err := filepath.EvalSymlinks(p); err != nil || real != p {
			return fmt.Errorf("plugin's MCP declaration moved while copying: %s", rel)
		}
		if err := os.WriteFile(p, append(data, '\n'), 0o600); err != nil {
			return err
		}
	}
	if err := os.Rename(stage, dst); err != nil && !isFile(filepath.Join(dst, ".claude-plugin", "plugin.json")) {
		return err
	}
	return nil
}

// Prune only complete generated variants after all installations succeeded.
// A failed installation may still be using an older copy of the marketplace.
func pruneNativeMCP(sources map[string]string) error {
	root := filepath.Join(pluginsDir(), nativeMCPDir)
	plugins, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, p := range plugins {
		if !p.IsDir() {
			continue
		}
		dir := filepath.Join(root, p.Name())
		versions, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, v := range versions {
			if !v.IsDir() || len(v.Name()) != sha256.Size*2 || strings.Trim(v.Name(), "0123456789abcdef") != "" || filepath.Base(sources[p.Name()]) == v.Name() {
				continue
			}
			if err := os.RemoveAll(filepath.Join(dir, v.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
