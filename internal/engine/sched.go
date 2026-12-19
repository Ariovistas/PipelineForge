package engine

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"time"

	"pipelineforge/internal/store"
)

// Lease is what a runner gets from a claim. Every later call must present
// all of it; a mismatch means the runner no longer has authority.
type Lease struct {
	AttemptID string    `json:"attempt_id"`
	TaskKey   string    `json:"task_key"`
	RunID     string    `json:"run_id"`
	Node      string    `json:"node"`
	Epoch     int       `json:"epoch"`
	RunnerID  string    `json:"runner_id"`
	Nonce     string    `json:"nonce"`
	Deadline  time.Time `json:"deadline"`
}

// ErrStale means the attempt was fenced off: its epoch is no longer the
// authoritative one, so its result is discarded.
var ErrStale = errors.New("stale attempt: its lease was superseded, so the result was not published")

// OutputMeta describes one verified output blob.
type OutputMeta struct {
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	MediaType string `json:"media_type"`
}

// Outcome is a runner's report of a finished attempt.
type Outcome struct {
	Success  bool
	ExitCode int
	TimedOut bool
	Canceled bool
	Detail   string
	LogFile  string
	Outputs  map[string]OutputMeta
	// Infra marks a failure of the runner or its supervisor (for example
	// the guest could not start), as opposed to the job's own exit status.
	// Infrastructure failures are retried with backoff; test failures never.
	Infra      bool
	Cached     bool
	CacheKey   string
	Tests      *store.TestSummary
	Redactions int
}

func terminalTask(s string) bool {
	switch s {
	case store.TaskSucceeded, store.TaskFailed, store.TaskCanceled, store.TaskSkipped:
		return true
	}
	return false
}

func activeTask(s string) bool { return s == store.TaskLeased || s == store.TaskRunning }

func terminalRun(s string) bool {
	return s == store.RunSucceeded || s == store.RunFailed || s == store.RunCanceled
}

// Claim leases the next eligible task, or returns nil when there is none.
// Repositories take turns; within a repository the oldest ready task wins.
func (e *Engine) Claim(runnerID string) (*Lease, error) {
	var out *Lease
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		promoteRetries(st, now)
		total := 0
		perRepo := map[string]int{}
		cands := map[string][]*store.Task{}
		var used Class
		for _, t := range st.Tasks {
			run := st.Runs[t.RunID]
			if activeTask(t.State) {
				total++
				perRepo[run.RepoID]++
				c := ClassOf(t.Resources)
				used.CPU += c.CPU
				used.MemMiB += c.MemMiB
			}
			if t.State == store.TaskReady && !run.Canceled && !terminalRun(run.State) {
				cands[run.RepoID] = append(cands[run.RepoID], t)
			}
		}
		if total >= e.Cfg.MaxSlots || len(cands) == 0 {
			return nil
		}
		var repos []string
		for r := range st.Repos {
			repos = append(repos, r)
		}
		sort.Strings(repos)
		start := 0
		for i, r := range repos {
			if r == st.RepoTurn {
				start = i + 1
			}
		}
		var pick *store.Task
		for k := 0; k < len(repos) && pick == nil; k++ {
			r := repos[(start+k)%len(repos)]
			list := cands[r]
			if len(list) == 0 || perRepo[r] >= e.Cfg.MaxPerRepo {
				continue
			}
			sort.Slice(list, func(a, b int) bool {
				x, y := list[a], list[b]
				if !x.ReadyAt.Equal(y.ReadyAt) {
					return x.ReadyAt.Before(y.ReadyAt)
				}
				rx, ry := st.Runs[x.RunID], st.Runs[y.RunID]
				if !rx.CreatedAt.Equal(ry.CreatedAt) {
					return rx.CreatedAt.Before(ry.CreatedAt)
				}
				if x.RunID != y.RunID {
					return x.RunID < y.RunID
				}
				return x.Index < y.Index
			})
			for _, t := range list {
				c := ClassOf(t.Resources)
				if used.CPU+c.CPU <= e.Cfg.CPUBudget && used.MemMiB+c.MemMiB <= e.Cfg.MemBudgetMiB {
					pick = t
					break
				}
			}
			if pick != nil {
				st.RepoTurn = r
			}
		}
		if pick == nil {
			return nil
		}
		run := st.Runs[pick.RunID]
		pick.Epoch++
		a := &store.Attempt{ID: st.NextID("att"), TaskKey: pick.Key, RunID: pick.RunID, Node: pick.Node, Epoch: pick.Epoch,
			RunnerID: runnerID, Nonce: nonce(), LeaseUntil: now.Add(e.Cfg.LeaseDuration), ClaimedAt: now}
		st.Attempts[a.ID] = a
		pick.State, pick.Attempt, pick.UpdatedAt = store.TaskLeased, a.ID, now
		if run.State == store.RunQueued {
			run.State = store.RunRunning
			t := now
			run.StartedAt = &t
			run.Version++
		}
		st.Emit(now, runnerID, "task.leased", pick.Key, fmt.Sprintf("attempt %s epoch %d", a.ID, a.Epoch))
		out = &Lease{AttemptID: a.ID, TaskKey: pick.Key, RunID: pick.RunID, Node: pick.Node, Epoch: a.Epoch,
			RunnerID: runnerID, Nonce: a.Nonce, Deadline: a.LeaseUntil}
		return nil
	})
	return out, err
}

func promoteRetries(st *store.State, now time.Time) {
	for _, t := range st.Tasks {
		if t.State == store.TaskRetryWait && !now.Before(t.ReadyAt) {
			t.State, t.UpdatedAt = store.TaskReady, now
		}
	}
}

// fenced checks that l is still the authoritative attempt.
func fenced(st *store.State, l *Lease) (*store.Task, *store.Attempt, bool) {
	t := st.Tasks[l.TaskKey]
	a := st.Attempts[l.AttemptID]
	if t == nil || a == nil {
		return t, a, false
	}
	ok := t.Epoch == l.Epoch && t.Attempt == l.AttemptID && a.Epoch == l.Epoch && a.Nonce == l.Nonce &&
		a.RunnerID == l.RunnerID && a.FinishedAt == nil && activeTask(t.State)
	return t, a, ok
}

// Start marks a leased attempt as running.
func (e *Engine) Start(l *Lease) error {
	return e.Store.Update(func(st *store.State, now time.Time) error {
		t, a, ok := fenced(st, l)
		if !ok {
			return ErrStale
		}
		t.State, t.UpdatedAt = store.TaskRunning, now
		a.StartedAt = &now
		st.Emit(now, l.RunnerID, "task.running", t.Key, fmt.Sprintf("epoch %d", l.Epoch))
		return nil
	})
}

// Heartbeat extends a lease. It reports whether the run was canceled.
func (e *Engine) Heartbeat(l *Lease) (bool, error) {
	cancel := false
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		_, a, ok := fenced(st, l)
		if !ok {
			return ErrStale
		}
		if now.After(a.LeaseUntil) {
			return ErrStale // expired leases are not revived
		}
		a.LeaseUntil = now.Add(e.Cfg.LeaseDuration)
		l.Deadline = a.LeaseUntil
		cancel = st.Runs[l.RunID].Canceled
		return nil
	})
	return cancel, err
}

// Complete commits an attempt's result with a compare-and-swap on its epoch.
// Output bytes must already be verified in the artifact store.
func (e *Engine) Complete(l *Lease, o Outcome) error {
	stale := false
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		t, a, ok := fenced(st, l)
		if !ok || now.After(a.LeaseUntil) {
			stale = true
			st.Count("fencing_rejections_total", 1)
			st.Emit(now, l.RunnerID, "attempt.stale_rejected", l.TaskKey, fmt.Sprintf("attempt %s epoch %d tried to report after losing its lease", l.AttemptID, l.Epoch))
			return nil
		}
		run := st.Runs[t.RunID]
		a.FinishedAt = &now
		a.LogFile = o.LogFile
		code := o.ExitCode
		a.ExitCode = &code
		a.Detail = o.Detail
		a.Cached, a.CacheKey, a.Redactions = o.Cached, o.CacheKey, o.Redactions
		t.Attempt, t.UpdatedAt = "", now
		t.Tests = o.Tests
		switch {
		case run.Canceled || o.Canceled:
			a.Outcome = "CANCELED"
			t.State, t.Reason = store.TaskCanceled, "run canceled"
			skipDescendants(st, run.ID, t.Node, "run canceled", now)
		case o.Success:
			a.Outcome = "SUCCEEDED"
			if o.Cached {
				a.Outcome = "CACHED"
			}
			t.State, t.Reason, t.Cached = store.TaskSucceeded, "", o.Cached
			t.Outputs = map[string]string{}
			for name, m := range o.Outputs {
				t.Outputs[name] = m.Digest
				if _, ok := st.Artifacts[m.Digest]; !ok {
					st.Artifacts[m.Digest] = &store.Artifact{Digest: m.Digest, Size: m.Size, MediaType: m.MediaType, VerifiedAt: now}
				}
			}
			releaseDependents(st, run.ID, now)
		case o.Infra && t.Retries < e.Cfg.MaxRetries:
			a.Outcome = "INFRA_ERROR"
			t.Retries++
			t.State = store.TaskRetryWait
			t.ReadyAt = now.Add(Backoff(t.Retries, a.ID))
			t.Reason = fmt.Sprintf("infrastructure failure (%s); automatic retry %d of %d", o.Detail, t.Retries, e.Cfg.MaxRetries)
			st.Emit(now, l.RunnerID, "task.retry_wait", t.Key, t.Reason)
			return nil
		default:
			a.Outcome = "FAILED"
			if o.Infra {
				a.Outcome = "INFRA_ERROR"
			}
			reason := o.Detail
			if o.TimedOut {
				a.Outcome, reason = "TIMED_OUT", "timed out"
			} else if reason == "" {
				reason = fmt.Sprintf("exit code %d", o.ExitCode)
			}
			t.State, t.Reason = store.TaskFailed, reason
			skipDescendants(st, run.ID, t.Node, "needs "+t.Node+", which failed", now)
		}
		st.Emit(now, l.RunnerID, "task."+lower(t.State), t.Key, fmt.Sprintf("attempt %s epoch %d: %s", a.ID, a.Epoch, a.Outcome))
		finalize(st, run, now)
		return nil
	})
	if err != nil {
		return err
	}
	if stale {
		return ErrStale
	}
	return nil
}

// Reap expires lost leases. A lost attempt is retried with backoff up to
// MaxRetries times; after that the task fails.
func (e *Engine) Reap() (int, error) {
	n := 0
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		for _, t := range st.Tasks {
			if !activeTask(t.State) {
				continue
			}
			a := st.Attempts[t.Attempt]
			if a == nil || !now.After(a.LeaseUntil) {
				continue
			}
			n++
			run := st.Runs[t.RunID]
			a.Outcome, a.FinishedAt, a.Detail = "LOST", &now, "lease expired without a result"
			t.Attempt, t.UpdatedAt = "", now
			st.Emit(now, "reaper", "attempt.lost", t.Key, fmt.Sprintf("attempt %s epoch %d", a.ID, a.Epoch))
			switch {
			case run.Canceled:
				t.State, t.Reason = store.TaskCanceled, "run canceled"
				skipDescendants(st, run.ID, t.Node, "run canceled", now)
			case t.Retries < e.Cfg.MaxRetries:
				t.Retries++
				t.State = store.TaskRetryWait
				t.ReadyAt = now.Add(Backoff(t.Retries, a.ID))
				t.Reason = fmt.Sprintf("runner lost; automatic retry %d of %d", t.Retries, e.Cfg.MaxRetries)
				st.Emit(now, "reaper", "task.retry_wait", t.Key, t.Reason)
			default:
				t.State, t.Reason = store.TaskFailed, "runner lost; automatic retries used up"
				skipDescendants(st, run.ID, t.Node, "needs "+t.Node+", which failed", now)
				st.Emit(now, "reaper", "task.failed", t.Key, t.Reason)
			}
			finalize(st, run, now)
		}
		return nil
	})
	return n, err
}

// Backoff is min(60 s, 2^n s) plus up to 250 ms of jitter derived from
// the attempt ID, so it is bounded and reproducible.
func Backoff(n int, seed string) time.Duration {
	base := time.Duration(1<<uint(n)) * time.Second
	if base > 60*time.Second {
		base = 60 * time.Second
	}
	h := sha256.Sum256([]byte(seed))
	return base + time.Duration(binary.BigEndian.Uint16(h[:2])%250)*time.Millisecond
}

// Cancel records a cancel intent. expectedVersion 0 skips the version check.
func (e *Engine) Cancel(runID string, expectedVersion int, reason, actor string) (*store.Run, error) {
	var out *store.Run
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		run, err := FindRun(st, runID)
		if err != nil {
			return err
		}
		if terminalRun(run.State) {
			return errf(Conflict, "run %s already finished as %s", run.ID, run.State)
		}
		if expectedVersion > 0 && expectedVersion != run.Version {
			return errf(Conflict, "run %s changed (version %d, expected %d); reload and retry", run.ID, run.Version, expectedVersion)
		}
		if reason == "" {
			reason = "canceled by " + actor
		}
		run.Canceled, run.CancelReason = true, reason
		run.Version++
		for _, t := range RunTasks(st, run.ID) {
			switch t.State {
			case store.TaskReady, store.TaskRetryWait:
				t.State, t.Reason, t.UpdatedAt = store.TaskCanceled, "run canceled", now
			case store.TaskBlocked:
				t.State, t.Reason, t.UpdatedAt = store.TaskSkipped, "run canceled", now
			}
		}
		st.Emit(now, actor, "run.cancel_requested", run.ID, reason)
		finalize(st, run, now)
		out = run
		return nil
	})
	return out, err
}

func releaseDependents(st *store.State, runID string, now time.Time) {
	tasks := RunTasks(st, runID)
	state := map[string]string{}
	for _, t := range tasks {
		state[t.Node] = t.State
	}
	for _, t := range tasks {
		if t.State != store.TaskBlocked {
			continue
		}
		ok := true
		for _, n := range t.Needs {
			if state[n] != store.TaskSucceeded {
				ok = false
			}
		}
		if ok {
			t.State, t.ReadyAt, t.UpdatedAt = store.TaskReady, now, now
		}
	}
}

func skipDescendants(st *store.State, runID, node, reason string, now time.Time) {
	tasks := RunTasks(st, runID)
	frontier := map[string]bool{node: true}
	changed := true
	for changed {
		changed = false
		for _, t := range tasks {
			if t.State != store.TaskBlocked {
				continue
			}
			for _, n := range t.Needs {
				if frontier[n] {
					t.State, t.Reason, t.UpdatedAt = store.TaskSkipped, reason, now
					frontier[t.Node] = true
					changed = true
					break
				}
			}
		}
	}
}

func finalize(st *store.State, run *store.Run, now time.Time) {
	if terminalRun(run.State) {
		return
	}
	all, ok := true, true
	for _, t := range RunTasks(st, run.ID) {
		if !terminalTask(t.State) {
			all = false
		}
		if t.State != store.TaskSucceeded {
			ok = false
		}
	}
	if !all {
		return
	}
	switch {
	case run.Canceled:
		run.State = store.RunCanceled
	case ok:
		run.State = store.RunSucceeded
	default:
		run.State = store.RunFailed
	}
	run.FinishedAt = &now
	run.Version++
	st.Emit(now, "scheduler", "run."+lower(run.State), run.ID, "")
}

func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}
