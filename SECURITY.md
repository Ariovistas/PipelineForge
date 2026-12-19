# Security policy

PipelineForge is a portfolio and learning project. It is built carefully,
but it has not had an external review. Read these limits before pointing it
at anything real. The full analysis is in [docs/threat-model.md](docs/threat-model.md).

## Supported versions

| Version | Supported |
|---|---|
| 1.0.x | yes |
| 0.1.x | no |

## Reporting a vulnerability

Please use GitHub's private vulnerability reporting on this repository
(**Security > Report a vulnerability**) rather than a public issue. Include
steps to reproduce and the version. Never include real secrets or tokens in
a report; the demo's synthetic values are enough to show most problems.

## What it protects against

- **Unsafe pipelines** are refused before anything is queued: privileged
  options, secrets, env and volume injection, shells, interpolation,
  tag-only images and output paths outside `out/`.
- **Untrusted repositories**: only paths inside the approved root can be
  registered, and each starts disabled until its trust policy is approved.
  Snapshots reject symlinks, submodules, odd modes and case collisions; Git
  runs with hooks and remote protocols off.
- **Forged webhooks**: HMAC-SHA256 over the raw body with a constant-time
  compare; replays and out-of-order deliveries change nothing; failures are
  quarantined and start no work.
- **API misuse**: loopback by default; every `/v1` route needs a bearer token
  and the right role; tokens are stored only as hashes and can be revoked
  instantly; the proposer of a release cannot approve it; approvals are bound
  to the candidate hash.
- **Lost or duplicated runners**: completions must match the lease epoch,
  nonce and runner.
- **Tampering**: artifacts are re-hashed on every use; cache entries and
  evidence are Ed25519-signed and re-verified; a cache hit never replaces tests.
- **Secrets in logs**: common token, password, key and JWT patterns and
  known secret values are redacted before storage; terminal escapes are stripped.
- **Resource exhaustion**: queue quotas, CPU/memory admission, body size
  limits and JUnit entity limits.

## What it does not protect against

- **The local runner is not an isolation boundary.** Jobs run as the service
  user with a scrubbed environment and a fresh workspace. Only build
  repositories you trust. The plan's answer is disposable VMs.
- **Key custody.** The evidence key and webhook secret are files in
  `<data>/keys` (mode 0600), and backups contain them.
- **Transport security.** There is no TLS in the server. Expose it only
  through a reverse proxy that terminates TLS, and keep `--allow-remote` off
  otherwise.
- **Scale and availability.** The JSON store is single-writer.

## Secrets in this repository

There are none. Test and demo values are synthetic and labelled as such
(for example `pf_synthetic_0000_not_a_real_secret`). Keys and tokens are
generated at run time into the data folder, which `.gitignore` excludes.
