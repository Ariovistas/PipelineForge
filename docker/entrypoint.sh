#!/bin/sh
# Container entrypoint for PipelineForge.
#   PF_SEED_DEMO=1   load the synthetic demo data on first start
#   PF_TOKEN_FILE    file holding a fixed admin token (24+ characters);
#                    without it the server prints a one-time bootstrap token
# The server binds 0.0.0.0 inside the container (--allow-remote); publish the
# port on the host's loopback only, as docker-compose.yml does.
set -eu
DATA="${PF_DATA:-/data/pipelineforge}"

if [ "${PF_SEED_DEMO:-0}" = "1" ] && [ ! -f "$DATA/db/state.json" ]; then
  echo "pipelineforge: seeding synthetic demo data into $DATA"
  pfctl --data "$DATA" demo >/dev/null
fi

set -- serve --addr 0.0.0.0:8059 --worker --allow-remote "$@"
if [ -n "${PF_TOKEN_FILE:-}" ]; then
  set -- "$@" --token-file "$PF_TOKEN_FILE"
fi
exec pfctl --data "$DATA" "$@"
