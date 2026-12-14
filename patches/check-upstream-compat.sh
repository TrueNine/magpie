#!/usr/bin/env bash
set -euo pipefail

# Check whether patches/*.patch are still needed against upstream origin/main
# and verify they apply cleanly and pass targeted tests on the latest upstream.

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PATCH_DIR="$REPO_DIR/patches"
BASE_REF="${1:-origin/main}"

if ! git -C "$REPO_DIR" rev-parse --verify "$BASE_REF" >/dev/null 2>&1; then
  echo "[compat] Base ref $BASE_REF not found; fetching origin..."
  git -C "$REPO_DIR" fetch origin main
fi

WT_DIR="$(mktemp -d "${TMPDIR:-/tmp}/magpie-compat.XXXXXX")"
cleanup() {
  git -C "$REPO_DIR" worktree remove --force "$WT_DIR" >/dev/null 2>&1 || rm -rf "$WT_DIR"
}
trap cleanup EXIT

git -C "$REPO_DIR" worktree add --detach "$WT_DIR" "$BASE_REF" >/dev/null

# 1. Probe whether upstream already passes the regression test without patches.
git -C "$WT_DIR" apply "$PATCH_DIR/0002-ctxmode-stats-root-db-iso8601-test.patch"
if (cd "$WT_DIR" && go test ./internal/library -run '^TestCtxModeStatsRootDBAndISO8601$' >/dev/null 2>&1); then
  echo "[compat] UPSTREAM_FIXED: $BASE_REF already passes TestCtxModeStatsRootDBAndISO8601. Patches can be retired!"
  exit 0
fi

# 2. Otherwise apply the code patch on top of upstream and run the full ctxmode suite.
git -C "$WT_DIR" apply --check "$PATCH_DIR/0001-ctxmode-stats-root-db-iso8601.patch"
git -C "$WT_DIR" apply "$PATCH_DIR/0001-ctxmode-stats-root-db-iso8601.patch"
(cd "$WT_DIR" && go test -v ./internal/library -run '^TestCtxMode')
echo "[compat] PATCH_COMPATIBLE: patches apply cleanly on $BASE_REF and all TestCtxMode tests pass."
