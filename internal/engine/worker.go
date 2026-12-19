package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"pipelineforge/internal/artifacts"
	"pipelineforge/internal/cache"
	"pipelineforge/internal/compiler"
	"pipelineforge/internal/logs"
	"pipelineforge/internal/runner"
	"pipelineforge/internal/store"
)

// Worker is the runner supervisor: it claims tasks, runs each attempt in a
// fresh workspace, keeps the lease alive, publishes verified outputs and
// commits the result. It never holds a state transaction while a job runs.
type Worker struct {
	E        *Engine
	RunnerID string
	Slots    int
	Out      io.Writer // progress lines; nil for silence
	mu       sync.Mutex
}

func (w *Worker) say(format string, a ...any) {
	if w.Out == nil {
		return
	}
	w.mu.Lock()
	fmt.Fprintf(w.Out, format+"\n", a...)
	w.mu.Unlock()
}

// RunUntilIdle works until no task is running, ready or waiting to retry.
func (w *Worker) RunUntilIdle(ctx context.Context) error {
	if err := runner.Supported(); err != nil {
		return &Error{Kind: Unavailable, Msg: err.Error()}
	}
	slots := w.Slots
	if slots <= 0 {
		slots = w.E.Cfg.MaxSlots
	}
	done := make(chan struct{}, slots)
	active := 0
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := w.E.Reap(); err != nil {
			return err
		}
		for active < slots {
			l, err := w.E.Claim(w.RunnerID)
			if err != nil {
				return err
			}
			if l == nil {
				break
			}
			active++
			go func(l *Lease) {
				w.Execute(ctx, l)
				done <- struct{}{}
			}(l)
		}
		if active == 0 {
			wait, err := w.nextRetry()
			if err != nil {
				return err
			}
			if wait < 0 {
				return nil
			}
			w.say("  waiting %s for a retry backoff", wait.Round(time.Millisecond))
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return ctx.Err()
			}
			continue
		}
		select {
		case <-done:
			active--
		case <-time.After(250 * time.Millisecond):
		case <-ctx.Done():
		}
	}
}

// nextRetry returns how long until the earliest retry is due, or -1.
func (w *Worker) nextRetry() (time.Duration, error) {
	wait := time.Duration(-1)
	err := w.E.Store.View(func(st *store.State, now time.Time) error {
		for _, t := range st.Tasks {
			if t.State == store.TaskRetryWait || (activeTask(t.State)) {
				d := t.ReadyAt.Sub(now)
				if activeTask(t.State) {
					// Another supervisor holds it; look again after its lease.
					if a := st.Attempts[t.Attempt]; a != nil {
						d = a.LeaseUntil.Sub(now) + 10*time.Millisecond
					}
				}
				if d < 0 {
					d = 0
				}
				if wait < 0 || d < wait {
					wait = d
				}
			}
		}
		return nil
	})
	return wait, err
}

type jobContext struct {
	job          compiler.Job
	compiler     string
	snap         store.Snapshot
	repo         string
	inputs       []runner.Input
	inputDigests map[string]string // "job/name" -> digest
}

func (w *Worker) load(l *Lease) (*jobContext, error) {
	jc := &jobContext{inputDigests: map[string]string{}}
	err := w.E.Store.View(func(st *store.State, _ time.Time) error {
		run := st.Runs[l.RunID]
		g, err := GraphOf(run)
		if err != nil {
			return err
		}
		jc.compiler = g.Compiler
		for _, j := range g.Jobs {
			if j.ID == l.Node {
				jc.job = j
			}
		}
		jc.snap = *st.Snapshots[run.SnapshotID]
		jc.repo = run.RepoID
		for _, n := range jc.job.Needs {
			dep := st.Tasks[l.RunID+"/"+n]
			for name, d := range dep.Outputs {
				p, err := w.E.CAS.Path(d)
				if err != nil {
					return err
				}
				jc.inputs = append(jc.inputs, runner.Input{Job: n, Name: name, Src: p})
				jc.inputDigests[n+"/"+name] = d
			}
		}
		return nil
	})
	return jc, err
}

// Execute runs one leased attempt to completion.
func (w *Worker) Execute(ctx context.Context, l *Lease) {
	tag := fmt.Sprintf("%s %s epoch %d", strings.TrimPrefix(l.RunID, ""), l.Node, l.Epoch)
	if err := w.E.Start(l); err != nil {
		w.say("  %s: %v", tag, err)
		return
	}
	jc, err := w.load(l)
	if err != nil {
		w.E.Complete(l, Outcome{ExitCode: -1, Detail: "supervisor: " + err.Error()})
		return
	}
	for _, in := range jc.inputs {
		d, _ := artifacts.HashFile(in.Src)
		if err := w.E.CAS.Verify(d); err != nil || filepath.Base(in.Src) != strings.TrimPrefix(d, "sha256:") {
			w.E.Complete(l, Outcome{ExitCode: -1, Detail: "input " + in.Job + "/" + in.Name + " failed verification"})
			return
		}
	}
	var ckey cache.Key
	if jc.job.Cache {
		ckey = w.E.cacheKey(jc)
		if o, why := w.E.lookupCache(jc, ckey); o != nil {
			if err := w.E.Complete(l, *o); err == nil {
				w.say("  %-9s cache hit (%s), outputs re-verified", l.Node, ShortDigest(o.CacheKey))
			}
			return
		} else {
			w.say("  %-9s cache miss: %s", l.Node, why)
		}
	}
	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var fencedOff, cancelSeen bool
	var hbMu sync.Mutex
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(w.E.Cfg.LeaseDuration / 3)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				c, err := w.E.Heartbeat(l)
				hbMu.Lock()
				if errors.Is(err, ErrStale) {
					fencedOff = true
					cancel()
				} else if c {
					cancelSeen = true
					cancel()
				}
				hbMu.Unlock()
			}
		}
	}()
	w.say("  %-9s running  (attempt %s, epoch %d, runner %s)", l.Node, l.AttemptID, l.Epoch, l.RunnerID)
	logRel := filepath.Join("logs", l.AttemptID+".log")
	lw, lerr := logs.Create(filepath.Join(w.E.Data, "logs", l.AttemptID+".jsonl"), filepath.Join(w.E.Data, logRel), nil)
	if lerr != nil {
		close(stop)
		w.E.Complete(l, Outcome{ExitCode: -1, Infra: true, Detail: "supervisor: log store: " + lerr.Error()})
		return
	}
	res := runner.Run(jctx, runner.Spec{
		LogSink:     lw,
		SnapshotDir: filepath.Join(w.E.Data, jc.snap.Dir),
		WorkRoot:    filepath.Join(w.E.Data, "work"),
		Argv:        jc.job.Argv,
		Timeout:     time.Duration(jc.job.TimeoutSeconds) * time.Second,
		Outputs:     outputsOf(jc.job),
		Inputs:      jc.inputs,
		Env: map[string]string{
			"PF_RUN": l.RunID, "PF_JOB": l.Node, "PF_ATTEMPT": l.AttemptID, "PF_EPOCH": strconv.Itoa(l.Epoch),
			"PF_COMMIT": jc.snap.Commit, "PF_REPO": jc.repo, "SOURCE_DATE_EPOCH": strconv.FormatInt(jc.snap.CommitTime, 10),
		},
	})
	close(stop)
	defer runner.Cleanup(res.Workspace) // no workspace is ever reused

	if res.Err != "" {
		lw.Write([]byte("[pipelineforge] " + res.Err + "\n"))
	}
	lw.Close()

	o := Outcome{ExitCode: res.ExitCode, TimedOut: res.TimedOut, Canceled: res.Canceled, LogFile: logRel, Detail: res.Err, Redactions: lw.Redactions()}
	if p, ok := res.Outputs["junit"]; ok {
		d, _ := artifacts.HashFile(p)
		ts, err := testSummary(p, d)
		if err != nil && res.Success() {
			res.ExitCode, res.Err = 1, "invalid JUnit report: "+err.Error()
			o.ExitCode, o.Detail = 1, res.Err
		}
		o.Tests = ts
	}
	hbMu.Lock()
	o.Canceled = o.Canceled && cancelSeen
	stale := fencedOff
	hbMu.Unlock()
	if stale {
		w.say("  %-9s stopped: lease lost, result discarded", l.Node)
		w.E.Complete(l, o) // will be rejected and audited
		return
	}
	if res.Success() {
		o.Success = true
		o.Outputs = map[string]OutputMeta{}
		for name, p := range res.Outputs {
			d, n, err := w.E.CAS.Publish(p, artifacts.MaxSize)
			if err != nil {
				o.Success, o.Detail = false, fmt.Sprintf("output %s rejected: %v", name, err)
				break
			}
			o.Outputs[name] = OutputMeta{Digest: d, Size: n, MediaType: mediaType(p)}
		}
		if o.Success && jc.job.Cache {
			w.E.storeCache(ckey, &o, l)
		}
	}
	err = w.E.Complete(l, o)
	switch {
	case errors.Is(err, ErrStale):
		w.say("  %-9s result rejected: lease was superseded (fenced)", l.Node)
	case err != nil:
		w.say("  %-9s commit failed: %v", l.Node, err)
	case o.Success:
		var parts []string
		for name, m := range o.Outputs {
			parts = append(parts, name+"="+ShortDigest(m.Digest))
		}
		w.say("  %-9s succeeded %s", l.Node, strings.Join(parts, " "))
	case o.Canceled:
		w.say("  %-9s canceled", l.Node)
	default:
		why := o.Detail
		if why == "" {
			why = fmt.Sprintf("exit code %d", o.ExitCode)
		}
		if o.TimedOut {
			why = "timed out"
		}
		w.say("  %-9s failed: %s", l.Node, why)
	}
}

func outputsOf(j compiler.Job) map[string]string {
	m := map[string]string{}
	for _, o := range j.Outputs {
		m[o.Name] = o.Path
	}
	return m
}

func mediaType(p string) string {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".html", ".htm":
		return "text/html"
	case ".xml":
		return "application/xml"
	case ".json":
		return "application/json"
	case ".txt", ".log":
		return "text/plain"
	case ".tar":
		return "application/x-tar"
	case ".gz", ".tgz":
		return "application/gzip"
	}
	return "application/octet-stream"
}
