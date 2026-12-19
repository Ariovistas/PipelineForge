# syntax=docker/dockerfile:1
# Multi-stage build: web UI (node) -> pfctl (go) -> small runtime with git.
# The runtime needs git (source snapshots) and sh (job steps), so it is
# alpine rather than distroless.

FROM node:22-alpine AS ui
WORKDIR /src/ui
COPY ui/package.json ui/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY ui/ ./
# vite writes into ../internal/api/ui
RUN mkdir -p /src/internal/api && npm run build

FROM golang:1.26-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
COPY --from=ui /src/internal/api/ui ./internal/api/ui
RUN go build -trimpath -ldflags="-s -w" -o /out/pfctl ./cmd/pfctl

FROM alpine:3.21
RUN apk add --no-cache git ca-certificates tini \
 && addgroup -S -g 10001 pipelineforge \
 && adduser -S -D -H -u 10001 -G pipelineforge pipelineforge \
 && mkdir -p /data && chown pipelineforge:pipelineforge /data
COPY --from=build /out/pfctl /usr/local/bin/pfctl
COPY docker/entrypoint.sh /usr/local/bin/pf-entrypoint
USER 10001:10001
ENV PF_DATA=/data/pipelineforge HOME=/data
VOLUME ["/data"]
EXPOSE 8059
HEALTHCHECK --interval=30s --timeout=4s --start-period=10s --retries=3 \
  CMD ["/usr/local/bin/pfctl", "healthcheck", "--addr", "127.0.0.1:8059"]
ENTRYPOINT ["/sbin/tini", "--", "/bin/sh", "/usr/local/bin/pf-entrypoint"]
