#!/bin/sh
# Package: render the static page deterministically (no timestamps).
set -eu
mkdir -p out
version=$(cat VERSION)
greeting=$(cat app/greeting.txt)
commit=$(printf '%.12s' "${PF_COMMIT:-unknown}")
sed -e "s/@VERSION@/$version/g" -e "s/@COMMIT@/$commit/g" -e "s/@GREETING@/$greeting/g" app/page.html > out/index.html
echo "package: out/index.html ($(wc -c < out/index.html | tr -d ' ') bytes) for $version at $commit"
