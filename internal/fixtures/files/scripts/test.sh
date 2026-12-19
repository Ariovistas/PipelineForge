#!/bin/sh
# Deterministic tests. Writes a JUnit report with no timestamps.
set -u
mkdir -p out
# A synthetic credential-looking line, to show that logs are redacted.
echo "test: using DEMO_API_TOKEN=pf_synthetic_0000_not_a_real_secret"
pass=0; fail=0; cases=""
check() {
  name="$1"; shift
  if "$@" >/dev/null 2>&1; then
    pass=$((pass+1)); cases="$cases<testcase classname=\"fixture\" name=\"$name\"/>"
    echo "test: ok   $name"
  else
    fail=$((fail+1)); cases="$cases<testcase classname=\"fixture\" name=\"$name\"><failure message=\"check failed\"/></testcase>"
    echo "test: FAIL $name"
  fi
}
check greeting_mentions_product grep -q "Hello from PipelineForge" app/greeting.txt
check page_has_version_slot grep -q "@VERSION@" app/page.html
check version_is_semver grep -Eq "^[0-9]+\.[0-9]+\.[0-9]+$" VERSION
printf '<?xml version="1.0" encoding="UTF-8"?>\n<testsuite name="fixture" tests="%d" failures="%d">%s</testsuite>\n' $((pass+fail)) "$fail" "$cases" > out/junit.xml
echo "test: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
