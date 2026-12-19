# Plan coverage

How this build maps to the 18 capabilities and six work packages of the
PipelineForge design plan. "Local stand-in" means
the behaviour and rules are implemented and tested, but on local parts
instead of the plan's production dependencies.

| # | Capability | Status | Where |
|---|---|---|---|
| C01 | Repository registration and immutable snapshots | Done | `internal/source`, approved root, trust policy |
| C02 | Pipeline schema and deterministic DAG compiler | Done (v1 schema, resources, cache) | `internal/compiler`, `internal/yamlite`, fuzzed |
| C03 | Trigger intake and reconciliation | Done (signed webhooks, dedupe, sequences, quarantine, PR reconciler, push to main) | `engine/webhook.go`, `POST /v1/webhooks` |
| C04 | Durable scheduler and dependency execution | Done (fair round-robin, CPU/memory admission, backlog quota) | `engine/sched.go`, `engine/admission.go` |
| C05 | Fenced runner leases and recovery | Done | epoch + nonce + runner, reaper, bounded retries |
| C06 | Isolated build and test execution | Local stand-in | fresh workspace, scrubbed env, process-group timeout. Not a VM boundary |
| C07 | Task outcomes, retry and cancellation | Done | optimistic `expected_version` on cancel |
| C08 | Log streaming and redaction | Done | JSON log records, SSE with `Last-Event-ID`, redaction fuzzed |
| C09 | Artifact publication and integrity | Done | sha256 CAS, re-verify on read, self-repair on republish |
| C10 | Content-addressed build cache | Done | signed, partitioned, fully re-verified; tests never cached |
| C11 | Test reports and release evidence | Done | JUnit parsing, SPDX 2.3 SBOM, Ed25519 evidence v2 |
| C12 | Preview generation and lifecycle | Done | generations, owner records, route-first cleanup, TTL sweep |
| C13 | Kubernetes preview isolation and readiness | Local stand-in | owned folders + health probe; example manifests in `deploy/kubernetes` (not applied) |
| C14 | Infrastructure plans and resource budgets | Partial | resource classes and budgets; no OpenTofu modules |
| C15 | Release approval and staging deployment | Done | gate, two-person approval bound to candidate hash, smoke check |
| C16 | Rollback and recovery verification | Done | rollback to last verified artifact; backup, verify, restore |
| C17 | Identity, authorization and audit | Done | five roles, repository grants, hashed tokens, audit log |
| C18 | Observability, administration and distribution | Done | Prometheus metrics, GC, health/readiness, Docker image, CI workflow |

## Work packages

| Package | Scope | State |
|---|---|---|
| W1 Foundation and executable compiler | C01-C03, C17 | Done |
| W2 Durable execution and isolation | C04-C08 | Done except VM isolation |
| W3 Artifacts, cache and evidence | C09-C11 | Done |
| W4 Preview environments and infrastructure | C12-C14 | Local stand-ins; no live cluster |
| W5 Release governance and recovery | C15-C16 | Done |
| W6 Qualification, packaging and publication | C17-C18 | Tests, fuzzing, benchmarks, Docker, CI written. Docker build and CI not yet run |

## Plan benchmarks

`pfctl bench` measures the two latency targets the plan sets for the local
profile, and CI runs it. See [benchmarks.svg](benchmarks.svg).

| Scenario | Target p95 | Measured p95 (one laptop-class container) |
|---|---|---|
| Compile 100 jobs / ~480 edges | 100 ms | about 2 to 4 ms |
| Claim with 200 ready tasks | 250 ms | about 3 to 5 ms |

## Not yet

- Disposable VM or microVM runners and egress policy.
- PostgreSQL store with outbox (the JSON store is single-writer).
- GitHub App installation flow and Checks API.
- Real Kubernetes namespaces with Helm, quotas and network policy.
- OpenTofu modules for runners and clusters.
- Sigstore/Cosign signatures and SLSA provenance.
