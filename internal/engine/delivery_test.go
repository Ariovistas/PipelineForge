package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pipelineforge/internal/fixtures"
	"pipelineforge/internal/store"
)

func succeededRun(t *testing.T, e *Engine) string {
	t.Helper()
	r, err := e.Submit("fixture-site", "HEAD", "", "dev")
	if err != nil {
		t.Fatal(err)
	}
	work(t, e)
	if run, _ := runState(t, e, r.ID); run.State != store.RunSucceeded {
		t.Fatalf("run %s is %s", r.ID, run.State)
	}
	return r.ID
}

func TestPreviewLifecycle(t *testing.T) {
	e, dir := setup(t)
	run1 := succeededRun(t, e)
	p, err := e.OpenPreview("fixture-site", 7, run1, "site", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if p.State != "READY" || p.Generation != 1 || p.Route == "" {
		t.Fatalf("preview %+v", p)
	}
	page, err := os.ReadFile(filepath.Join(e.PreviewDir("fixture-site", 7), "index.html"))
	if err != nil || !strings.Contains(string(page), "Hello from PipelineForge") {
		t.Fatalf("preview page: %v", err)
	}
	first := p.Route

	os.WriteFile(filepath.Join(dir, "VERSION"), []byte("2.0.0\n"), 0o644)
	fixtures.CommitAll(dir, 1, "v2")
	run2 := succeededRun(t, e)
	p, err = e.OpenPreview("fixture-site", 7, run2, "site", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if p.Generation != 2 || p.Route == first {
		t.Fatalf("update did not swap route: %+v", p)
	}
	if _, err := os.Stat(e.nsDir(first)); !os.IsNotExist(err) {
		t.Fatal("old generation was not deleted")
	}
	p, err = e.ClosePreview("fixture-site", 7, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if p.State != "CLOSED" || p.Route != "" {
		t.Fatalf("close: %+v", p)
	}
	ents, _ := os.ReadDir(filepath.Join(e.Data, "previews"))
	if len(ents) != 0 {
		t.Fatalf("%d namespaces left after close", len(ents))
	}
}

func TestPreviewNeedsSucceededRun(t *testing.T) {
	e, dir := setup(t)
	os.WriteFile(filepath.Join(dir, "app", "greeting.txt"), []byte("nope\n"), 0o644)
	fixtures.CommitAll(dir, 1, "break")
	r, _ := e.Submit("fixture-site", "HEAD", "", "dev")
	work(t, e)
	if _, err := e.OpenPreview("fixture-site", 3, r.ID, "site", "dev"); err == nil {
		t.Fatal("preview from a failed run was allowed")
	}
}

func TestPreviewDeleteRespectsOwnership(t *testing.T) {
	e, _ := setup(t)
	run1 := succeededRun(t, e)
	p, err := e.OpenPreview("fixture-site", 9, run1, "site", "dev")
	if err != nil {
		t.Fatal(err)
	}
	// Someone swaps the owner record: cleanup must refuse to delete.
	os.WriteFile(filepath.Join(e.nsDir(p.Route), ".owner.json"), []byte(`{"uid":"someone-else"}`), 0o600)
	p, err = e.ClosePreview("fixture-site", 9, "dev")
	if p == nil || p.State != "CLEANUP_BLOCKED" {
		t.Fatalf("want CLEANUP_BLOCKED, got %+v, %v", p, err)
	}
}

func TestEvidenceTamperIsDetected(t *testing.T) {
	e, _ := setup(t)
	run1 := succeededRun(t, e)
	env, err := e.ExportEvidence(run1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.VerifyEvidence(env); err != nil {
		t.Fatalf("fresh evidence: %v", err)
	}
	bad := strings.Replace(string(env), `"run_id": "`+run1, `"run_id": "run_999999`, 1)
	if bad == string(env) {
		bad = strings.Replace(string(env), run1, "run_999999", 1)
	}
	if _, err := e.VerifyEvidence([]byte(bad)); KindOf(err) != Verify {
		t.Fatalf("tampered evidence: want verify error, got %v", err)
	}
}

func TestReleaseNeedsSecondPersonAndRollsBack(t *testing.T) {
	e, dir := setup(t)
	run1 := succeededRun(t, e)
	rel, err := e.ProposeRelease(run1, "site", "maintainer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.DeployRelease(rel.ID, "maintainer"); KindOf(err) != Denied {
		t.Fatalf("deploy without approval: %v", err)
	}
	if _, err := e.ApproveRelease(rel.ID, "maintainer", rel.CandidateHash); KindOf(err) != Denied {
		t.Fatalf("self approval: %v", err)
	}
	if _, err := e.ApproveRelease(rel.ID, "reviewer", "sha256:"+strings.Repeat("1", 64)); KindOf(err) != Conflict {
		t.Fatalf("wrong candidate: %v", err)
	}
	if _, err := e.ApproveRelease(rel.ID, "reviewer", rel.CandidateHash); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DeployRelease(rel.ID, "maintainer"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Rollback("maintainer"); err == nil {
		t.Fatal("rollback with no previous release was allowed")
	}

	os.WriteFile(filepath.Join(dir, "VERSION"), []byte("2.0.0\n"), 0o644)
	fixtures.CommitAll(dir, 1, "v2")
	run2 := succeededRun(t, e)
	rel2, _ := e.ProposeRelease(run2, "site", "maintainer")
	if _, err := e.ApproveRelease(rel2.ID, "reviewer", rel2.CandidateHash); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DeployRelease(rel2.ID, "maintainer"); err != nil {
		t.Fatal(err)
	}
	s, err := e.Rollback("maintainer")
	if err != nil {
		t.Fatal(err)
	}
	if s.Digest != rel.Digest {
		t.Fatalf("rollback serves %s, want %s", s.Digest, rel.Digest)
	}
	d, gen := e.StagingDir()
	page, _ := os.ReadFile(filepath.Join(d, "index.html"))
	if gen != 3 || !strings.Contains(string(page), "1.0.0") {
		t.Fatalf("staging gen %d page %q", gen, page)
	}
	if _, err := os.Stat(filepath.Join(d, "handoff.json")); err != nil {
		t.Fatal("handoff.json missing")
	}
}

func TestApprovalExpires(t *testing.T) {
	e, _ := setup(t)
	run1 := succeededRun(t, e)
	rel, _ := e.ProposeRelease(run1, "site", "maintainer")
	e.ApproveRelease(rel.ID, "reviewer", rel.CandidateHash)
	e.Store.Advance(e.Cfg.ApprovalTTL + time.Minute)
	if _, err := e.DeployRelease(rel.ID, "maintainer"); KindOf(err) != Denied {
		t.Fatalf("expired approval: %v", err)
	}
}
