#!/usr/bin/env bash
# Replay the example webhook deliveries against a throwaway demo. Local only.
set -euo pipefail
cd "$(dirname "$0")/.."
DATA=$(mktemp -d)/pf
go build -o bin/pfctl ./cmd/pfctl
PF="./bin/pfctl --data $DATA"
$PF demo >/dev/null
HEAD=$(git -C "$DATA/repos/fixture-site" rev-parse HEAD)
send() { # file event delivery [extra flags]
  local body; body=$(mktemp)
  sed "s/@HEAD@/$HEAD/" "examples/webhooks/$1" > "$body"
  echo "\$ pfctl webhook send $1 --event $2 --delivery $3 ${4:-}"
  $PF webhook send "$body" --event "$2" --delivery "$3" ${4:-} || echo "  (exit $?)"
}
send pr-opened.json pull_request walk-0001
send pr-opened.json pull_request walk-0001            # same delivery again: ignored
send pr-synchronize.json pull_request walk-0002
send push-main.json push walk-0003
send pr-opened.json pull_request walk-0004 --tamper   # bad signature: quarantined
$PF worker >/dev/null
$PF reconcile
echo; $PF prs
echo; $PF webhook list
send pr-closed.json pull_request walk-0005
$PF reconcile
echo; $PF preview list
