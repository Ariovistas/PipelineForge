#!/bin/sh
# Build pfctl and run the end-to-end demo on synthetic data.
set -eu
cd "$(dirname "$0")/.."
mkdir -p bin
go build -o bin/pfctl ./cmd/pfctl
exec ./bin/pfctl demo "$@"
