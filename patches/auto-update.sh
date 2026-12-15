#!/usr/bin/env bash
set -euo pipefail

# Automatically update ~/.local/bin/magpie from upstream origin/main
# with local patches in patches/ applied and tested in a clean worktree.

SCRIPT_PATH="$(readlink -f "${BASH_SOURCE[0]}")"
REPO_DIR="$(cd "$(dirname "$SCRIPT_PATH")/.." && pwd)"
PATCH_DIR="$REPO_DIR/patches"
BIN_DIR="${MAGPIE_BIN_DIR:-$HOME/.local/bin}"
BIN_PATH="$BIN_DIR/magpie"
STATE_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/magpie"
STATE_FILE="$STATE_DIR/source-update-state"
LOCK_FILE="/tmp/magpie-source-update.lock"

FORCE=0
if [[ "${1:-}" == "--force" ]]; then
  FORCE=1
fi

exec 9>"$LOCK_FILE"
if ! flock -n 9; then
  echo "[magpie-update] Another update is already running."
  exit 0
fi

echo "[magpie-update] Fetching origin/main in $REPO_DIR..."
git -C "$REPO_DIR" fetch --tags origin main

UPSTREAM_SHA="$(git -C "$REPO_DIR" rev-parse origin/main)"
SHORT_SHA="$(git -C "$REPO_DIR" rev-parse --short "$UPSTREAM_SHA")"
UPSTREAM_TAG="$(git -C "$REPO_DIR" describe --tags --abbrev=0 origin/main 2>/dev/null || true)"
UPSTREAM_TAG="${UPSTREAM_TAG#v}"
PATCHES_HASH="$(sha256sum "$PATCH_DIR"/*.patch | sha256sum | awk '{print $1}')"
CURRENT_KEY="${UPSTREAM_SHA}:${UPSTREAM_TAG}:${PATCHES_HASH}"

if [[ "$FORCE" -ne 1 && -x "$BIN_PATH" && -f "$STATE_FILE" ]]; then
  SAVED_KEY="$(cat "$STATE_FILE" 2>/dev/null || true)"
  if [[ "$SAVED_KEY" == "$CURRENT_KEY" ]]; then
    echo "[magpie-update] Already up to date ($SHORT_SHA)."
    exit 0
  fi
fi

WT_DIR="$(mktemp -d "${TMPDIR:-/tmp}/magpie-autoupdate.XXXXXX")"
cleanup() {
  git -C "$REPO_DIR" worktree remove --force "$WT_DIR" >/dev/null 2>&1 || rm -rf "$WT_DIR"
}
trap cleanup EXIT

echo "[magpie-update] Creating temporary worktree at $SHORT_SHA..."
git -C "$REPO_DIR" worktree add --detach "$WT_DIR" "$UPSTREAM_SHA" >/dev/null

# Apply ctxmode-stats patch only if upstream still fails the regression test.
git -C "$WT_DIR" apply "$PATCH_DIR/0002-ctxmode-stats-root-db-iso8601-test.patch"
if (cd "$WT_DIR" && go test ./internal/library -run '^TestCtxModeStatsRootDBAndISO8601$' >/dev/null 2>&1); then
  echo "[magpie-update] Upstream already includes ctxmode-stats fix; skipping code patch."
  git -C "$WT_DIR" checkout -- internal/library/ctxmode_stats_test.go
  BUILD_TAG="upstream"
else
  echo "[magpie-update] Applying ctxmode-stats patch..."
  git -C "$WT_DIR" apply --check "$PATCH_DIR/0001-ctxmode-stats-root-db-iso8601.patch"
  git -C "$WT_DIR" apply "$PATCH_DIR/0001-ctxmode-stats-root-db-iso8601.patch"
  (cd "$WT_DIR" && go test ./internal/library -run '^TestCtxMode')
  BUILD_TAG="patched"
fi

if [[ -n "$UPSTREAM_TAG" ]]; then
  BUILD_VERSION="${UPSTREAM_TAG}+${SHORT_SHA}.${BUILD_TAG}"
else
  BUILD_VERSION="${SHORT_SHA}-${BUILD_TAG}"
fi
echo "[magpie-update] Building magpie ($BUILD_VERSION)..."
make -C "$WT_DIR" build-release VERSION="$BUILD_VERSION"

mkdir -p "$BIN_DIR" "$STATE_DIR"
install -m 0755 "$WT_DIR/magpie" "$BIN_PATH.new"
mv -f "$BIN_PATH.new" "$BIN_PATH"
printf '%s\n' "$CURRENT_KEY" > "$STATE_FILE"
echo "[magpie-update] Installed $BIN_PATH ($("$BIN_PATH" --version 2>/dev/null || echo "$BUILD_VERSION"))."

# Restart running magpie tray if active in the user session.
TRAY_PIDS="$(pgrep -u "$(id -u)" -f "^$BIN_PATH tray" || true)"
if [[ -n "$TRAY_PIDS" ]]; then
  echo "[magpie-update] Restarting magpie tray (PIDs: $TRAY_PIDS)..."
  # shellcheck disable=SC2086
  kill -TERM $TRAY_PIDS 2>/dev/null || true
  for _ in $(seq 1 20); do
    if ! pgrep -u "$(id -u)" -f "^$BIN_PATH tray" >/dev/null 2>&1; then
      break
    fi
    sleep 0.5
  done
  REMAINING="$(pgrep -u "$(id -u)" -f "^$BIN_PATH tray" || true)"
  if [[ -n "$REMAINING" ]]; then
    # shellcheck disable=SC2086
    kill -KILL $REMAINING 2>/dev/null || true
    sleep 0.5
  fi

  flock -u 9 2>/dev/null || true
  exec 9>&-
  if command -v systemd-run >/dev/null 2>&1; then
    systemd-run --user --scope --quiet --collect "$BIN_PATH" tray >/dev/null 2>&1 &
  else
    nohup "$BIN_PATH" tray >/dev/null 2>&1 &
  fi
  echo "[magpie-update] magpie tray restarted."
fi
