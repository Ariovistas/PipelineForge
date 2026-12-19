# Changelog

All notable changes to this project. The format follows Keep a Changelog and
the project uses semantic versioning.

## 1.0.0 (2026-12-18)

Builds most of the design plan on top of the 0.1 slice. See
[docs/plan-coverage.md](docs/plan-coverage.md) for capability-by-capability status.

### Added
- **Web workspace** (React 19 + TypeScript, embedded): overview, runs, run
  detail with job graph and live logs, pipeline editor with live validation,
  previews, releases, administration and audit log. Replaces the single
  vanilla JS page.
- **Signed build cache** with repository partitions, full re-verification on
  every hit and a compiler rule that test jobs can never be cached.
- **JUnit reports**: parsed per job; failures fail the job; totals in the UI
  and in evidence.
- **SPDX 2.3 SBOM** per succeeded run; `pfctl sbom` and `GET /v1/runs/{id}/sbom`.
- **Evidence v2** records SBOM digest, test totals and runner profile (v1 still verifies).
- **Release gate** (green run, tests present, evidence verifies) and a
  staging **smoke check** that keeps the previous generation on failure.
- **Signed webhooks** (GitHub-compatible headers): HMAC over the raw body,
  dedupe by delivery id and body digest, PR sequence ordering (`STALE`),
  quarantine, a PR reconciler and push-to-main runs.
- **Admission control**: resource classes (`small`, `medium`, `large`),
  CPU/memory budget, per-repository backlog quota (HTTP 429).
- **Users and roles**: admin, maintainer, reviewer, operator, viewer;
  repository grants; hashed `pft_` tokens; revocation; role checks on every route.
- **Operations**: Prometheus `/metrics`, `/readyz`, backup/verify/restore,
  artifact GC with a dry run, `pfctl events`, `pfctl bench`, `pfctl healthcheck`.
- **Live logs** as JSON records over SSE with `Last-Event-ID` resume; `pfctl logs --follow`.
- Store schema 2 with automatic migration from schema 1.
- Dockerfile, docker-compose, example Kubernetes manifests (not applied),
  Makefile, GitHub Actions CI (Go, UI, fuzz smoke, demo, benchmarks, Docker health).
- Fuzz targets for the compiler, YAML parser, JUnit parser and log redaction.
- Example webhook deliveries and a walkthrough script; benchmark chart.
- Docs: architecture, pipeline language, API, operations runbook, threat
  model, plan coverage, ADRs. Demo grows from 19 to 39 checks.

### Changed
- Compiler `0.2.0`: `resources` and `cache` fields.
- The artifact store replaces a damaged blob when the same content is
  published again, instead of keeping the corrupt copy.
- Tests grow from 49 to 104 Go tests (plus subtests) and 14 UI tests.

## 0.1.0 (2026-12-17)

First release of the PipelineForge plan, covering its first vertical slice.

- Pipeline compiler: strict YAML subset, versioned schema, digest-pinned images, safe output paths, cycle witnesses and a deterministic graph hash.
- Immutable source snapshots from local Git repositories inside an approved root, with symlinks, submodules and path tricks rejected.
- Scheduler with fenced leases, heartbeats, a reaper, bounded retries with backoff, cancel, skipped descendants and fair slots across repositories.
- Local process runner with a fresh workspace, read-only source, scrubbed environment, timeouts, log caps and redaction.
- Content-addressed artifact store with digest checks on every read.
- Pull request previews with generations, ownership checks, health probes and route-first cleanup.
- Signed evidence (Ed25519), two-person release approval bound to the candidate hash, staging deploys, rollback and a LaunchPad handoff file.
- `pfctl` CLI, loopback API with a bearer token, and a small web view.
