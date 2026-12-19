package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"pipelineforge/internal/compiler"
	"pipelineforge/internal/engine"
	"pipelineforge/internal/logs"
	"pipelineforge/internal/sbom"
	"pipelineforge/internal/store"
)

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	if s.E == nil {
		problem(w, r, http.StatusServiceUnavailable, "dependency_unavailable", "no engine")
		return
	}
	if err := s.E.Ready(); err != nil {
		problem(w, r, http.StatusServiceUnavailable, "dependency_unavailable", err.Error())
		return
	}
	writeJSON(w, map[string]string{"status": "ready"})
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	m, err := s.E.Metrics()
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	_, err = io.WriteString(w, m)
	return err
}

func (s *Server) me(w http.ResponseWriter, r *http.Request, p *engine.Principal) error {
	allowed := []string{}
	for a := range engine.Permissions() {
		if p.Can(engine.Action(a), "") {
			allowed = append(allowed, a)
		}
	}
	sort.Strings(allowed)
	return writeJSON(w, map[string]any{"principal": p, "allowed": allowed})
}

// repoScope checks p's repository grant for repoID.
func (s *Server) repoScope(p *engine.Principal, a engine.Action, repoID string) error {
	return s.E.Authorize(p, a, repoID)
}

func (s *Server) runRepo(runID string) (string, error) {
	var repo string
	err := s.E.Store.View(func(st *store.State, _ time.Time) error {
		r, err := engine.FindRun(st, runID)
		if err != nil {
			return err
		}
		repo = r.RepoID
		return nil
	})
	return repo, err
}

type runRow struct {
	ID        string    `json:"ID"`
	Repo      string    `json:"Repo"`
	State     string    `json:"State"`
	GraphHash string    `json:"GraphHash"`
	Trigger   string    `json:"Trigger"`
	RerunOf   string    `json:"RerunOf"`
	Commit    string    `json:"Commit"`
	CreatedAt time.Time `json:"CreatedAt"`
	Jobs      int       `json:"Jobs"`
	Done      int       `json:"Done"`
	Cached    int       `json:"Cached"`
	Tests     int       `json:"Tests"`
	Failures  int       `json:"Failures"`
	Seconds   float64   `json:"Seconds"`
}

func row(st *store.State, rn *store.Run) runRow {
	rw := runRow{ID: rn.ID, Repo: st.Repos[rn.RepoID].Name, State: rn.State, GraphHash: rn.GraphHash, Trigger: rn.TriggerKey,
		RerunOf: rn.RerunOf, CreatedAt: rn.CreatedAt}
	if sn := st.Snapshots[rn.SnapshotID]; sn != nil {
		rw.Commit = sn.Commit
	}
	if rn.StartedAt != nil && rn.FinishedAt != nil {
		rw.Seconds = rn.FinishedAt.Sub(*rn.StartedAt).Seconds()
	}
	for _, t := range engine.RunTasks(st, rn.ID) {
		rw.Jobs++
		switch t.State {
		case store.TaskSucceeded, store.TaskFailed, store.TaskCanceled, store.TaskSkipped:
			rw.Done++
		}
		if t.Cached {
			rw.Cached++
		}
		if t.Tests != nil {
			rw.Tests += t.Tests.Tests
			rw.Failures += t.Tests.Failures + t.Tests.Errors
		}
	}
	return rw
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	out := map[string]any{}
	err := s.E.Store.View(func(st *store.State, now time.Time) error {
		names := map[string]string{}
		var repos []*store.Repo
		for id, rp := range st.Repos {
			names[id] = rp.Name
			repos = append(repos, rp)
		}
		sort.Slice(repos, func(i, j int) bool { return repos[i].ID < repos[j].ID })
		var rows []runRow
		for _, rn := range st.Runs {
			rows = append(rows, row(st, rn))
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].ID > rows[j].ID })
		if len(rows) > 50 {
			rows = rows[:50]
		}
		ready, active := 0, 0
		var cpu, mem int
		var oldest time.Duration
		for _, t := range st.Tasks {
			switch t.State {
			case store.TaskReady:
				ready++
				if age := now.Sub(t.ReadyAt); age > oldest {
					oldest = age
				}
			case store.TaskLeased, store.TaskRunning:
				active++
				c := engine.ClassOf(t.Resources)
				cpu += c.CPU
				mem += c.MemMiB
			}
		}
		var previews []*store.Preview
		for _, p := range st.Previews {
			previews = append(previews, p)
		}
		sort.Slice(previews, func(i, j int) bool { return previews[i].Key < previews[j].Key })
		var rels []*store.Release
		for _, rl := range st.Releases {
			rels = append(rels, rl)
		}
		sort.Slice(rels, func(i, j int) bool { return rels[i].ID > rels[j].ID })
		var prs []*store.PullRequest
		for _, p := range st.PRs {
			prs = append(prs, p)
		}
		sort.Slice(prs, func(i, j int) bool { return prs[i].Key < prs[j].Key })
		out["repos"] = repos
		out["repo_names"] = names
		out["runs"] = rows
		out["queue"] = map[string]any{"ready": ready, "active": active, "slots": s.E.Cfg.MaxSlots, "oldest_ready_seconds": oldest.Seconds(),
			"reserved_cpu": cpu, "cpu_budget": s.E.Cfg.CPUBudget, "reserved_mem_mib": mem, "mem_budget_mib": s.E.Cfg.MemBudgetMiB}
		out["previews"] = previews
		out["releases"] = rels
		out["pull_requests"] = prs
		out["staging"] = st.Staging
		out["counters"] = st.Counters
		out["cache"] = s.E.Cache.Scan()
		out["generated_at"] = now
		return nil
	})
	if err != nil {
		return err
	}
	return writeJSON(w, out)
}

func (s *Server) repos(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	var out []*store.Repo
	err := s.E.Store.View(func(st *store.State, _ time.Time) error {
		for _, rp := range st.Repos {
			out = append(out, rp)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		return nil
	})
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"repos": out})
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var rows []runRow
	err := s.E.Store.View(func(st *store.State, _ time.Time) error {
		for _, rn := range st.Runs {
			rw := row(st, rn)
			if (q.Get("repo") != "" && rw.Repo != q.Get("repo")) || (q.Get("state") != "" && rw.State != strings.ToUpper(q.Get("state"))) {
				continue
			}
			rows = append(rows, rw)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID > rows[j].ID })
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return writeJSON(w, map[string]any{"runs": rows})
}

func (s *Server) submit(w http.ResponseWriter, r *http.Request, p *engine.Principal) error {
	var b struct {
		Repo    string `json:"repo"`
		Rev     string `json:"rev"`
		Trigger string `json:"trigger"`
	}
	if err := decode(r, &b); err != nil {
		return err
	}
	if b.Repo == "" {
		return invalid("repo is required")
	}
	var repoID string
	s.E.Store.View(func(st *store.State, _ time.Time) error {
		for _, rp := range st.Repos {
			if rp.Name == b.Repo || rp.ID == b.Repo {
				repoID = rp.ID
			}
		}
		return nil
	})
	if err := s.repoScope(p, engine.ActRunSubmit, repoID); err != nil {
		return err
	}
	run, err := s.E.Submit(b.Repo, b.Rev, b.Trigger, p.Name)
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusCreated)
	return writeJSON(w, run)
}

func (s *Server) runDetail(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	id := r.PathValue("id")
	out := map[string]any{}
	err := s.E.Store.View(func(st *store.State, _ time.Time) error {
		rn, err := engine.FindRun(st, id)
		if err != nil {
			return err
		}
		g, _ := engine.GraphOf(rn)
		var atts []*store.Attempt
		for _, a := range st.Attempts {
			if a.RunID == id {
				atts = append(atts, a)
			}
		}
		sort.Slice(atts, func(i, j int) bool { return atts[i].ID < atts[j].ID })
		var evs []*store.Event
		for _, ev := range st.Events {
			if ev.Entity == id || strings.HasPrefix(ev.Entity, id+"/") {
				evs = append(evs, ev)
			}
		}
		snap := st.Snapshots[rn.SnapshotID]
		out["run"], out["graph"], out["tasks"], out["attempts"], out["events"], out["snapshot"] = rn, g, engine.RunTasks(st, id), atts, evs, snap
		out["repo"] = st.Repos[rn.RepoID].Name
		out["summary"] = row(st, rn)
		arts := map[string]*store.Artifact{}
		for _, t := range engine.RunTasks(st, id) {
			for _, d := range t.Outputs {
				arts[d] = st.Artifacts[d]
			}
		}
		if rn.SBOM != "" {
			arts[rn.SBOM] = st.Artifacts[rn.SBOM]
		}
		out["artifacts"] = arts
		return nil
	})
	if err != nil {
		return err
	}
	return writeJSON(w, out)
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request, p *engine.Principal) error {
	var body struct {
		ExpectedVersion int    `json:"expected_version"`
		Reason          string `json:"reason"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	if body.ExpectedVersion <= 0 {
		return invalid("expected_version is required")
	}
	repo, err := s.runRepo(r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := s.repoScope(p, engine.ActRunCancel, repo); err != nil {
		return err
	}
	run, err := s.E.Cancel(r.PathValue("id"), body.ExpectedVersion, body.Reason, p.Name)
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusAccepted)
	return writeJSON(w, run)
}

func (s *Server) rerun(w http.ResponseWriter, r *http.Request, p *engine.Principal) error {
	repo, err := s.runRepo(r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := s.repoScope(p, engine.ActRunSubmit, repo); err != nil {
		return err
	}
	run, err := s.E.Rerun(r.PathValue("id"), p.Name)
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusCreated)
	return writeJSON(w, run)
}

func (s *Server) sbom(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	m, err := s.E.BuildEvidence(r.PathValue("id"))
	if err != nil {
		return err
	}
	if m.SBOM == "" {
		return &engine.Error{Kind: engine.NotFound, Msg: "this run has no SBOM (only succeeded runs get one)"}
	}
	path, err := s.E.CAS.Path(m.SBOM)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if r.URL.Query().Get("summary") != "" {
		sum, err := sbom.Summarize(b)
		if err != nil {
			return err
		}
		return writeJSON(w, map[string]any{"digest": m.SBOM, "summary": sum})
	}
	w.Header().Set("Content-Type", "application/spdx+json")
	_, err = w.Write(b)
	return err
}

func (s *Server) evidence(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	b, err := s.E.ExportEvidence(r.PathValue("id"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Query().Get("download") != "" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", r.PathValue("id")+"-evidence.json"))
	}
	_, err = w.Write(b)
	return err
}

func (s *Server) attemptLog(id string) (string, error) {
	var file string
	err := s.E.Store.View(func(st *store.State, _ time.Time) error {
		a, ok := st.Attempts[id]
		if !ok {
			return &engine.Error{Kind: engine.NotFound, Msg: "no such attempt"}
		}
		file = a.LogFile
		return nil
	})
	return file, err
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	file, err := s.attemptLog(r.PathValue("id"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if file == "" {
		_, err := io.WriteString(w, "(no log yet)\n")
		return err
	}
	b, err := os.ReadFile(filepath.Join(s.E.Data, file))
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

func jsonlPath(data, attemptID string) string {
	return filepath.Join(data, "logs", attemptID+".jsonl")
}

func (s *Server) logRecords(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	id := r.PathValue("id")
	if _, err := s.attemptLog(id); err != nil {
		return err
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	pg, err := logs.Read(jsonlPath(s.E.Data, id), after, 500)
	if os.IsNotExist(err) {
		return writeJSON(w, logs.Page{Next: after})
	}
	if err != nil {
		return err
	}
	return writeJSON(w, pg)
}

// logStream sends log records as server-sent events. A client that
// reconnects with Last-Event-ID resumes after the last record it saw, so
// nothing is duplicated; a record that is no longer retained shows as a gap.
func (s *Server) logStream(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	id := r.PathValue("id")
	if _, err := s.attemptLog(id); err != nil {
		return err
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		return &engine.Error{Kind: engine.Unavailable, Msg: "streaming is not supported here"}
	}
	after, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	if q := r.URL.Query().Get("after"); q != "" && after == 0 {
		after, _ = strconv.ParseInt(q, 10, 64)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	bw := bufio.NewWriter(w)
	deadline := time.Now().Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		pg, err := logs.Read(jsonlPath(s.E.Data, id), after, 500)
		if err == nil {
			if pg.Gap {
				fmt.Fprintf(bw, "event: gap\ndata: {\"after\":%d}\n\n", after)
			}
			for _, rec := range pg.Records {
				b, _ := json.Marshal(rec)
				fmt.Fprintf(bw, "id: %d\nevent: record\ndata: %s\n\n", rec.Seq, b)
			}
			after = pg.Next
			bw.Flush()
			fl.Flush()
			if pg.Ended {
				fmt.Fprint(bw, "event: end\ndata: {}\n\n")
				bw.Flush()
				fl.Flush()
				return nil
			}
		}
		select {
		case <-r.Context().Done():
			return nil
		case <-time.After(300 * time.Millisecond):
		}
	}
	return nil
}

func (s *Server) validate(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	src, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if err != nil {
		return err
	}
	g, err := compiler.Compile(src)
	if err != nil {
		if ce, ok := err.(*compiler.Error); ok {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return writeJSON(w, map[string]any{"valid": false, "issues": ce.Issues})
		}
		return invalid("%v", err)
	}
	return writeJSON(w, map[string]any{"valid": true, "graph": g})
}

func (s *Server) previews(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	var out []*store.Preview
	err := s.E.Store.View(func(st *store.State, _ time.Time) error {
		for _, p := range st.Previews {
			out = append(out, p)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
		return nil
	})
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"previews": out})
}

func (s *Server) closePreview(w http.ResponseWriter, r *http.Request, p *engine.Principal) error {
	pr, err := strconv.Atoi(r.PathValue("pr"))
	if err != nil {
		return invalid("pull request number must be a number")
	}
	pv, err := s.E.ClosePreview(r.PathValue("repo"), pr, p.Name)
	if err != nil {
		return err
	}
	return writeJSON(w, pv)
}

func (s *Server) pullRequests(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	var out []*store.PullRequest
	err := s.E.Store.View(func(st *store.State, _ time.Time) error {
		for _, p := range st.PRs {
			out = append(out, p)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
		return nil
	})
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"pull_requests": out})
}

func (s *Server) deliveries(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	var out []*store.Delivery
	err := s.E.Store.View(func(st *store.State, _ time.Time) error {
		for _, d := range st.Deliveries {
			out = append(out, d)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
		return nil
	})
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"deliveries": out})
}

func (s *Server) webhook(w http.ResponseWriter, r *http.Request) {
	if s.E == nil {
		problem(w, r, http.StatusServiceUnavailable, "dependency_unavailable", "no engine")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, engine.MaxWebhookBytes+1))
	if err != nil {
		problem(w, r, http.StatusBadRequest, "invalid", "could not read the body")
		return
	}
	res, err := s.E.ReceiveWebhook(r.Header, body)
	if err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
	writeJSON(w, res)
}

func (s *Server) releases(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	var out []*store.Release
	err := s.E.Store.View(func(st *store.State, _ time.Time) error {
		for _, rl := range st.Releases {
			out = append(out, rl)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
		return nil
	})
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"releases": out})
}

func (s *Server) propose(w http.ResponseWriter, r *http.Request, p *engine.Principal) error {
	var b struct {
		RunID    string `json:"run_id"`
		Artifact string `json:"artifact"`
	}
	if err := decode(r, &b); err != nil {
		return err
	}
	if b.Artifact == "" {
		b.Artifact = "site"
	}
	repo, err := s.runRepo(b.RunID)
	if err != nil {
		return err
	}
	if err := s.repoScope(p, engine.ActReleasePropose, repo); err != nil {
		return err
	}
	rel, err := s.E.ProposeRelease(b.RunID, b.Artifact, p.Name)
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusCreated)
	return writeJSON(w, rel)
}

func (s *Server) releaseRepo(id string) (string, error) {
	var repo string
	err := s.E.Store.View(func(st *store.State, _ time.Time) error {
		rl, ok := st.Releases[id]
		if !ok {
			return &engine.Error{Kind: engine.NotFound, Msg: "no release " + id}
		}
		repo = rl.RepoID
		return nil
	})
	return repo, err
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request, p *engine.Principal) error {
	var b struct {
		CandidateHash string `json:"candidate_hash"`
	}
	if err := decode(r, &b); err != nil {
		return err
	}
	repo, err := s.releaseRepo(r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := s.repoScope(p, engine.ActReleaseApprove, repo); err != nil {
		return err
	}
	rel, err := s.E.ApproveRelease(r.PathValue("id"), p.Name, b.CandidateHash)
	if err != nil {
		return err
	}
	return writeJSON(w, rel)
}

func (s *Server) deploy(w http.ResponseWriter, r *http.Request, p *engine.Principal) error {
	repo, err := s.releaseRepo(r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := s.repoScope(p, engine.ActReleaseDeploy, repo); err != nil {
		return err
	}
	rel, err := s.E.DeployRelease(r.PathValue("id"), p.Name)
	if err != nil {
		return err
	}
	return writeJSON(w, rel)
}

func (s *Server) staging(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	var stg store.Staging
	s.E.Store.View(func(st *store.State, _ time.Time) error { stg = *st.Staging; return nil })
	return writeJSON(w, stg)
}

func (s *Server) rollback(w http.ResponseWriter, r *http.Request, p *engine.Principal) error {
	stg, err := s.E.Rollback(p.Name)
	if err != nil {
		return err
	}
	return writeJSON(w, stg)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	var out []*store.Event
	err := s.E.Store.View(func(st *store.State, _ time.Time) error {
		for _, ev := range st.Events {
			if ev.Seq > after {
				out = append(out, ev)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return writeJSON(w, map[string]any{"events": out})
}

func (s *Server) roles(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	return writeJSON(w, map[string]any{"roles": engine.Roles, "permissions": engine.Permissions()})
}

type userView struct {
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	Repos     []string  `json:"repos,omitempty"`
	TokenID   string    `json:"token_id,omitempty"`
	Disabled  bool      `json:"disabled"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Server) users(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	var out []userView
	err := s.E.Store.View(func(st *store.State, _ time.Time) error {
		for _, u := range st.Users {
			out = append(out, userView{u.Name, u.Role, u.Repos, u.TokenID, u.Disabled, u.CreatedAt})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return nil
	})
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"users": out})
}

func (s *Server) addUser(w http.ResponseWriter, r *http.Request, p *engine.Principal) error {
	var b struct {
		Name  string   `json:"name"`
		Role  string   `json:"role"`
		Repos []string `json:"repos"`
	}
	if err := decode(r, &b); err != nil {
		return err
	}
	u, err := s.E.AddUser(b.Name, b.Role, b.Repos, p.Name)
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusCreated)
	return writeJSON(w, userView{u.Name, u.Role, u.Repos, u.TokenID, u.Disabled, u.CreatedAt})
}

func (s *Server) issueToken(w http.ResponseWriter, r *http.Request, p *engine.Principal) error {
	tok, err := s.E.IssueToken(r.PathValue("name"), p.Name)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return writeJSON(w, map[string]string{"user": r.PathValue("name"), "token": tok, "note": "shown once; only its hash is stored"})
}

func (s *Server) disableUser(w http.ResponseWriter, r *http.Request, p *engine.Principal) error {
	if err := s.E.DisableUser(r.PathValue("name"), p.Name); err != nil {
		return err
	}
	return writeJSON(w, map[string]string{"user": r.PathValue("name"), "status": "disabled"})
}

func (s *Server) cacheStats(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	var c map[string]int64
	s.E.Store.View(func(st *store.State, _ time.Time) error {
		c = map[string]int64{}
		for k, v := range st.Counters {
			if strings.HasPrefix(k, "cache_") {
				c[k] = v
			}
		}
		return nil
	})
	return writeJSON(w, map[string]any{"disk": s.E.Cache.Scan(), "counters": c})
}

func (s *Server) gcPlan(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	plan, err := s.E.PlanGC(time.Hour)
	if err != nil {
		return err
	}
	return writeJSON(w, plan)
}

func (s *Server) previewFiles(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	pr, _ := strconv.Atoi(r.PathValue("pr"))
	dir := s.E.PreviewDir(r.PathValue("repo"), pr)
	if dir == "" {
		return &engine.Error{Kind: engine.NotFound, Msg: "no routed preview for that pull request"}
	}
	serveDir(w, r, dir, fmt.Sprintf("/previews/%s/%d", r.PathValue("repo"), pr))
	return nil
}

func (s *Server) stagingFiles(w http.ResponseWriter, r *http.Request, _ *engine.Principal) error {
	dir, _ := s.E.StagingDir()
	if dir == "" {
		return &engine.Error{Kind: engine.NotFound, Msg: "nothing is deployed to staging yet"}
	}
	serveDir(w, r, dir, "/staging")
	return nil
}

// serveDir serves only regular, non-hidden files from dir.
func serveDir(w http.ResponseWriter, r *http.Request, dir, prefix string) {
	name := strings.TrimPrefix(r.URL.Path, prefix)
	if name == "/" || name == "" {
		name = "/index.html"
	}
	if strings.Contains(name, "..") || strings.Contains(name, "/.") {
		http.NotFound(w, r)
		return
	}
	p := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(name, "/")))
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	http.ServeFile(w, r, p)
}
