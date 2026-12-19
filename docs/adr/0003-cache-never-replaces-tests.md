# ADR 0003: the build cache never stands in for tests

**Status:** accepted

**Context.** A cache hit skips work. If a test job could hit, a release
could ship on tests that never ran against the current inputs.

**Decision.** Only jobs that declare outputs and opt in with `cache: true`
are cacheable, and the compiler refuses `cache: true` on a job that
produces a `junit` report. Entries are signed, partitioned by repository and
keyed on compiler version, image digest, platform, the job spec, the source
digest and predecessor artifact digests. Every hit re-checks the signature,
the partition, the key and the bytes of every output.

**Consequences.** Some build time is spent re-running tests, by design. A
tampered or damaged entry is evicted and the job runs fresh (demo step 13).
