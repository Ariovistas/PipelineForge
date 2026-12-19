// Package engine is PipelineForge's control plane: repository trust,
// snapshots, run admission, the durable scheduler with fenced leases,
// the runner supervisor, previews, evidence and staging releases.
package engine

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"pipelineforge/internal/artifacts"
	"pipelineforge/internal/cache"
	"pipelineforge/internal/compiler"
	"pipelineforge/internal/evidence"
	"pipelineforge/internal/source"
	"pipelineforge/internal/store"
)

// Kind classifies errors so the CLI and API can map them to exit codes
// and HTTP statuses.
type Kind string

// Error kinds.
const (
	Invalid     Kind = "invalid"     // exit 2, HTTP 400
	NotFound    Kind = "not_found"   // exit 2, HTTP 404
	Denied      Kind = "denied"      // exit 3, HTTP 403
	Conflict    Kind = "conflict"    // exit 3, HTTP 409
	Quota       Kind = "quota"       // exit 3, HTTP 429
	Unavailable Kind = "unavailable" // exit 4, HTTP 503
	Verify      Kind = "verify"      // exit 5, HTTP 422
)

// Error is a classified engine error.
type Error struct {
	Kind Kind
	Msg  string
	Err  error
}

func (e *Error) Error() string { return e.Msg }
func (e *Error) Unwrap() error { return e.Err }

func errf(k Kind, format string, a ...any) error {
	return &Error{Kind: k, Msg: fmt.Sprintf(format, a...)}
}

// KindOf returns the kind of err, or "" for unclassified errors.
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	var ce *compiler.Error
	if errors.As(err, &ce) {
		return Invalid
	}
	return ""
}

// Config holds limits. Zero values take the plan's local-profile defaults.
type Config struct {
	LeaseDuration time.Duration
	MaxSlots      int
	MaxPerRepo    int
	MaxRetries    int
	MaxPreviews   int
	PreviewTTL    time.Duration
	ApprovalTTL   time.Duration
	// Admission: the local worker pool's capacity and per-repo backlog.
	CPUBudget     int // whole CPUs; default 8
	MemBudgetMiB  int // default 24 GiB
	MaxQueuedRuns int // queued or running runs per repository; default 20
	WebhookSecret string
}

// Engine ties the pieces together around one data directory.
type Engine struct {
	Data         string
	ApprovedRoot string
	Store        *store.Store
	CAS          *artifacts.Store
	Signer       *evidence.Signer
	Cache        *cache.Cache
	Cfg          Config
}

// Open opens or initializes a data directory.
func Open(data string, cfg Config) (*Engine, error) {
	data, err := filepath.Abs(data)
	if err != nil {
		return nil, err
	}
	for _, d := range []string{"repos", "snapshots", "logs", "work", "previews", "staging", "keys", "cache", "sbom"} {
		if err := os.MkdirAll(filepath.Join(data, d), 0o700); err != nil {
			return nil, err
		}
	}
	st, err := store.Open(filepath.Join(data, "db"))
	if err != nil {
		return nil, err
	}
	cas, err := artifacts.New(filepath.Join(data, "artifacts"))
	if err != nil {
		return nil, err
	}
	signer, err := evidence.LoadOrCreate(filepath.Join(data, "keys"))
	if err != nil {
		return nil, err
	}
	if cfg.LeaseDuration == 0 {
		cfg.LeaseDuration = 30 * time.Second
	}
	if cfg.MaxSlots == 0 {
		cfg.MaxSlots = 4
	}
	if cfg.MaxPerRepo == 0 {
		cfg.MaxPerRepo = 2
	}
	if cfg.MaxRetries == 0 {
		cfg.MaxRetries = 2
	}
	if cfg.MaxPreviews == 0 {
		cfg.MaxPreviews = 4
	}
	if cfg.PreviewTTL == 0 {
		cfg.PreviewTTL = 24 * time.Hour
	}
	if cfg.ApprovalTTL == 0 {
		cfg.ApprovalTTL = 24 * time.Hour
	}
	if cfg.CPUBudget == 0 {
		cfg.CPUBudget = 8
	}
	if cfg.MemBudgetMiB == 0 {
		cfg.MemBudgetMiB = 24 * 1024
	}
	if cfg.MaxQueuedRuns == 0 {
		cfg.MaxQueuedRuns = 20
	}
	if cfg.WebhookSecret == "" {
		sec, err := loadOrCreateSecret(filepath.Join(data, "keys", "webhook.secret"))
		if err != nil {
			return nil, err
		}
		cfg.WebhookSecret = sec
	}
	c := &cache.Cache{Dir: filepath.Join(data, "cache"), Signer: signer, Pub: signer.Pub, Verify: cas.Verify, VerifySig: evidence.VerifyBytes}
	return &Engine{Data: data, ApprovedRoot: filepath.Join(data, "repos"), Store: st, CAS: cas, Signer: signer, Cache: c, Cfg: cfg}, nil
}

func nonce() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- repositories ----

// RegisterRepo registers a local repository inside the approved root.
// New repositories are disabled until a maintainer trusts them.
func (e *Engine) RegisterRepo(path, name, actor string) (*store.Repo, error) {
	abs, err := source.CheckInside(e.ApprovedRoot, path)
	if err != nil {
		e.audit(actor, "repo.denied", path, "outside the approved root")
		if errors.Is(err, source.ErrOutsideRoot) {
			return nil, errf(Denied, "%s is outside the approved repository root %s", path, e.ApprovedRoot)
		}
		return nil, errf(Invalid, "%v", err)
	}
	if err := source.IsRepo(abs); err != nil {
		return nil, errf(Invalid, "%v", err)
	}
	if name == "" {
		name = filepath.Base(abs)
	}
	if !slug(name) {
		return nil, errf(Invalid, "repository name %q must be a lowercase slug", name)
	}
	var out *store.Repo
	err = e.Store.Update(func(st *store.State, now time.Time) error {
		for _, r := range st.Repos {
			if r.Path == abs {
				out = r
				return nil // idempotent
			}
			if r.Name == name {
				return errf(Conflict, "a repository named %q is already registered", name)
			}
		}
		r := &store.Repo{ID: st.NextID("repo"), Name: name, Path: abs, Status: "disabled", CreatedAt: now}
		st.Repos[r.ID] = r
		st.Emit(now, actor, "repo.registered", r.ID, abs)
		out = r
		return nil
	})
	return out, err
}

// TrustRepo approves a repository's trust policy and enables it.
func (e *Engine) TrustRepo(ref, actor string) (*store.Repo, error) {
	var out *store.Repo
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		r := findRepo(st, ref)
		if r == nil {
			return errf(NotFound, "no repository %q", ref)
		}
		r.Status, r.TrustedBy = "enabled", actor
		st.Emit(now, actor, "repo.trusted", r.ID, "")
		out = r
		return nil
	})
	return out, err
}

func findRepo(st *store.State, ref string) *store.Repo {
	if r, ok := st.Repos[ref]; ok {
		return r
	}
	for _, r := range st.Repos {
		if r.Name == ref {
			return r
		}
	}
	return nil
}

func slug(s string) bool {
	if s == "" || len(s) > 40 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func (e *Engine) audit(actor, typ, entity, detail string) {
	e.Store.Update(func(st *store.State, now time.Time) error {
		st.Emit(now, actor, typ, entity, detail)
		return nil
	})
}

// ---- snapshots and admission ----

// Snapshot takes (or reuses) the immutable snapshot of rev.
func (e *Engine) Snapshot(repoRef, rev string) (*store.Snapshot, *store.Repo, error) {
	var repo store.Repo
	if err := e.Store.View(func(st *store.State, _ time.Time) error {
		r := findRepo(st, repoRef)
		if r == nil {
			return errf(NotFound, "no repository %q", repoRef)
		}
		repo = *r
		return nil
	}); err != nil {
		return nil, nil, err
	}
	if repo.Status != "enabled" {
		e.audit("system", "run.denied", repo.ID, "repository is not trusted")
		return nil, nil, errf(Denied, "repository %s is registered but not trusted yet (run: pfctl repo trust %s)", repo.Name, repo.Name)
	}
	if rev == "" {
		rev = "HEAD"
	}
	commit, err := source.ResolveCommit(repo.Path, rev)
	if err != nil {
		return nil, nil, errf(Invalid, "%v", err)
	}
	var existing *store.Snapshot
	e.Store.View(func(st *store.State, _ time.Time) error {
		for _, s := range st.Snapshots {
			if s.RepoID == repo.ID && s.Commit == commit {
				cp := *s
				existing = &cp
			}
		}
		return nil
	})
	if existing != nil {
		return existing, &repo, nil
	}
	rel := filepath.Join("snapshots", repo.ID, commit)
	dst := filepath.Join(e.Data, rel)
	os.RemoveAll(dst) // a directory without a state record is a crash leftover
	res, err := source.Snapshot(repo.Path, commit, dst)
	if err != nil {
		e.audit("system", "snapshot.rejected", repo.ID, err.Error())
		return nil, nil, errf(Invalid, "%v", err)
	}
	snap := &store.Snapshot{ID: "snp_" + commit[:12], RepoID: repo.ID, Commit: commit, Tree: res.Tree, CommitTime: res.CommitTime,
		SourceDigest: res.SourceDigest, PipelineDigest: res.PipelineDigest, Files: res.Files, Bytes: res.Bytes, Dir: rel}
	err = e.Store.Update(func(st *store.State, now time.Time) error {
		if s, ok := st.Snapshots[snap.ID]; ok {
			snap = s
			return nil
		}
		snap.CreatedAt = now
		st.Snapshots[snap.ID] = snap
		st.Emit(now, "system", "snapshot.created", snap.ID, commit)
		return nil
	})
	return snap, &repo, err
}

// PipelineOf returns the pipeline bytes stored in a snapshot.
func (e *Engine) PipelineOf(s *store.Snapshot) ([]byte, error) {
	return os.ReadFile(filepath.Join(e.Data, s.Dir, filepath.FromSlash(source.PipelinePath)))
}

// Submit snapshots rev, compiles its pipeline and admits a run.
// The same trigger key with the same inputs returns the existing run;
// with different inputs it is a conflict.
func (e *Engine) Submit(repoRef, rev, trigger, actor string) (*store.Run, error) {
	snap, repo, err := e.Snapshot(repoRef, rev)
	if err != nil {
		return nil, err
	}
	src, err := e.PipelineOf(snap)
	if err != nil {
		return nil, err
	}
	g, err := compiler.Compile(src)
	if err != nil {
		e.audit(actor, "run.denied", repo.ID, "pipeline rejected at "+snap.Commit[:12])
		return nil, err
	}
	return e.admit(repo.ID, snap.ID, g, trigger, "", actor)
}

// Rerun admits a new run of the same immutable snapshot and graph.
func (e *Engine) Rerun(runID, actor string) (*store.Run, error) {
	var old store.Run
	if err := e.Store.View(func(st *store.State, _ time.Time) error {
		r, ok := st.Runs[runID]
		if !ok {
			return errf(NotFound, "no run %q", runID)
		}
		old = *r
		return nil
	}); err != nil {
		return nil, err
	}
	var g compiler.Graph
	if err := json.Unmarshal(old.Graph, &g); err != nil || !compiler.Verify(&g) {
		return nil, errf(Verify, "stored graph for %s does not verify", runID)
	}
	return e.admit(old.RepoID, old.SnapshotID, &g, "", runID, actor)
}

func (e *Engine) admit(repoID, snapID string, g *compiler.Graph, trigger, rerunOf, actor string) (*store.Run, error) {
	raw := compiler.Canonical(g)
	var out *store.Run
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		if repo := st.Repos[repoID]; repo == nil || repo.Status != "enabled" {
			return errf(Denied, "repository %s is not trusted yet", repoID)
		}
		for _, j := range g.Jobs {
			if c := Classes[j.Resources]; c.CPU > e.Cfg.CPUBudget || c.MemMiB > e.Cfg.MemBudgetMiB {
				return errf(Quota, "job %s asks for %s resources, more than the worker pool has", j.ID, j.Resources)
			}
		}
		if trigger != "" {
			for _, r := range st.Runs {
				if r.RepoID == repoID && r.TriggerKey == trigger {
					if r.SnapshotID == snapID && r.GraphHash == g.Hash {
						out = r
						return nil
					}
					return errf(Conflict, "trigger %q was already used for different inputs (run %s)", trigger, r.ID)
				}
			}
		}
		backlog := 0
		for _, r := range st.Runs {
			if r.RepoID == repoID && !terminalRun(r.State) {
				backlog++
			}
		}
		if backlog >= e.Cfg.MaxQueuedRuns {
			st.Count("admission_rejections_total", 1)
			return errf(Quota, "repository already has %d queued or running runs (limit %d); try again later", backlog, e.Cfg.MaxQueuedRuns)
		}
		id := st.NextID("run")
		if trigger == "" {
			trigger = "manual:" + id
		}
		run := &store.Run{ID: id, RepoID: repoID, SnapshotID: snapID, GraphHash: g.Hash, Graph: raw, TriggerKey: trigger,
			State: store.RunQueued, Version: 1, RerunOf: rerunOf, CreatedAt: now}
		st.Runs[id] = run
		for i, j := range g.Jobs {
			t := &store.Task{Key: id + "/" + j.ID, RunID: id, Node: j.ID, Index: i, SpecHash: j.SpecHash, Needs: j.Needs,
				State: store.TaskBlocked, ReadyAt: now, UpdatedAt: now, Resources: j.Resources}
			if len(j.Needs) == 0 {
				t.State = store.TaskReady
			}
			st.Tasks[t.Key] = t
		}
		detail := fmt.Sprintf("%d jobs, graph %s", len(g.Jobs), g.Hash[:19])
		if rerunOf != "" {
			detail += ", rerun of " + rerunOf
		}
		st.Emit(now, actor, "run.admitted", id, detail)
		out = run
		return nil
	})
	return out, err
}

// GraphOf decodes a run's stored graph.
func GraphOf(r *store.Run) (*compiler.Graph, error) {
	var g compiler.Graph
	if err := json.Unmarshal(r.Graph, &g); err != nil {
		return nil, err
	}
	return &g, nil
}

// RunTasks returns a run's tasks in execution order.
func RunTasks(st *store.State, runID string) []*store.Task {
	var out []*store.Task
	for _, t := range st.Tasks {
		if t.RunID == runID {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Index < out[b].Index })
	return out
}

// FindRun accepts a full run ID.
func FindRun(st *store.State, id string) (*store.Run, error) {
	r, ok := st.Runs[id]
	if !ok {
		return nil, errf(NotFound, "no run %q", id)
	}
	return r, nil
}

// ShortDigest shortens a digest for display.
func ShortDigest(d string) string {
	if strings.HasPrefix(d, "sha256:") && len(d) > 19 {
		return d[:19]
	}
	return d
}
