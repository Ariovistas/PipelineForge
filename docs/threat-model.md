# Threat model

Scope: one PipelineForge instance on a developer machine or a small team
server, building repositories its operators chose to trust. STRIDE-style,
with what this build does and what it leaves open.

## Assets

Source snapshots, build outputs and the staging site; the evidence signing
key; the webhook secret; user tokens; the audit log; the decision of what
reaches staging.

## Trust boundaries

1. Git host or local caller -> `POST /v1/webhooks` (unauthenticated network input)
2. Browser or CLI -> API (bearer tokens, roles)
3. Pipeline file in the repository -> compiler (repository authors)
4. Job processes -> runner and data folder (build scripts)
5. Data folder at rest (anyone with file access)

## Threats and controls

| Threat | Control | Status |
|---|---|---|
| Forged or replayed webhook starts work | HMAC-SHA256 over the raw body, constant-time compare; dedupe by delivery id + body digest; sequence numbers make old deliveries `STALE`; bad ones quarantined | Done, tested |
| Token theft from the browser | Token read once from the URL fragment, kept in `sessionStorage`, fragment cleared; query tokens accepted only for the SSE GET | Done |
| Privilege escalation over the API | Role matrix on every route; repository grants for maintainers; proposer cannot approve; approval bound to candidate hash | Done, tested over HTTP |
| Stolen user token | Only hashes stored; `user disable` revokes at once; tokens can be rotated | Done |
| Malicious pipeline options | Unknown fields refused; no shells, env, secrets, volumes or privileged; digest-pinned images; outputs only under `out/` | Done, fuzzed |
| Path tricks in source | Symlinks, submodules, odd modes, case collisions and `..` rejected at snapshot time; repositories only inside the approved root | Done |
| Secrets leaking into logs | Redaction patterns for tokens, passwords, keys, JWTs and cloud key formats; terminal escapes stripped; known secret values redacted exactly | Done, fuzzed |
| Lost runner overwrites results | Fenced leases: epoch + nonce + runner checked on every completion | Done, tested |
| Cache poisoning | Entries Ed25519-signed, partitioned per repository, keyed on every input, and fully re-verified (bytes too) on each hit; test jobs never cached | Done, tested |
| Tampered artifacts or evidence | CAS re-hash on every read; evidence signature + manifest digest + artifact re-hash on verify | Done, tested |
| Bad release reaches staging | Gate (green run, tests present, evidence verifies), two-person approval, smoke check with automatic keep-previous | Done, tested |
| Denial of service by queue flooding | Per-repository backlog quota, CPU/memory admission, request body limits (webhooks 1 MiB, pipelines 256 KiB), JUnit size and entity limits | Done |
| Hostile build script | **Not contained.** The local runner is a fresh workspace with a scrubbed environment, not a sandbox. Jobs run as the service user | Open (plan: disposable VMs) |
| Evidence key theft | Key is a local file written with mode 0600; backups contain it | Open (plan: KMS or HSM) |
| Network exposure | Loopback by default; `--allow-remote` required; no TLS in-process | Use a reverse proxy with TLS |

## Out of scope

Multi-tenant isolation, untrusted public pull requests, supply-chain
attestation beyond the signed evidence (no Sigstore/Cosign), and high
availability.
