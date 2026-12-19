#!/usr/bin/env bash
# Rebuild docs/screenshots from a fresh demo. Needs Go, git, Python 3 with
# PyQt6 + PyQt6-WebEngine, and xvfb-run on Linux. Everything is local and
# throwaway: a temp data folder and a random local token.
set -euo pipefail
cd "$(dirname "$0")/.."
DATA=$(mktemp -d)/pf
PORT=${PORT:-8061}
TOKEN="shots-$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')"
go build -o bin/pfctl ./cmd/pfctl
PF="./bin/pfctl --data $DATA"
(cd "$(dirname "$DATA")" && "$OLDPWD/bin/pfctl" --data "$DATA" demo >/dev/null)
printf '%s\n' "$TOKEN" > "$DATA/serve.token"
$PF serve --addr 127.0.0.1:$PORT --worker --token-file "$DATA/serve.token" >/dev/null 2>&1 &
SERVER=$!
trap 'kill $SERVER 2>/dev/null || true' EXIT
for _ in $(seq 1 50); do curl -fs "http://127.0.0.1:$PORT/healthz" >/dev/null && break; sleep 0.2; done
# A little fresh activity: two green runs (the second reuses the cache),
# an open pull request with a preview, and a release waiting for a reviewer.
$PF run submit fixture-site --wait >/dev/null
$PF run submit fixture-site --wait >/dev/null || true
REPO="$DATA/repos/fixture-site"
HEAD=$(git -C "$REPO" rev-parse HEAD)
BODY=$(mktemp)
printf '{"action":"opened","number":21,"sequence":10,"repository":{"name":"fixture-site"},"pull_request":{"number":21,"head":{"sha":"%s"}}}' "$HEAD" > "$BODY"
$PF webhook send "$BODY" --delivery shots-0001 >/dev/null
sleep 4
RUN=$($PF --json run list | python3 -c 'import json,sys; print([r["id"] for r in json.load(sys.stdin) if r["state"]=="SUCCEEDED"][-1])')
curl -fs -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d "{\"run_id\":\"$RUN\",\"artifact\":\"site\"}" "http://127.0.0.1:$PORT/v1/releases" >/dev/null || true
QTWEBENGINE_CHROMIUM_FLAGS="--no-sandbox --disable-gpu" xvfb-run -a \
  python3 scripts/screenshots.py "http://127.0.0.1:$PORT" "$TOKEN" docs/screenshots
