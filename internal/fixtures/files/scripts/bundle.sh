#!/bin/sh
# Bundle: a pure, cacheable build step. Same inputs, same bytes.
set -eu
mkdir -p out
{
  echo "fixture-site bundle"
  echo "version $(cat VERSION)"
  for f in app/greeting.txt app/page.html; do
    printf '%s %s\n' "$(wc -c < "$f" | tr -d ' ')" "$f"
  done
} > out/bundle.txt
echo "bundle: out/bundle.txt ($(wc -l < out/bundle.txt | tr -d ' ') lines)"
