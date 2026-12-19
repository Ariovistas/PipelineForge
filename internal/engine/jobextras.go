package engine

import (
	"fmt"
	"os"
	"runtime"
	"sort"
	"time"

	"pipelineforge/internal/cache"
	"pipelineforge/internal/junit"
	"pipelineforge/internal/store"
)

// CacheProfile names the execution profile that goes into cache keys.
// Changing the runner (for example to a microVM) must change every key.
const CacheProfile = "local-process/v1"

// cacheKey builds the full cache key for one job attempt.
func (e *Engine) cacheKey(jc *jobContext) cache.Key {
	ins := make([]string, 0, len(jc.inputDigests))
	for k, d := range jc.inputDigests {
		ins = append(ins, k+"="+d)
	}
	sort.Strings(ins)
	return cache.Key{
		Compiler:     jc.compiler,
		Image:        jc.job.Image,
		Platform:     runtime.GOOS + "/" + runtime.GOARCH + "/" + CacheProfile,
		SpecHash:     jc.job.SpecHash,
		SourceDigest: jc.snap.SourceDigest,
		Inputs:       ins,
		Partition:    jc.repo,
	}
}

// lookupCache returns a cached outcome for a cacheable job, or nil.
func (e *Engine) lookupCache(jc *jobContext, k cache.Key) (*Outcome, string) {
	r := e.Cache.Lookup(k)
	e.Store.Update(func(st *store.State, now time.Time) error {
		switch {
		case r.Hit:
			st.Count("cache_hits_total", 1)
		case r.Reject:
			st.Count("cache_rejected_total", 1)
			st.Emit(now, "cache", "cache.rejected", jc.repo, r.Reason)
		default:
			st.Count("cache_misses_total", 1)
		}
		return nil
	})
	if !r.Hit {
		return nil, r.Reason
	}
	o := &Outcome{Success: true, Cached: true, CacheKey: r.Entry.Key, Outputs: map[string]OutputMeta{},
		Detail: fmt.Sprintf("reused verified outputs of %s", r.Entry.FromRun)}
	for n, out := range r.Entry.Outputs {
		o.Outputs[n] = OutputMeta{Digest: out.Digest, Size: out.Size, MediaType: out.MediaType}
	}
	return o, r.Reason
}

// storeCache records a fresh, verified result.
func (e *Engine) storeCache(k cache.Key, o *Outcome, l *Lease) {
	outs := map[string]cache.Output{}
	for n, m := range o.Outputs {
		outs[n] = cache.Output{Digest: m.Digest, Size: m.Size, MediaType: m.MediaType}
	}
	if key, err := e.Cache.Put(k, outs, l.RunID, l.AttemptID, e.Store.Now()); err == nil {
		o.CacheKey = key
	}
}

// testSummary parses a JUnit report. An unreadable or malformed report is
// a failure of the job, never a silent pass.
func testSummary(path string, digest string) (*store.TestSummary, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	r, err := junit.Parse(b)
	if err != nil {
		return nil, err
	}
	return &store.TestSummary{Suites: r.Suites, Tests: r.Tests, Failures: r.Failures, Errors: r.Errors,
		Skipped: r.Skipped, TimeMS: int64(r.Seconds * 1000), Digest: digest}, nil
}
