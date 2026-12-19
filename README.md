# PipelineForge

[![ci](https://github.com/Ariovistas/PipelineForge/actions/workflows/ci.yml/badge.svg)](.github/workflows/ci.yml)
![Go](https://img.shields.io/badge/Go-1.22%2B-00ADD8?logo=go&logoColor=white)
![React](https://img.shields.io/badge/React-19-61DAFB?logo=react&logoColor=black)
![Dependencies](https://img.shields.io/badge/Go%20deps-none-success)
![License: MIT](https://img.shields.io/badge/license-MIT-blue)

**A self-hosted CI/CD control plane you can read in an afternoon.**
PipelineForge takes an exact commit from a Git repository, compiles its
pipeline into a fixed graph, runs the jobs under leases that a lost runner
cannot overwrite, keeps every output by digest, signs what happened, and
only lets a release reach staging after tests, evidence and a second
person agree.

It is one Go binary with no third-party Go modules, an embedded React
operator workspace, and a 39-check demo that runs offline in a few seconds.

![Run detail: job graph, live log, supply chain](docs/screenshots/run-detail.png)

## Highlights

- **Strict pipelines.** A versioned YAML subset, digest-pinned images, no shells, secrets, host mounts or privileged options. Same jobs in a different order give the same graph hash. [Language reference](docs/pipeline-language.md)
- **Fenced execution.** Leases carry an epoch and a nonce; a runner that disappears is retried with backoff, and its late "success" is rejected.
- **Admission and fairness.** Per-repository backlog quotas, CPU and memory classes against a worker budget, round-robin slots across repositories.
- **Signed build cache.** Partitioned per repository, keyed on every input, re-verified byte for byte on each hit. Test jobs can never be cached.
- **Tests that count.** JUnit reports are parsed; a failing or empty report fails the job and the release gate.
- **Supply chain.** SPDX 2.3 SBOM per run and an Ed25519-signed evidence manifest (graph, snapshot, artifacts, SBOM digest, test totals, runner profile).
- **Pull request previews.** Signed, de-duplicated, ordered webhooks drive a reconciler; each PR update gets a new preview generation behind a health probe, and closing removes the route before anything is deleted.
- **Governed releases.** Release gate, two-person approval bound to the candidate hash, staging smoke check that keeps the old generation on failure, one-command rollback.
- **Real access control.** Five roles, repository grants, hashed `pft_` tokens, instant revocation, and an audit log of every state change.
- **Operable.** Prometheus metrics, health and readiness, live log streaming over SSE, backup/verify/restore, artifact garbage collection, benchmarks against the plan's targets.

## Architecture

```mermaid
flowchart LR
  OP[pfctl / web UI] --> SRC
  WH[signed webhook] --> REC[PR reconciler] --> SRC
  GIT[(local Git repo)] --> SRC[immutable snapshot]
  SRC --> CMP[compiler<br/>graph hash] --> ADM[admission<br/>quota + budget] --> SCH[scheduler<br/>fenced leases]
  SCH --> WK[worker] --> RUN[runner<br/>fresh workspace] --> LOG[redacted logs<br/>SSE]
  WK <--> CACHE[(signed cache)]
  RUN --> CAS[(sha256 artifacts)]
  CAS --> SBOM[SPDX SBOM] --> EV[Ed25519 evidence] --> GATE[gate + 2-person approval] --> STG[staging<br/>smoke check, rollback]
  CAS --> PV[PR previews]
  REC --> PV
```

More in [docs/architecture.md](docs/architecture.md): request path, packages, data folder, state machines and the rules that hold everywhere.

## Quick start

You need Go 1.22+, Git and a POSIX shell (Linux, macOS or WSL). Node.js is only needed to change the UI; the built UI is committed.

```sh
git clone https://github.com/Ariovistas/PipelineForge.git
cd PipelineForge
make demo        # or: go build -o bin/pfctl ./cmd/pfctl && ./bin/pfctl --data ./.pipelineforge-demo demo
make serve       # opens the workspace on the demo data
```

`serve` prints a link like `http://127.0.0.1:8059/#token=pfb_...`. Open it; the token is moved into the tab's session storage and removed from the address bar.

### With Docker

```sh
docker compose up --build
docker compose logs pipelineforge | grep Open:   # replace 0.0.0.0 with 127.0.0.1
```

The image is multi-stage (Node builds the UI, Go builds `pfctl`, Alpine runs it as uid 10001 with `git` and `tini`). Compose loads the demo data, publishes on `127.0.0.1:8059` only, and runs read-only with all capabilities dropped. Example Kubernetes manifests are in [deploy/kubernetes](deploy/kubernetes) (included, not applied).

## The demo

`pfctl demo` builds a synthetic repository with fixed commit dates, so commit IDs and digests are the same on every machine. It runs 19 scenarios and 39 checks, entirely offline:

```text
3. Run 1, where the first runner disappears mid-job
  [PASS] runner-ghost's late success report is rejected (epoch 1 was fenced off)
  [PASS] run 1 SUCCEEDED after one automatic retry
4. Rerun the same immutable revision
  [PASS] bundle came from the signed build cache (bytes re-verified); test ran fresh and reported 3 JUnit tests
6. A pipeline change that tries unsafe options
  [PASS] the unsafe pipeline is rejected before anything is queued (pfctl exits 2)
10. Signed evidence
  [PASS] evidence records the SPDX 2.3 SBOM digest and the JUnit totals (3 tests, 0 failures)
  [PASS] a tampered copy fails verification (pfctl exits 5): manifest was changed after signing (digest mismatch)
13. A tampered build-cache entry is rejected, not trusted
  [PASS] the entry's signature no longer verified, so it was evicted and bundle ran fresh (rejected 1)
14. The release gate and the staging smoke check
  [PASS] rel_000172 passed tests and approval but failed the smoke check; it is FAILED and staging stays on generation 3
15. Signed webhooks drive a pull request preview
  [PASS] replaying dlv-0001 changes nothing (deduplicated by delivery id and body digest)
  [PASS] an out-of-order delivery with an older sequence is recorded as STALE and ignored
16. Roles over the HTTP API
  [PASS] olu (operator) cannot approve and raj (reviewer) cannot deploy
  [PASS] after vic is disabled the old token is refused (401)
18. Backup, verify and restore
  [PASS] the restored copy re-exports run_000007's evidence, and the original key verifies it
39 of 39 checks passed.
```

Also try `make webhooks`, which replays the [example deliveries](examples/webhooks) (open, duplicate, synchronize, push to main, a tampered body, close) against a throwaway demo.

The demo moves the control plane's clock forward to show a lease expiring without waiting. That shortcut exists only in the demo.

## Screenshots

| | |
|---|---|
| ![Overview](docs/screenshots/overview.png) **Overview:** queue, capacity, staging, previews and signals | ![Runs](docs/screenshots/runs.png) **Runs:** filter, submit, trigger and test totals |
| ![Failed run](docs/screenshots/run-failed.png) **Failed run:** the failing test job, skipped dependents, the log | ![Pipeline editor](docs/screenshots/pipeline-editor.png) **Pipeline editor:** live validation and graph preview |
| ![Previews](docs/screenshots/previews.png) **Previews:** PR state from webhooks, deliveries and generations | ![Releases](docs/screenshots/releases.png) **Releases:** gate, two-person approval, deploy and rollback |
| ![Administration](docs/screenshots/admin.png) **Administration:** people, tokens, role matrix, cache and GC | ![Audit log](docs/screenshots/audit.png) **Audit log:** every state change with actor |

Screenshots are generated from a fresh demo by `make screenshots` (PyQt6 WebEngine under `xvfb-run`, no browser download).

## Use it on your own repository

Put the repository inside the approved root (`<data>/repos/`), add `.pipelineforge/pipeline.yml` (see [examples/pipelines/sample.yml](examples/pipelines/sample.yml)), then:

```sh
pfctl repo add ~/.pipelineforge/repos/my-site
pfctl repo trust my-site                     # repositories start disabled
pfctl run submit my-site --rev main --wait
pfctl --as alice release propose RUN
pfctl --as bob release approve REL --candidate sha256:...
pfctl --as alice release deploy REL --confirm
```

| Command | What it does |
| --- | --- |
| `pfctl pipeline validate FILE` | Compile a pipeline and print its graph, or every reason it is denied |
| `pfctl run submit / rerun / status / timeline / list / cancel` | Runs |
| `pfctl worker` | Run queued jobs until the queue is empty |
| `pfctl logs ATTEMPT [--follow]` | Redacted log, or a live stream |
| `pfctl preview open / close / list / sweep` | Pull request previews |
| `pfctl release propose / approve / deploy / rollback / list` | Two-person release to staging |
| `pfctl evidence export RUN` / `evidence verify FILE` | Signed evidence |
| `pfctl sbom RUN [--out FILE]` | SPDX 2.3 SBOM |
| `pfctl user add / token / disable / list / roles` | People, roles and tokens |
| `pfctl webhook send / secret / list`, `pfctl prs`, `pfctl reconcile` | Webhooks and the PR reconciler |
| `pfctl cache stats` | Build cache entries and hit counters |
| `pfctl admin backup / verify / restore / gc / metrics` | Operations |
| `pfctl events`, `pfctl bench`, `pfctl doctor`, `pfctl healthcheck` | Audit log, benchmarks, checks |
| `pfctl serve [--worker] [--addr] [--allow-remote] [--token-file]` | API and web workspace (same as `pfd`) |

Add `--json` for machine-readable output and `--as NAME` to say who is acting. Exit codes: `0` ok, `2` invalid or not found, `3` denied, conflict or quota, `4` dependency unavailable, `5` verification failed.

The HTTP API is documented in [docs/api.md](docs/api.md).

## Benchmarks

![p95 latency vs the plan's targets](docs/benchmarks.svg)

`make bench` measures the plan's two local-profile targets (compile a 100-job graph, claim with 200 ready tasks). Both run two orders of magnitude under target on a container-class machine. Regenerate the chart with `pfctl --json bench | python3 scripts/bench-chart.py > docs/benchmarks.svg`.

## Tests

```sh
make lint     # gofmt, go vet, eslint, tsc
make test     # Go and UI tests
make race     # Go tests with the race detector
make fuzz     # compiler, YAML parser, JUnit parser and log redaction
```

104 Go tests (plus 18 subtests) and 14 UI tests. They cover the YAML subset and compiler (random graphs against an oracle, shuffled job order, fuzzing), snapshots, store locking and schema migration, fenced leases and the reaper, cache hits, tampering and corruption, JUnit failures, the release gate and smoke check, SBOM determinism, admission, every webhook path, the full role matrix over HTTP, repository-scoped grants, token revocation, SSE resume with `Last-Event-ID`, backup and restore, GC and metrics. CI runs all of it, the demo, the webhook walkthrough, the benchmarks and a Docker build with a health check: [.github/workflows/ci.yml](.github/workflows/ci.yml).

## Project layout

```
cmd/pfctl, cmd/pfd     entry points
internal/              compiler, engine, store, runner, cache, sbom, evidence, api, cli, ...
ui/                    React + TypeScript workspace (built into internal/api/ui)
docs/                  architecture, API, pipeline language, operations, threat model, ADRs
examples/              sample pipelines and webhook deliveries
deploy/kubernetes/     example manifests (not applied)
scripts/               demo, screenshots, webhook walkthrough, benchmark chart
```

## How it connects to LaunchPad and TerraLens

PipelineForge is the middle project of a chain:

- **LaunchPad** is the deployment target in the full plan. Each staging deploy writes `handoff.json` next to the site (`schema: pipelineforge.handoff/v1`, with the artifact digest, release, approval and evidence digest) for LaunchPad to pick up.
- **TerraLens** reviews Terraform plans. A pipeline job can run `terralens check` as a gated step and keep its report as an output.

## What is not here yet

The plan's production pieces are replaced by local stand-ins with the same rules: local process runners instead of disposable VMs, a JSON store instead of PostgreSQL, owned folders instead of Kubernetes namespaces, and local Git instead of a GitHub App. The full list is in [docs/plan-coverage.md](docs/plan-coverage.md).

**The local runner is not a security boundary.** Only build repositories you trust. See [SECURITY.md](SECURITY.md) and the [threat model](docs/threat-model.md).

## Documentation

- [Architecture](docs/architecture.md) and [decision records](docs/adr/)
- [Pipeline language](docs/pipeline-language.md)
- [HTTP API](docs/api.md)
- [Operations runbook](docs/operations.md)
- [Threat model](docs/threat-model.md)
- [Plan coverage](docs/plan-coverage.md)
- [Changelog](CHANGELOG.md) and [contributing](CONTRIBUTING.md)

## License

MIT. See [LICENSE](LICENSE).

---

Part of [my software portfolio](https://ariovistas.github.io): projects across AI, security, cloud, DevOps, backend and web.
