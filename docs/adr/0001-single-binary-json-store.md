# ADR 0001: one binary and a JSON state file

**Status:** accepted

**Context.** The plan targets PostgreSQL with row locks and an outbox. This
project has to run on a laptop with nothing but Go and Git, and be easy to
read.

**Decision.** Keep all authoritative state in `db/state.json`. Every change
is one transaction: take an exclusive lock file, load, apply, write a temp
file, fsync, rename. The store's clock plays the role of database time.

**Consequences.** Simple, atomic and inspectable; backups are a tarball.
One writer only, so the Kubernetes example runs one replica with
`Recreate`. Throughput is fine for the plan's local profile (claim p95 about
5 ms with 200 ready tasks) but this is not a team-scale database.
