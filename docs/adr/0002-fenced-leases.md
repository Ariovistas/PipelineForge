# ADR 0002: fenced leases instead of trusting runners

**Status:** accepted

**Context.** A runner can stall, lose its network or be duplicated, then
report late. Without fencing, a late success could overwrite a retry or a
cancel.

**Decision.** Each claim increments the task's epoch and issues a random
nonce. Heartbeats and completions must present runner, epoch and nonce. The
reaper expires leases by store time and moves tasks to `RETRY_WAIT` with
bounded backoff. Anything that does not match is recorded as
`attempt.stale_rejected`.

**Consequences.** Correctness does not depend on runners behaving. The demo
shows a "ghost" runner whose late success is rejected.
