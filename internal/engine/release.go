package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"pipelineforge/internal/compiler"
	"pipelineforge/internal/evidence"
	"pipelineforge/internal/sbom"
	"pipelineforge/internal/store"
)

// RunnerProfile is recorded in evidence so nobody mistakes the local
// runner for the plan's VM isolation.
const RunnerProfile = "local-process (fresh workspace per attempt, not a VM boundary)"

// BuildEvidence assembles the evidence manifest for a finished run and
// re-verifies every output's bytes.
func (e *Engine) BuildEvidence(runID string) (*evidence.Manifest, error) {
	var m *evidence.Manifest
	var sin sbom.Input
	err := e.Store.View(func(st *store.State, _ time.Time) error {
		run, err := FindRun(st, runID)
		if err != nil {
			return err
		}
		if !terminalRun(run.State) {
			return errf(Conflict, "run %s is still %s", run.ID, run.State)
		}
		g, err := GraphOf(run)
		if err != nil {
			return err
		}
		snap := st.Snapshots[run.SnapshotID]
		repo := st.Repos[run.RepoID]
		m = &evidence.Manifest{Schema: evidence.Schema, RepoID: repo.ID, RepoName: repo.Name, Commit: snap.Commit, Tree: snap.Tree,
			SnapshotID: snap.ID, SourceDigest: snap.SourceDigest, PipelineDigest: snap.PipelineDigest, Compiler: compiler.Version,
			GraphHash: run.GraphHash, RunID: run.ID, RunState: run.State, Toolchain: map[string]string{}, Runner: RunnerProfile}
		sin = sbom.Input{Name: repo.Name, Commit: snap.Commit, CommitTime: snap.CommitTime, SnapshotDir: filepath.Join(e.Data, snap.Dir),
			Toolchain: map[string]string{}, SourceDigest: snap.SourceDigest}
		if run.FinishedAt != nil {
			m.FinishedAt = run.FinishedAt.UTC().Format(time.RFC3339Nano)
		}
		for _, j := range g.Jobs {
			m.Toolchain[j.ID] = j.Image
			sin.Toolchain[j.ID] = j.Image
		}
		var atts []*store.Attempt
		for _, a := range st.Attempts {
			if a.RunID == run.ID {
				atts = append(atts, a)
			}
		}
		sort.Slice(atts, func(a, b int) bool { return atts[a].ID < atts[b].ID })
		for _, a := range atts {
			ea := evidence.Attempt{Job: a.Node, ID: a.ID, Epoch: a.Epoch, Runner: a.RunnerID, Outcome: a.Outcome, ExitCode: a.ExitCode}
			if a.LogFile != "" {
				if b, err := os.ReadFile(filepath.Join(e.Data, a.LogFile)); err == nil {
					h := sha256.Sum256(b)
					ea.LogHash = "sha256:" + hex.EncodeToString(h[:])
				}
			}
			m.Attempts = append(m.Attempts, ea)
		}
		for _, t := range RunTasks(st, run.ID) {
			var names []string
			for n := range t.Outputs {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				d := t.Outputs[n]
				a := st.Artifacts[d]
				m.Outputs = append(m.Outputs, evidence.Output{Job: t.Node, Name: n, Digest: d, Size: a.Size, MediaType: a.MediaType})
				if n == "junit" {
					m.TestReport = d
				}
			}
			if t.Tests != nil {
				if m.Tests == nil {
					m.Tests = &evidence.Tests{}
				}
				m.Tests.Tests += t.Tests.Tests
				m.Tests.Failures += t.Tests.Failures
				m.Tests.Errors += t.Tests.Errors
				m.Tests.Skipped += t.Tests.Skipped
			}
			if t.Cached {
				m.CachedJobs = append(m.CachedJobs, t.Node)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if m.RunState == store.RunSucceeded {
		d, err := e.ensureSBOM(runID, sin)
		if err != nil {
			return nil, &Error{Kind: Unavailable, Msg: "SBOM generation failed: " + err.Error(), Err: err}
		}
		m.SBOM = d
	}
	for _, o := range m.Outputs {
		if err := e.CAS.Verify(o.Digest); err != nil {
			return nil, &Error{Kind: Verify, Msg: fmt.Sprintf("output %s/%s: %v", o.Job, o.Name, err), Err: err}
		}
	}
	return m, nil
}

// ExportEvidence returns a signed evidence envelope for a run.
func (e *Engine) ExportEvidence(runID string) ([]byte, error) {
	m, err := e.BuildEvidence(runID)
	if err != nil {
		return nil, err
	}
	return e.Signer.Sign(m, e.Store.Now())
}

// VerifyEvidence checks a signed envelope with this control plane's key
// and re-hashes every listed artifact that is present locally.
func (e *Engine) VerifyEvidence(b []byte) (*evidence.Manifest, error) {
	m, err := evidence.Verify(b, e.Signer.Pub)
	if err != nil {
		return nil, &Error{Kind: Verify, Msg: err.Error()}
	}
	for _, o := range m.Outputs {
		if err := e.CAS.Verify(o.Digest); err != nil {
			return nil, &Error{Kind: Verify, Msg: fmt.Sprintf("output %s/%s: %v", o.Job, o.Name, err)}
		}
	}
	return m, nil
}

func (e *Engine) outputDigest(runID, name string) (string, string, error) {
	var digest, repo string
	err := e.Store.View(func(st *store.State, _ time.Time) error {
		run, err := FindRun(st, runID)
		if err != nil {
			return err
		}
		if run.State != store.RunSucceeded {
			return errf(Denied, "run %s is %s; only succeeded runs can be previewed or released", run.ID, run.State)
		}
		repo = run.RepoID
		for _, t := range RunTasks(st, run.ID) {
			if d, ok := t.Outputs[name]; ok {
				digest = d
			}
		}
		if digest == "" {
			return errf(Invalid, "run %s has no output named %q", run.ID, name)
		}
		return nil
	})
	return digest, repo, err
}

// ---- staging releases ----

// ProposeRelease creates a release candidate bound to a run's evidence.
func (e *Engine) ProposeRelease(runID, artifact, actor string) (*store.Release, error) {
	digest, repo, err := e.outputDigest(runID, artifact)
	if err != nil {
		return nil, err
	}
	m, err := e.BuildEvidence(runID)
	if err != nil {
		return nil, err
	}
	passed, failed := e.ReleaseGate(m)
	if len(failed) > 0 {
		e.audit(actor, "release.gate_denied", runID, strings.Join(failed, "; "))
		return nil, errf(Denied, "release policy blocks run %s: %s", runID, strings.Join(failed, "; "))
	}
	var out *store.Release
	err = e.Store.Update(func(st *store.State, now time.Time) error {
		r := &store.Release{ID: st.NextID("rel"), RunID: runID, RepoID: repo, Artifact: artifact, Digest: digest,
			CandidateHash: m.Digest(), ProposedBy: actor, State: "PROPOSED", Gate: passed, CreatedAt: now}
		st.Releases[r.ID] = r
		st.Emit(now, actor, "release.proposed", r.ID, "candidate "+ShortDigest(r.CandidateHash))
		out = r
		return nil
	})
	return out, err
}

// ApproveRelease records a second person's approval of an exact candidate.
func (e *Engine) ApproveRelease(relID, reviewer, candidate string) (*store.Release, error) {
	var rel store.Release
	if err := e.Store.View(func(st *store.State, _ time.Time) error {
		r, ok := st.Releases[relID]
		if !ok {
			return errf(NotFound, "no release %q", relID)
		}
		rel = *r
		return nil
	}); err != nil {
		return nil, err
	}
	if reviewer == rel.ProposedBy {
		e.audit(reviewer, "release.approval_denied", relID, "proposer cannot approve")
		return nil, errf(Denied, "%s proposed this release, so a different reviewer must approve it", reviewer)
	}
	m, err := e.BuildEvidence(rel.RunID)
	if err != nil {
		return nil, err
	}
	if candidate != rel.CandidateHash || m.Digest() != rel.CandidateHash {
		e.audit(reviewer, "release.approval_denied", relID, "candidate changed")
		return nil, errf(Conflict, "the evidence for %s no longer matches the candidate being approved", relID)
	}
	var out *store.Release
	err = e.Store.Update(func(st *store.State, now time.Time) error {
		r := st.Releases[relID]
		if r.State != "PROPOSED" && r.State != "APPROVED" {
			return errf(Conflict, "release %s is %s", r.ID, r.State)
		}
		r.State = "APPROVED"
		r.Approval = &store.Approval{Reviewer: reviewer, CandidateHash: candidate, At: now, ExpiresAt: now.Add(e.Cfg.ApprovalTTL)}
		st.Emit(now, reviewer, "release.approved", r.ID, "candidate "+ShortDigest(candidate))
		out = r
		return nil
	})
	return out, err
}

// DeployRelease promotes an approved release to staging.
func (e *Engine) DeployRelease(relID, actor string) (*store.Release, error) {
	var rel store.Release
	err := e.Store.View(func(st *store.State, now time.Time) error {
		r, ok := st.Releases[relID]
		if !ok {
			return errf(NotFound, "no release %q", relID)
		}
		if r.State != "APPROVED" || r.Approval == nil {
			return errf(Denied, "release %s is %s; it needs an approval first", r.ID, r.State)
		}
		if now.After(r.Approval.ExpiresAt) {
			return errf(Denied, "the approval for %s expired at %s", r.ID, r.Approval.ExpiresAt.Format(time.RFC3339))
		}
		rel = *r
		return nil
	})
	if err != nil {
		return nil, err
	}
	m, err := e.BuildEvidence(rel.RunID)
	if err != nil {
		return nil, err
	}
	if m.Digest() != rel.Approval.CandidateHash {
		return nil, errf(Conflict, "evidence changed after approval; approve the new candidate")
	}
	if err := e.deployStaging(rel.Digest, rel.ID, rel.CandidateHash, actor, "release.deployed"); err != nil {
		if KindOf(err) == Verify {
			e.Store.Update(func(st *store.State, now time.Time) error {
				r := st.Releases[rel.ID]
				r.State, r.FailReason = "FAILED", err.Error()
				st.Staging.History = append(st.Staging.History, store.StagingChange{Generation: st.Staging.Generation, Digest: rel.Digest,
					ReleaseID: rel.ID, Kind: "failed", Actor: actor, Detail: err.Error(), At: now})
				st.Emit(now, actor, "release.failed", rel.ID, err.Error()+"; staging stays on generation "+fmt.Sprint(st.Staging.Generation))
				return nil
			})
		}
		return nil, err
	}
	var out *store.Release
	e.Store.View(func(st *store.State, _ time.Time) error { r := *st.Releases[relID]; out = &r; return nil })
	return out, nil
}

// Rollback redeploys the previous staging artifact after verifying it.
func (e *Engine) Rollback(actor string) (*store.Staging, error) {
	var stg store.Staging
	e.Store.View(func(st *store.State, _ time.Time) error { stg = *st.Staging; return nil })
	if stg.Previous == "" {
		return nil, errf(Conflict, "staging has no previous release to roll back to")
	}
	if err := e.deployStaging(stg.Previous, stg.PrevRel, "", actor, "release.rolled_back"); err != nil {
		return nil, err
	}
	var out store.Staging
	e.Store.View(func(st *store.State, _ time.Time) error { out = *st.Staging; return nil })
	return &out, nil
}

// Handoff is the optional adapter file LaunchPad can consume.
type Handoff struct {
	Schema        string `json:"schema"`
	Environment   string `json:"environment"`
	Generation    int    `json:"generation"`
	ReleaseID     string `json:"release_id"`
	Digest        string `json:"artifact_digest"`
	CandidateHash string `json:"candidate_hash,omitempty"`
	Note          string `json:"note"`
}

func (e *Engine) deployStaging(digest, relID, candidate, actor, event string) error {
	var gen int
	e.Store.View(func(st *store.State, _ time.Time) error { gen = st.Staging.Generation + 1; return nil })
	dir := filepath.Join(e.Data, "staging", fmt.Sprintf("gen-%04d", gen))
	os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := e.CAS.CopyVerified(digest, filepath.Join(dir, "index.html")); err != nil {
		os.RemoveAll(dir)
		return &Error{Kind: Verify, Msg: "artifact failed verification: " + err.Error(), Err: err}
	}
	h := Handoff{Schema: "pipelineforge.handoff/v1", Environment: "staging", Generation: gen, ReleaseID: relID, Digest: digest,
		CandidateHash: candidate, Note: "Optional LaunchPad adapter input (stand-in): a verified artifact digest for GitOps delivery."}
	hb, _ := json.MarshalIndent(h, "", "  ")
	os.WriteFile(filepath.Join(dir, "handoff.json"), hb, 0o644)
	if err := probe(dir, digest); err != nil {
		os.RemoveAll(dir)
		return &Error{Kind: Verify, Msg: "staging health check failed: " + err.Error()}
	}
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		s := st.Staging
		if s.Generation+1 != gen {
			return errf(Conflict, "staging changed while deploying; try again")
		}
		if s.Digest != "" {
			s.Previous, s.PrevRel = s.Digest, s.ReleaseID
		}
		s.Generation, s.Digest, s.ReleaseID, s.UpdatedAt, s.Health = gen, digest, relID, now, "HEALTHY"
		kind := "deploy"
		if event == "release.rolled_back" {
			kind = "rollback"
		}
		s.History = append(s.History, store.StagingChange{Generation: gen, Digest: digest, ReleaseID: relID, Kind: kind, Actor: actor, At: now})
		for _, r := range st.Releases {
			if r.State == "DEPLOYED" {
				r.State = "SUPERSEDED"
			}
		}
		if r, ok := st.Releases[relID]; ok {
			r.State, r.Generation = "DEPLOYED", gen
		}
		st.Emit(now, actor, event, relID, fmt.Sprintf("staging generation %d -> %s", gen, ShortDigest(digest)))
		return nil
	})
	if err != nil {
		os.RemoveAll(dir)
		return err
	}
	// Keep only the current and previous generations on disk.
	entries, _ := os.ReadDir(filepath.Join(e.Data, "staging"))
	for _, en := range entries {
		var n int
		if _, err := fmt.Sscanf(en.Name(), "gen-%d", &n); err == nil && n < gen-1 {
			os.RemoveAll(filepath.Join(e.Data, "staging", en.Name()))
		}
	}
	return nil
}

// StagingDir returns the directory serving the current staging generation.
func (e *Engine) StagingDir() (string, int) {
	var g int
	e.Store.View(func(st *store.State, _ time.Time) error { g = st.Staging.Generation; return nil })
	if g == 0 {
		return "", 0
	}
	return filepath.Join(e.Data, "staging", fmt.Sprintf("gen-%04d", g)), g
}

// probe serves dir in-process and checks that / returns the expected bytes.
func probe(dir, digest string) error {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	http.FileServer(http.Dir(dir)).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return fmt.Errorf("GET / returned %d", rec.Code)
	}
	body, _ := io.ReadAll(rec.Body)
	h := sha256.Sum256(body)
	if "sha256:"+hex.EncodeToString(h[:]) != digest {
		return fmt.Errorf("served bytes do not match %s", ShortDigest(digest))
	}
	if !strings.Contains(strings.ToLower(rec.Header().Get("Content-Type")), "text/html") {
		return fmt.Errorf("unexpected content type %q", rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(string(body), HealthMarker) {
		return fmt.Errorf("smoke check failed: the page does not report %s", HealthMarker)
	}
	return nil
}

// HealthMarker is what the staging smoke check looks for in the served page.
const HealthMarker = `<meta name="pf-health" content="ok">`

// ensureSBOM generates (deterministically) and stores the SPDX document.
func (e *Engine) ensureSBOM(runID string, in sbom.Input) (string, error) {
	var have string
	e.Store.View(func(st *store.State, _ time.Time) error {
		if r := st.Runs[runID]; r != nil {
			have = r.SBOM
		}
		return nil
	})
	if have != "" && e.CAS.Verify(have) == nil {
		return have, nil
	}
	b, err := sbom.Generate(in)
	if err != nil {
		return "", err
	}
	tmp := filepath.Join(e.Data, "sbom", runID+".spdx.json")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	d, n, err := e.CAS.Publish(tmp, 64<<20)
	if err != nil {
		return "", err
	}
	err = e.Store.Update(func(st *store.State, now time.Time) error {
		if _, ok := st.Artifacts[d]; !ok {
			st.Artifacts[d] = &store.Artifact{Digest: d, Size: n, MediaType: "application/spdx+json", VerifiedAt: now}
		}
		if r := st.Runs[runID]; r != nil && r.SBOM == "" {
			r.SBOM = d
		}
		return nil
	})
	return d, err
}

// ReleaseGate applies the release policy to a run's evidence. It returns
// the checks that passed and the reasons it fails, if any.
func (e *Engine) ReleaseGate(m *evidence.Manifest) (passed, failed []string) {
	check := func(ok bool, pass, fail string) {
		if ok {
			passed = append(passed, pass)
		} else {
			failed = append(failed, fail)
		}
	}
	check(m.RunState == store.RunSucceeded, "run succeeded", "run is "+m.RunState)
	check(m.TestReport != "", "JUnit report present", "no JUnit report (an output named junit)")
	if m.Tests != nil {
		check(m.Tests.Tests > 0, fmt.Sprintf("%d tests ran", m.Tests.Tests), "the report lists no tests")
		check(m.Tests.Failures == 0 && m.Tests.Errors == 0, "no test failures or errors",
			fmt.Sprintf("%d failures and %d errors", m.Tests.Failures, m.Tests.Errors))
	} else {
		failed = append(failed, "test totals missing")
	}
	testFromCache := false
	for _, o := range m.Outputs {
		for _, c := range m.CachedJobs {
			if o.Name == "junit" && o.Job == c {
				testFromCache = true
			}
		}
	}
	check(!testFromCache, "tests ran fresh (not from cache)", "the test report came from the build cache")
	sb := false
	if m.SBOM != "" {
		if p, err := e.CAS.Path(m.SBOM); err == nil {
			if b, err := os.ReadFile(p); err == nil {
				_, serr := sbom.Summarize(b)
				sb = serr == nil
			}
		}
	}
	check(sb, "SPDX 2.3 SBOM present", "no valid SBOM")
	check(len(m.Outputs) > 0, "all outputs re-verified", "no outputs")
	return
}
