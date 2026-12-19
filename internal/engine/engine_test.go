package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pipelineforge/internal/fixtures"
	"pipelineforge/internal/store"
)

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
}

// setup makes an engine with a trusted fixture repository.
func setup(t *testing.T) (*Engine, string) {
	t.Helper()
	needGit(t)
	e, err := Open(t.TempDir(), Config{LeaseDuration: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.ApprovedRoot, "fixture-site")
	if _, err := fixtures.CreateRepo(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RegisterRepo(dir, "", "maintainer"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.TrustRepo("fixture-site", "maintainer"); err != nil {
		t.Fatal(err)
	}
	return e, dir
}

func runState(t *testing.T, e *Engine, id string) (*store.Run, map[string]*store.Task) {
	t.Helper()
	var r store.Run
	tasks := map[string]*store.Task{}
	e.Store.View(func(st *store.State, _ time.Time) error {
		r = *st.Runs[id]
		for _, tk := range RunTasks(st, id) {
			cp := *tk
			tasks[tk.Node] = &cp
		}
		return nil
	})
	return &r, tasks
}

func work(t *testing.T, e *Engine) {
	t.Helper()
	w := &Worker{E: e, RunnerID: "runner-test"}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := w.RunUntilIdle(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRepoTrustAndRoot(t *testing.T) {
	needGit(t)
	e, err := Open(t.TempDir(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	fixtures.CreateRepo(outside)
	if _, err := e.RegisterRepo(outside, "", "m"); KindOf(err) != Denied {
		t.Fatalf("outside root: want denied, got %v", err)
	}
	dir := filepath.Join(e.ApprovedRoot, "fixture-site")
	fixtures.CreateRepo(dir)
	if _, err := e.RegisterRepo(dir, "", "m"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Submit("fixture-site", "HEAD", "", "dev"); KindOf(err) != Denied {
		t.Fatalf("untrusted repo: want denied, got %v", err)
	}
}

func TestSnapshotsAreImmutable(t *testing.T) {
	e, dir := setup(t)
	s1, _, err := e.Snapshot("fixture-site", "main")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "VERSION"), []byte("2.0.0\n"), 0o644)
	if _, err := fixtures.CommitAll(dir, 1, "bump"); err != nil {
		t.Fatal(err)
	}
	s2, _, _ := e.Snapshot("fixture-site", "main")
	if s1.Commit == s2.Commit || s1.SourceDigest == s2.SourceDigest {
		t.Fatal("a new commit must give a new snapshot")
	}
	again, _, _ := e.Snapshot("fixture-site", s1.Commit)
	if again.SourceDigest != s1.SourceDigest {
		t.Fatal("moving the branch must not change an earlier snapshot")
	}
	if _, _, err := e.Snapshot("fixture-site", "no-such-branch"); err == nil || !strings.Contains(err.Error(), "BLOCKED_SOURCE") {
		t.Fatalf("missing revision must be BLOCKED_SOURCE, got %v", err)
	}
	// A symlink in the tree is rejected before admission.
	os.Symlink("/etc/passwd", filepath.Join(dir, "app", "link"))
	fixtures.CommitAll(dir, 2, "link")
	if _, err := e.Submit("fixture-site", "HEAD", "", "dev"); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("symlink: got %v", err)
	}
}

func TestEndToEndRunAndRerunAreReproducible(t *testing.T) {
	e, _ := setup(t)
	r1, err := e.Submit("fixture-site", "HEAD", "push:main:1", "dev")
	if err != nil {
		t.Fatal(err)
	}
	// Same trigger, same inputs: idempotent replay.
	if again, err := e.Submit("fixture-site", "HEAD", "push:main:1", "dev"); err != nil || again.ID != r1.ID {
		t.Fatalf("replay: %v", err)
	}
	work(t, e)
	run, tasks := runState(t, e, r1.ID)
	if run.State != store.RunSucceeded {
		t.Fatalf("run %s: %+v", run.State, tasks)
	}
	site := tasks["package"].Outputs["site"]
	if site == "" || tasks["test"].Outputs["junit"] == "" {
		t.Fatal("outputs missing")
	}
	r2, err := e.Rerun(r1.ID, "dev")
	if err != nil {
		t.Fatal(err)
	}
	work(t, e)
	run2, tasks2 := runState(t, e, r2.ID)
	if run2.State != store.RunSucceeded || tasks2["package"].Outputs["site"] != site || run2.GraphHash != run.GraphHash {
		t.Fatal("rerun of the same revision must give the same graph and artifact digest")
	}
	// Logs are redacted.
	var logf string
	e.Store.View(func(st *store.State, _ time.Time) error {
		for _, a := range st.Attempts {
			if a.RunID == r1.ID && a.Node == "test" {
				logf = a.LogFile
			}
		}
		return nil
	})
	b, _ := os.ReadFile(filepath.Join(e.Data, logf))
	if strings.Contains(string(b), "pf_synthetic") || !strings.Contains(string(b), "[REDACTED]") {
		t.Fatalf("log not redacted:\n%s", b)
	}
	// Workspaces are never left behind.
	if ents, _ := os.ReadDir(filepath.Join(e.Data, "work")); len(ents) != 0 {
		t.Fatalf("%d workspaces left behind", len(ents))
	}
}

func TestFailureSkipsDescendants(t *testing.T) {
	e, dir := setup(t)
	os.WriteFile(filepath.Join(dir, "app", "greeting.txt"), []byte("Hi\n"), 0o644)
	fixtures.CommitAll(dir, 1, "break greeting")
	r, err := e.Submit("fixture-site", "HEAD", "", "dev")
	if err != nil {
		t.Fatal(err)
	}
	work(t, e)
	run, tasks := runState(t, e, r.ID)
	if run.State != store.RunFailed || tasks["test"].State != store.TaskFailed || tasks["package"].State != store.TaskSkipped || tasks["lint"].State != store.TaskSucceeded {
		t.Fatalf("got run %s, lint %s, test %s, package %s", run.State, tasks["lint"].State, tasks["test"].State, tasks["package"].State)
	}
	if tasks["test"].Retries != 0 {
		t.Fatal("a test failure must not be retried")
	}
}

func TestUnsafePipelineIsDeniedBeforeEnqueue(t *testing.T) {
	e, dir := setup(t)
	os.WriteFile(filepath.Join(dir, ".pipelineforge", "pipeline.yml"), []byte(fixtures.UnsafePipeline()), 0o644)
	fixtures.CommitAll(dir, 1, "unsafe")
	_, err := e.Submit("fixture-site", "HEAD", "", "dev")
	if KindOf(err) != Invalid {
		t.Fatalf("want invalid, got %v", err)
	}
	for _, want := range []string{"privileged", "unpinned_image", "unsafe_path"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %s in %v", want, err)
		}
	}
	e.Store.View(func(st *store.State, _ time.Time) error {
		if len(st.Runs) != 0 {
			t.Fatal("nothing may be enqueued")
		}
		return nil
	})
}

// A fake clock lets the lease tests run without waiting.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func leaseEngine(t *testing.T) (*Engine, *fakeClock, string) {
	e, _ := setup(t)
	c := &fakeClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	e.Store.SetClock(c.now)
	r, err := e.Submit("fixture-site", "HEAD", "", "dev")
	if err != nil {
		t.Fatal(err)
	}
	return e, c, r.ID
}

func TestFencingRejectsStaleAttempt(t *testing.T) {
	e, c, runID := leaseEngine(t)
	ghost, _ := e.Claim("runner-a")
	if ghost == nil || ghost.Node != "lint" || ghost.Epoch != 1 {
		t.Fatalf("claim: %+v", ghost)
	}
	if err := e.Start(ghost); err != nil {
		t.Fatal(err)
	}
	if again, _ := e.Claim("runner-b"); again != nil {
		t.Fatal("a leased task must not be claimed twice")
	}
	c.t = c.t.Add(31 * time.Second)
	if _, err := e.Heartbeat(ghost); !errors.Is(err, ErrStale) {
		t.Fatal("an expired lease must not be revived")
	}
	if n, _ := e.Reap(); n != 1 {
		t.Fatal("reaper should expire one lease")
	}
	_, tasks := runState(t, e, runID)
	if tasks["lint"].State != store.TaskRetryWait || tasks["lint"].Retries != 1 {
		t.Fatalf("after loss: %s", tasks["lint"].State)
	}
	if l, _ := e.Claim("runner-b"); l != nil {
		t.Fatal("must wait for backoff")
	}
	c.t = c.t.Add(3 * time.Second)
	fresh, _ := e.Claim("runner-b")
	if fresh == nil || fresh.Epoch != 2 {
		t.Fatalf("reclaim: %+v", fresh)
	}
	e.Start(fresh)
	// The ghost wakes up and reports success: it must be rejected.
	if err := e.Complete(ghost, Outcome{Success: true}); !errors.Is(err, ErrStale) {
		t.Fatalf("stale complete: %v", err)
	}
	if err := e.Complete(fresh, Outcome{Success: true}); err != nil {
		t.Fatal(err)
	}
	_, tasks = runState(t, e, runID)
	if tasks["lint"].State != store.TaskSucceeded || tasks["test"].State != store.TaskReady {
		t.Fatalf("lint %s test %s", tasks["lint"].State, tasks["test"].State)
	}
}

func TestRetriesAreBounded(t *testing.T) {
	e, c, runID := leaseEngine(t)
	for i := 0; i < 3; i++ {
		l, _ := e.Claim("runner-a")
		if l == nil {
			t.Fatalf("round %d: nothing to claim", i)
		}
		c.t = c.t.Add(31 * time.Second)
		e.Reap()
		c.t = c.t.Add(10 * time.Second)
	}
	run, tasks := runState(t, e, runID)
	if tasks["lint"].State != store.TaskFailed || run.State != store.RunFailed || tasks["package"].State != store.TaskSkipped {
		t.Fatalf("lint %s run %s", tasks["lint"].State, run.State)
	}
	if Backoff(10, "x") > 61*time.Second || Backoff(1, "x") < 2*time.Second {
		t.Fatal("backoff out of bounds")
	}
}

func TestCancelBeatsLateCompletion(t *testing.T) {
	e, _, runID := leaseEngine(t)
	l, _ := e.Claim("runner-a")
	e.Start(l)
	if _, err := e.Cancel(runID, 99, "", "dev"); KindOf(err) != Conflict {
		t.Fatal("a stale expected version must conflict")
	}
	if _, err := e.Cancel(runID, 0, "stop", "dev"); err != nil {
		t.Fatal(err)
	}
	if c, _ := e.Heartbeat(l); !c {
		t.Fatal("heartbeat must report the cancel")
	}
	if err := e.Complete(l, Outcome{Success: true, Outputs: map[string]OutputMeta{}}); err != nil {
		t.Fatal(err)
	}
	run, tasks := runState(t, e, runID)
	if run.State != store.RunCanceled || tasks["lint"].State != store.TaskCanceled || tasks["test"].State != store.TaskSkipped {
		t.Fatalf("run %s lint %s test %s", run.State, tasks["lint"].State, tasks["test"].State)
	}
	if _, err := e.Cancel(runID, 0, "", "dev"); KindOf(err) != Conflict {
		t.Fatal("finished runs are immutable")
	}
}

func TestRunningJobIsCanceled(t *testing.T) {
	e, dir := setup(t)
	p := filepath.Join(dir, ".pipelineforge", "pipeline.yml")
	b, _ := os.ReadFile(p)
	os.WriteFile(p, []byte(strings.Replace(string(b), `argv: ["sh", "scripts/lint.sh"]`, `argv: ["sleep", "30"]`, 1)), 0o644)
	fixtures.CommitAll(dir, 1, "slow lint")
	e.Cfg.LeaseDuration = 600 * time.Millisecond
	r, err := e.Submit("fixture-site", "HEAD", "", "dev")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(700 * time.Millisecond)
		e.Cancel(r.ID, 0, "", "dev")
	}()
	start := time.Now()
	work(t, e)
	if time.Since(start) > 10*time.Second {
		t.Fatal("cancel did not stop the job")
	}
	run, tasks := runState(t, e, r.ID)
	if run.State != store.RunCanceled || tasks["lint"].State != store.TaskCanceled {
		t.Fatalf("run %s lint %s", run.State, tasks["lint"].State)
	}
}

func TestFairnessAlternatesRepositories(t *testing.T) {
	e, _ := setup(t)
	dir2 := filepath.Join(e.ApprovedRoot, "second-site")
	fixtures.CreateRepo(dir2)
	e.RegisterRepo(dir2, "", "m")
	e.TrustRepo("second-site", "m")
	e.Cfg.MaxPerRepo = 4
	for i := 0; i < 2; i++ {
		e.Submit("fixture-site", "HEAD", "", "dev")
		e.Submit("second-site", "HEAD", "", "dev")
	}
	var order []string
	for i := 0; i < 4; i++ {
		l, _ := e.Claim("r")
		e.Store.View(func(st *store.State, _ time.Time) error {
			order = append(order, st.Repos[st.Runs[l.RunID].RepoID].Name)
			return nil
		})
	}
	for i := 1; i < len(order); i++ {
		if order[i] == order[i-1] {
			t.Fatalf("claims did not alternate: %v", order)
		}
	}
	if l, _ := e.Claim("r"); l != nil {
		t.Fatal("slot limit of 4 must hold")
	}
}
