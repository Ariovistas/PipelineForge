# Architecture

PipelineForge is one Go binary (`pfctl`, with `pfd` as a thin alias for
`pfctl serve`) plus an embedded React workspace. There are no third-party Go
modules. Everything below runs on one machine against one data folder.

```mermaid
flowchart LR
  subgraph Inputs
    GIT[(Local Git repo<br/>approved root)]
    WH[Signed webhook<br/>POST /v1/webhooks]
    OP[Operator<br/>pfctl / web UI]
  end
  subgraph ControlPlane[Control plane]
    SRC[source<br/>immutable snapshot]
    CMP[compiler<br/>strict YAML, graph hash]
    ADM[admission<br/>quota, CPU/mem budget]
    SCH[scheduler<br/>fair slots, fenced leases]
    REC[reconcilers<br/>PRs, previews, reaper]
    ST[(store<br/>db/state.json + audit log)]
  end
  subgraph Execution
    WK[worker]
    RUN[runner<br/>fresh workspace]
    LOG[logs<br/>redacted, SSE]
    CACHE[(signed build cache)]
  end
  subgraph Supply[Supply chain]
    CAS[(artifact store<br/>sha256 CAS)]
    SBOM[SPDX 2.3 SBOM]
    EV[evidence v2<br/>Ed25519]
    GATE[release gate<br/>+ two-person approval]
  end
  subgraph Targets
    PV[PR previews<br/>generations]
    STG[staging<br/>smoke check, rollback]
  end
  OP --> SRC
  WH --> REC --> SRC
  GIT --> SRC --> CMP --> ADM --> SCH --> ST
  SCH -->|claim epoch+nonce| WK --> RUN --> LOG
  RUN -->|outputs| CAS
  WK <-->|hit re-verified| CACHE
  CAS --> SBOM --> EV --> GATE --> STG
  CAS --> PV
  REC --> PV
  ST --- REC
```

## Request path of one run

1. **Trigger.** `pfctl run submit`, `POST /v1/runs`, a signed `pull_request`
   webhook, or a push to `refs/heads/main`. A trigger key (`pr:12:<sha>`,
   `push:<sha>`, `manual:...`) makes submissions idempotent.
2. **Snapshot.** `source` resolves the exact commit inside the approved root
   and copies its tree read-only. Symlinks, submodules, odd modes, case
   collisions and oversize trees are refused. Hooks and remote protocols are
   off for every Git call.
3. **Compile.** `compiler` parses the strict YAML subset, validates every
   field, rejects unsafe options, and emits a canonical graph with a
   `sha256` hash. Job order in the file does not change the hash.
4. **Admit.** `engine/admission.go` checks the repository's backlog quota and
   that every job's resource class fits the worker pool (default 8 CPUs,
   24 GiB). A refusal is a typed `quota` error (HTTP 429, exit 3).
5. **Schedule.** Ready tasks are handed out round-robin across repositories,
   at most `MaxPerRepo` at once and within the CPU/memory budget. A claim
   returns a lease with an **epoch** and a **nonce**.
6. **Run.** The runner creates a fresh workspace, mounts the snapshot
   read-only, scrubs the environment, enforces the timeout on the whole
   process group, caps logs at 1 MiB and redacts tokens before storage.
   Logs are written as JSON records and streamed over SSE.
7. **Complete.** A completion is accepted only if epoch, nonce and runner
   match. Late reports from a fenced-off runner are recorded as
   `attempt.stale_rejected` and change nothing.
8. **Outputs.** Files declared under `out/` go into the content-addressed
   store. A `junit` output is parsed; a failing or empty report fails the
   job. Cacheable jobs write a signed cache entry.
9. **Supply chain.** A succeeded run gets an SPDX 2.3 SBOM of its source and
   outputs, and an Ed25519-signed evidence manifest (v2) recording graph,
   snapshot, artifacts, SBOM digest, JUnit totals and runner profile.
10. **Deliver.** PR runs become preview generations. Releases pass the gate
    (green run, tests present, evidence verifies), a second person approves
    the exact candidate hash, then deploy to staging behind a smoke check,
    with rollback to the last verified artifact.

## Packages

| Package | Role |
| --- | --- |
| `internal/yamlite` | Strict YAML subset parser (no anchors, tags, merges or multiple documents) |
| `internal/compiler` | Pipeline schema v1, validation codes, canonical graph and hash, resource classes, cache flag |
| `internal/source` | Safe Git access and immutable snapshots |
| `internal/store` | JSON state (schema v2, migrates v1), lock file, atomic writes, counters, audit events |
| `internal/engine` | Runs, scheduler, admission, worker, reaper, previews, webhooks, users and roles, releases, admin (backup, GC, metrics) |
| `internal/runner` | Local process runner with fresh workspaces, timeouts and a log sink |
| `internal/logs` | Redaction, sanitising, JSON log records, paging for SSE |
| `internal/artifacts` | sha256 content-addressed store; re-verifies on read; repairs a damaged blob on republish |
| `internal/cache` | Signed, partitioned build cache with full re-verification on every hit |
| `internal/junit` | JUnit XML parser with size and entity limits |
| `internal/sbom` | Deterministic SPDX 2.3 JSON documents |
| `internal/evidence` | Evidence manifest v2 and Ed25519 signing (v1 still verifies) |
| `internal/api` | HTTP API, auth and roles, SSE log stream, embedded web UI |
| `internal/cli` | `pfctl` commands, the 39-check demo and the benchmarks |
| `internal/fixtures` | The synthetic fixture repository with fixed commit dates |
| `ui/` | React 19 + TypeScript operator workspace, built into `internal/api/ui` |

## Data folder

```
<data>/
  db/state.json        authoritative state (schema 2) + audit events
  artifacts/sha256/    content-addressed blobs
  cache/<repo>/        signed cache entries
  keys/                evidence.ed25519 (private), evidence.pub, webhook.secret
  logs/                per-attempt JSON records and text logs
  snapshots/           read-only source trees
  sbom/                SPDX documents by digest
  previews/            owned preview namespaces (one folder per generation)
  staging/             deployed site + handoff.json for LaunchPad
  repos/               the approved root for registered repositories
  work/                fresh per-attempt workspaces
```

## State machines

- **Run:** `QUEUED -> RUNNING -> SUCCEEDED | FAILED | CANCELED`.
- **Task:** `BLOCKED -> READY -> LEASED -> RUNNING -> SUCCEEDED | FAILED`;
  `LOST -> RETRY_WAIT -> READY` when a lease expires (at most two retries,
  backoff `min(60s, 2^n s)` plus deterministic jitter); `SKIPPED` when a
  dependency fails or the run is canceled; `CANCELED` for stopped jobs.
- **Webhook delivery:** `ACCEPTED`, `STALE` (older sequence for the same PR)
  or `QUARANTINED` (bad signature, malformed id or body). Replays with the
  same id and body are counted and ignored; the same id with a different
  body is a conflict.
- **Pull request (desired state):** `open` with a head and sequence, or
  `closed`. The reconciler drives runs and previews toward it.
- **Preview generation:** `PENDING -> READY -> RETIRED -> DELETED`, or
  `FAILED` / `CLEANUP_BLOCKED` when the owner record does not match.
- **Release:** `PROPOSED -> APPROVED -> DEPLOYED -> SUPERSEDED`, or `FAILED`
  when the staging smoke check fails (staging keeps its previous generation).

## Rules that hold everywhere

- A completion is accepted only if the task's epoch, the lease nonce and the
  runner all match. Cancel wins over a late success.
- Artifacts are re-hashed before every preview, cache hit, evidence export
  and deploy.
- A cache hit never stands in for tests: jobs that produce a JUnit report
  cannot be marked `cache: true`.
- An approval names the candidate hash (the evidence manifest digest). If
  the evidence changes, the approval no longer applies. The proposer cannot
  approve.
- Preview cleanup moves the route first and deletes only folders whose
  owner record matches.
- Every state change is one transaction under a lock file and emits an
  audit event.

See [the ADRs](adr/) for why the main choices were made.
