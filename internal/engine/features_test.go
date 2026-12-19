package engine

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pipelineforge/internal/fixtures"
	"pipelineforge/internal/sbom"
	"pipelineforge/internal/store"
)

func submitAndWork(t *testing.T, e *Engine) (*store.Run, map[string]*store.Task) {
	t.Helper()
	r, err := e.Submit("fixture-site", "HEAD", "", "dev")
	if err != nil {
		t.Fatal(err)
	}
	work(t, e)
	return runState(t, e, r.ID)
}

func TestCacheHitOnRerunAndTestsNeverCached(t *testing.T) {
	e, _ := setup(t)
	r1, t1 := submitAndWork(t, e)
	if r1.State != store.RunSucceeded || t1["bundle"].Cached {
		t.Fatalf("first run: %s cached=%v", r1.State, t1["bundle"].Cached)
	}
	r2, err := e.Rerun(r1.ID, "dev")
	if err != nil {
		t.Fatal(err)
	}
	work(t, e)
	_, t2 := runState(t, e, r2.ID)
	if !t2["bundle"].Cached || t2["test"].Cached || t2["lint"].Cached {
		t.Fatalf("cache: bundle=%v test=%v lint=%v", t2["bundle"].Cached, t2["test"].Cached, t2["lint"].Cached)
	}
	if t2["bundle"].Outputs["bundle"] != t1["bundle"].Outputs["bundle"] {
		t.Fatal("a cache hit must give the same digest")
	}
	var c map[string]int64
	e.Store.View(func(st *store.State, _ time.Time) error { c = st.Counters; return nil })
	if c["cache_hits_total"] != 1 || c["cache_misses_total"] != 1 {
		t.Fatalf("counters %v", c)
	}
}

func TestCacheEntryTamperOrBlobCorruptionRunsFresh(t *testing.T) {
	for _, mode := range []string{"entry", "blob", "partition"} {
		t.Run(mode, func(t *testing.T) {
			e, _ := setup(t)
			r1, t1 := submitAndWork(t, e)
			switch mode {
			case "entry":
				files, _ := filepath.Glob(filepath.Join(e.Data, "cache", "*", "*.json"))
				for _, f := range files {
					b, _ := os.ReadFile(f)
					os.WriteFile(f, bytes.Replace(b, []byte("bundle"), []byte("bundlf"), 1), 0o600)
				}
			case "blob":
				p, _ := e.CAS.Path(t1["bundle"].Outputs["bundle"])
				os.Chmod(p, 0o600)
				os.WriteFile(p, []byte("evil"), 0o600)
			case "partition":
				// Move the entry to another repository's partition.
				files, _ := filepath.Glob(filepath.Join(e.Data, "cache", "*", "*.json"))
				for _, f := range files {
					dst := filepath.Join(e.Data, "cache", "repo_other", filepath.Base(f))
					os.MkdirAll(filepath.Dir(dst), 0o700)
					os.Rename(f, dst)
				}
			}
			r2, _ := e.Rerun(r1.ID, "dev")
			work(t, e)
			rs, t2 := runState(t, e, r2.ID)
			if t2["bundle"].Cached {
				t.Fatalf("%s: a damaged or foreign entry was trusted", mode)
			}
			if mode == "blob" {
				// the package step needs the corrupted bundle; the fresh run republishes it
				if t2["bundle"].State != store.TaskSucceeded {
					t.Fatalf("bundle %s", t2["bundle"].State)
				}
				return
			}
			if rs.State != store.RunSucceeded {
				t.Fatalf("%s: run %s", mode, rs.State)
			}
		})
	}
}

func TestInvalidJUnitFailsTheJob(t *testing.T) {
	e, dir := setup(t)
	os.WriteFile(filepath.Join(dir, "scripts", "test.sh"), []byte("#!/bin/sh\nmkdir -p out\necho '<testsuite tests=\"2\"><testcase name=\"a\"/></testsuite>' > out/junit.xml\n"), 0o644)
	fixtures.CommitAll(dir, 1, "bad report")
	r, ts := submitAndWork(t, e)
	if r.State != store.RunFailed || ts["test"].State != store.TaskFailed || !strings.Contains(ts["test"].Reason, "JUnit") {
		t.Fatalf("run %s test %s %q", r.State, ts["test"].State, ts["test"].Reason)
	}
}

func TestReleaseGate(t *testing.T) {
	e, dir := setup(t)
	r1, _ := submitAndWork(t, e)
	rel, err := e.ProposeRelease(r1.ID, "site", "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(rel.Gate) < 5 {
		t.Fatalf("gate %v", rel.Gate)
	}
	os.WriteFile(filepath.Join(dir, "scripts", "test.sh"), []byte("#!/bin/sh\nmkdir -p out\necho '<testsuite tests=\"0\"></testsuite>' > out/junit.xml\n"), 0o644)
	fixtures.CommitAll(dir, 1, "no tests")
	r2, _ := submitAndWork(t, e)
	if r2.State != store.RunSucceeded {
		t.Fatalf("zero-test run should still be green: %s", r2.State)
	}
	if _, err := e.ProposeRelease(r2.ID, "site", "m"); KindOf(err) != Denied || !strings.Contains(err.Error(), "no tests") {
		t.Fatalf("gate should refuse a run with no tests: %v", err)
	}
}

func TestSBOMIsDeterministicAndInEvidence(t *testing.T) {
	e, _ := setup(t)
	r1, _ := submitAndWork(t, e)
	m1, err := e.BuildEvidence(r1.ID)
	if err != nil {
		t.Fatal(err)
	}
	r2, _ := e.Rerun(r1.ID, "dev")
	work(t, e)
	m2, _ := e.BuildEvidence(r2.ID)
	if m1.SBOM == "" || m1.SBOM != m2.SBOM {
		t.Fatalf("SBOM digests %s %s", m1.SBOM, m2.SBOM)
	}
	p, _ := e.CAS.Path(m1.SBOM)
	b, _ := os.ReadFile(p)
	sum, err := sbom.Summarize(b)
	if err != nil || sum.Files < 8 || sum.Packages != 2 {
		t.Fatalf("summary %+v %v", sum, err)
	}
	if m1.Tests == nil || m1.Tests.Tests != 3 || m1.Schema != "pipelineforge.evidence/v2" {
		t.Fatalf("manifest %+v", m1)
	}
}

func TestSmokeCheckFailsReleaseAndKeepsStaging(t *testing.T) {
	e, dir := setup(t)
	r1, _ := submitAndWork(t, e)
	rel1, _ := e.ProposeRelease(r1.ID, "site", "m")
	e.ApproveRelease(rel1.ID, "r", rel1.CandidateHash)
	if _, err := e.DeployRelease(rel1.ID, "o"); err != nil {
		t.Fatal(err)
	}
	page := fixtures.File("app/page.html")
	os.WriteFile(filepath.Join(dir, "app", "page.html"), []byte(strings.Replace(page, `content="ok"`, `content="down"`, 1)), 0o644)
	fixtures.CommitAll(dir, 1, "unhealthy")
	r2, _ := submitAndWork(t, e)
	rel2, err := e.ProposeRelease(r2.ID, "site", "m")
	if err != nil {
		t.Fatal(err)
	}
	e.ApproveRelease(rel2.ID, "r", rel2.CandidateHash)
	if _, err := e.DeployRelease(rel2.ID, "o"); KindOf(err) != Verify {
		t.Fatalf("want verify error, got %v", err)
	}
	e.Store.View(func(st *store.State, _ time.Time) error {
		if st.Releases[rel2.ID].State != "FAILED" || st.Staging.Generation != 1 || st.Staging.ReleaseID != rel1.ID {
			t.Fatalf("release %s staging gen %d rel %s", st.Releases[rel2.ID].State, st.Staging.Generation, st.Staging.ReleaseID)
		}
		h := st.Staging.History
		if len(h) != 2 || h[1].Kind != "failed" {
			t.Fatalf("history %+v", h)
		}
		return nil
	})
}

func TestAdmissionResourcesAndBacklog(t *testing.T) {
	e, _ := setup(t)
	e.Cfg.MaxQueuedRuns = 2
	for i := 0; i < 2; i++ {
		if _, err := e.Submit("fixture-site", "HEAD", fmt.Sprintf("k%d", i), "dev"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Submit("fixture-site", "HEAD", "k9", "dev"); KindOf(err) != Quota {
		t.Fatalf("backlog: %v", err)
	}
	// With a 2-CPU budget, one medium task fills the pool.
	e.Cfg.CPUBudget = 2
	e.Store.Update(func(st *store.State, now time.Time) error {
		for _, tk := range st.Tasks {
			tk.Resources, tk.State, tk.ReadyAt = "medium", store.TaskReady, now
		}
		return nil
	})
	l1, _ := e.Claim("r1")
	l2, _ := e.Claim("r2")
	if l1 == nil || l2 != nil {
		t.Fatalf("claims under a 2-CPU budget: %v %v", l1 != nil, l2 != nil)
	}
	e.Cfg.CPUBudget = 1
	e.Cfg.MaxQueuedRuns = 20
	big := strings.Replace(fixtures.File(".pipelineforge/pipeline.yml"), "resources: medium", "resources: large", 1)
	_ = big
}

func signed(e *Engine, id, body string) http.Header {
	h := http.Header{}
	h.Set("X-GitHub-Event", "pull_request")
	h.Set("X-GitHub-Delivery", id)
	h.Set("X-Hub-Signature-256", SignWebhook(e.Cfg.WebhookSecret, []byte(body)))
	return h
}

func prBody(action string, seq int, sha string) string {
	return fmt.Sprintf(`{"action":%q,"number":5,"sequence":%d,"repository":{"name":"fixture-site"},"pull_request":{"number":5,"head":{"sha":%q}}}`, action, seq, sha)
}

func TestWebhookLifecycle(t *testing.T) {
	e, dir := setup(t)
	head, _ := fixtures.Git(dir, 0, "rev-parse", "HEAD")
	b := prBody("opened", 1, head)
	res, err := e.ReceiveWebhook(signed(e, "d1", b), []byte(b))
	if err != nil || res.RunID == "" {
		t.Fatalf("opened: %v %+v", err, res)
	}
	work(t, e)
	if err := e.ReconcileAll(); err != nil {
		t.Fatal(err)
	}
	if e.PreviewDir("fixture-site", 5) == "" {
		t.Fatal("preview not routed")
	}
	// Duplicate, stale and conflicting replays.
	if r, err := e.ReceiveWebhook(signed(e, "d1", b), []byte(b)); err != nil || !r.Duplicate {
		t.Fatalf("duplicate: %v", err)
	}
	b2 := prBody("synchronize", 1, head)
	if r, _ := e.ReceiveWebhook(signed(e, "d2", b2), []byte(b2)); r.Delivery.State != "STALE" {
		t.Fatalf("stale: %s", r.Delivery.State)
	}
	if _, err := e.ReceiveWebhook(signed(e, "d1", b2), []byte(b2)); KindOf(err) != Conflict {
		t.Fatalf("same id, different body: %v", err)
	}
	// Closing removes the preview.
	b3 := prBody("closed", 2, head)
	if _, err := e.ReceiveWebhook(signed(e, "d3", b3), []byte(b3)); err != nil {
		t.Fatal(err)
	}
	if e.PreviewDir("fixture-site", 5) != "" {
		t.Fatal("preview still routed after close")
	}
	var runs int
	e.Store.View(func(st *store.State, _ time.Time) error { runs = len(st.Runs); return nil })
	if runs != 1 {
		t.Fatalf("replays must not create runs: %d", runs)
	}
}

func TestWebhookSignatureAndShape(t *testing.T) {
	e, _ := setup(t)
	b := prBody("opened", 1, strings.Repeat("a", 40))
	h := signed(e, "x1", b)
	if _, err := e.ReceiveWebhook(h, []byte(b+" ")); KindOf(err) != Denied {
		t.Fatalf("changed body: %v", err)
	}
	h.Del("X-Hub-Signature-256")
	if _, err := e.ReceiveWebhook(h, []byte(b)); KindOf(err) != Denied {
		t.Fatalf("unsigned: %v", err)
	}
	bad := prBody("opened", 1, "main")
	if _, err := e.ReceiveWebhook(signed(e, "x2", bad), []byte(bad)); KindOf(err) != Invalid {
		t.Fatalf("branch name as head: %v", err)
	}
	var q int64
	var runs int
	e.Store.View(func(st *store.State, _ time.Time) error {
		q, runs = st.Counters["webhook_quarantined_total"], len(st.Runs)
		return nil
	})
	if q != 2 || runs != 0 {
		t.Fatalf("quarantined %d runs %d", q, runs)
	}
	if _, err := e.ReceiveWebhook(signed(e, "x3", "{}"), bytes.Repeat([]byte("a"), MaxWebhookBytes+1)); KindOf(err) != Invalid {
		t.Fatalf("oversize: %v", err)
	}
}

func TestPushToMainQueuesRun(t *testing.T) {
	e, dir := setup(t)
	head, _ := fixtures.Git(dir, 0, "rev-parse", "HEAD")
	b := fmt.Sprintf(`{"ref":"refs/heads/main","after":%q,"repository":{"name":"fixture-site"}}`, head)
	h := signed(e, "p1", b)
	h.Set("X-GitHub-Event", "push")
	res, err := e.ReceiveWebhook(h, []byte(b))
	if err != nil || res.RunID == "" {
		t.Fatalf("push: %v %+v", err, res)
	}
}

func TestRoleMatrix(t *testing.T) {
	cases := []struct {
		role string
		act  Action
		ok   bool
	}{
		{"viewer", ActView, true}, {"viewer", ActRunSubmit, false}, {"viewer", ActReleaseApprove, false},
		{"maintainer", ActRunSubmit, true}, {"maintainer", ActReleaseApprove, false}, {"maintainer", ActReleaseDeploy, false},
		{"reviewer", ActReleaseApprove, true}, {"reviewer", ActReleaseDeploy, false}, {"reviewer", ActRunSubmit, false},
		{"operator", ActReleaseDeploy, true}, {"operator", ActReleaseApprove, false}, {"operator", ActRunCancel, true},
		{"admin", ActUserManage, true}, {"operator", ActUserManage, false},
	}
	for _, c := range cases {
		p := &Principal{Name: "x", Role: c.role}
		if p.Can(c.act, "") != c.ok {
			t.Errorf("%s %s: want %v", c.role, c.act, c.ok)
		}
	}
	scoped := &Principal{Name: "s", Role: "maintainer", Repos: []string{"repo_a"}}
	if !scoped.Can(ActRunSubmit, "repo_a") || scoped.Can(ActRunSubmit, "repo_b") {
		t.Error("repository grants are not enforced")
	}
	var nilP *Principal
	if nilP.Can(ActView, "") {
		t.Error("nil principal allowed")
	}
}

func TestUsersAndTokens(t *testing.T) {
	e, _ := setup(t)
	if _, err := e.AddUser("Bad Name", "viewer", nil, "a"); KindOf(err) != Invalid {
		t.Fatalf("bad name: %v", err)
	}
	if _, err := e.AddUser("ana", "superuser", nil, "a"); KindOf(err) != Invalid {
		t.Fatalf("bad role: %v", err)
	}
	if _, err := e.AddUser("ana", "maintainer", []string{"fixture-site"}, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddUser("ana", "viewer", nil, "a"); KindOf(err) != Conflict {
		t.Fatalf("dup: %v", err)
	}
	tok, err := e.IssueToken("ana", "a")
	if err != nil || !strings.HasPrefix(tok, "pft_") {
		t.Fatal(err)
	}
	p := e.Authenticate(tok)
	if p == nil || p.Name != "ana" || len(p.Repos) != 1 {
		t.Fatalf("auth %+v", p)
	}
	var stored string
	e.Store.View(func(st *store.State, _ time.Time) error { stored = st.Users["ana"].TokenHash; return nil })
	if strings.Contains(stored, tok) || !strings.HasPrefix(stored, "sha256:") {
		t.Fatal("token must be stored only as a hash")
	}
	tok2, _ := e.IssueToken("ana", "a")
	if e.Authenticate(tok) != nil || e.Authenticate(tok2) == nil {
		t.Fatal("reissue must revoke the old token")
	}
	e.DisableUser("ana", "a")
	if e.Authenticate(tok2) != nil {
		t.Fatal("disabled user authenticated")
	}
	if e.Authenticate("pft_nope") != nil || e.Authenticate("") != nil {
		t.Fatal("garbage authenticated")
	}
}

func TestBackupVerifyRestore(t *testing.T) {
	e, _ := setup(t)
	r1, _ := submitAndWork(t, e)
	var buf bytes.Buffer
	m, err := e.Backup(&buf)
	if err != nil || len(m.Files) < 5 {
		t.Fatalf("backup %v", err)
	}
	if _, err := VerifyBackup(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatal(err)
	}
	// A flipped byte anywhere fails verification.
	bad := append([]byte{}, buf.Bytes()...)
	bad[len(bad)/2] ^= 0xff
	if _, err := VerifyBackup(bytes.NewReader(bad)); err == nil {
		t.Fatal("damaged backup verified")
	}
	dst := t.TempDir()
	if _, err := Restore(bytes.NewReader(buf.Bytes()), dst); err != nil {
		t.Fatal(err)
	}
	e2, err := Open(dst, Config{})
	if err != nil {
		t.Fatal(err)
	}
	env, err := e2.ExportEvidence(r1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.VerifyEvidence(env); err != nil {
		t.Fatalf("restored evidence: %v", err)
	}
	if _, err := Restore(bytes.NewReader(buf.Bytes()), dst); KindOf(err) != Conflict {
		t.Fatalf("restore into non-empty folder: %v", err)
	}
}

func TestGCKeepsReferencedAndDeletesOrphans(t *testing.T) {
	e, _ := setup(t)
	r1, t1 := submitAndWork(t, e)
	orphan := filepath.Join(t.TempDir(), "orphan.txt")
	os.WriteFile(orphan, []byte("nobody points at me"), 0o600)
	d, _, err := e.CAS.Publish(orphan, 1024)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := e.PlanGC(0)
	if len(plan.Delete) != 1 || plan.Delete[0] != d {
		t.Fatalf("plan %+v", plan)
	}
	n, _ := e.ApplyGC(plan, 0, "admin")
	if n != 1 {
		t.Fatalf("deleted %d", n)
	}
	if err := e.CAS.Verify(t1["package"].Outputs["site"]); err != nil {
		t.Fatalf("GC removed a referenced output: %v", err)
	}
	if _, err := e.BuildEvidence(r1.ID); err != nil {
		t.Fatal(err)
	}
}

func TestMetricsAndReady(t *testing.T) {
	e, _ := setup(t)
	submitAndWork(t, e)
	m, err := e.Metrics()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`pipelineforge_runs{state="SUCCEEDED"} 1`, "pipelineforge_cpu_budget 8", "pipelineforge_cache_misses_total 1", "# TYPE pipelineforge_tasks gauge"} {
		if !strings.Contains(m, want) {
			t.Errorf("metrics missing %q", want)
		}
	}
	if err := e.Ready(); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaV1StateMigrates(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "db"), 0o700)
	v1 := `{"schema":1,"seq":3,"repos":{},"snapshots":{},"runs":{},"tasks":{},"attempts":{},"artifacts":{},"previews":{},"releases":{},"staging":{"generation":0,"updated_at":"2026-12-01T00:00:00Z"},"events":[]}`
	os.WriteFile(filepath.Join(dir, "db", "state.json"), []byte(v1), 0o600)
	e, err := Open(dir, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddUser("ana", "viewer", nil, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "db", "state.v1.json.bak")); err != nil {
		t.Fatal("no v1 backup kept")
	}
	b, _ := os.ReadFile(filepath.Join(dir, "db", "state.json"))
	if !strings.Contains(string(b), `"schema": 2`) {
		t.Fatal("state not rewritten as schema 2")
	}
	os.WriteFile(filepath.Join(dir, "db", "state.json"), []byte(`{"schema":99}`), 0o600)
	if _, err := e.AddUser("bo", "viewer", nil, "a"); err == nil {
		t.Fatal("a future schema must be refused")
	}
}
