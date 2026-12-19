#!/bin/sh
# Lint: every text file ends with a newline and has no TODO markers.
set -eu
status=0
for f in app/greeting.txt app/page.html VERSION; do
  if [ -n "$(tail -c 1 "$f")" ]; then echo "lint: $f does not end with a newline"; status=1; fi
  if grep -n "TODO" "$f" >/dev/null; then echo "lint: $f contains TODO"; status=1; fi
done
[ "$status" -eq 0 ] && echo "lint: 3 files checked, no problems"
exit "$status"
