package cli

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"pipelineforge/internal/compiler"
	"pipelineforge/internal/engine"
	"pipelineforge/internal/logs"
	"pipelineforge/internal/sbom"
	"pipelineforge/internal/store"
)

func (a *app) followLog(att string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	if err := e.Store.View(func(st *store.State, _ time.Time) error {
		if _, ok := st.Attempts[att]; !ok {
			return usageErr("no attempt %q", att)
		}
		return nil
	}); err != nil {
		return err
	}
	path := filepath.Join(e.Data, "logs", att+".jsonl")
	var after int64
	for i := 0; i < 2400; i++ {
		pg, err := logs.Read(path, after, 500)
		if err == nil {
			if pg.Gap {
				fmt.Fprintln(a.out, "[pipelineforge] (earlier lines are no longer retained)")
			}
			for _, r := range pg.Records {
				if r.Mark == "" || r.Mark == "truncated" {
					fmt.Fprintln(a.out, r.Text)
				}
			}
			after = pg.Next
			if pg.Ended {
				return nil
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return &exitErr{4, "log did not end within 10 minutes"}
}

func (a *app) sbomCmd(args []string) error {
	var out *string
	_, pos, err := flags("sbom", args, func(fs *flag.FlagSet) { out = fs.String("out", "", "") })
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: pfctl sbom RUN [--out FILE]")
	}
	e, err := a.engine()
	if err != nil {
		return err
	}
	m, err := e.BuildEvidence(pos[0])
	if err != nil {
		return err
	}
	if m.SBOM == "" {
		return usageErr("run %s has no SBOM; only succeeded runs get one", pos[0])
	}
	p, _ := e.CAS.Path(m.SBOM)
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if *out != "" {
		if err := os.WriteFile(*out, b, 0o644); err != nil {
			return err
		}
		sum, _ := sbom.Summarize(b)
		fmt.Fprintf(a.out, "%s: %s, %d files, %d packages (%s)\n", *out, sum.Version, sum.Files, sum.Packages, engine.ShortDigest(m.SBOM))
		return nil
	}
	a.out.Write(b)
	return nil
}

func (a *app) user(sub string, args []string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	switch sub {
	case "add":
		var role *string
		var repos multi
		_, pos, err := flags("user add", args, func(fs *flag.FlagSet) {
			role = fs.String("role", "viewer", "")
			fs.Var(&repos, "repo", "")
		})
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usageErr("usage: pfctl user add NAME --role ROLE [--repo NAME]...")
		}
		u, err := e.AddUser(pos[0], *role, repos, a.actor)
		if err != nil {
			return err
		}
		a.emit(u, func() {
			fmt.Fprintf(a.out, "added %s (%s); issue a token with: pfctl user token %s\n", u.Name, u.Role, u.Name)
		})
		return nil
	case "token":
		if len(args) != 1 {
			return usageErr("usage: pfctl user token NAME")
		}
		tok, err := e.IssueToken(args[0], a.actor)
		if err != nil {
			return err
		}
		a.emit(map[string]string{"user": args[0], "token": tok}, func() {
			fmt.Fprintf(a.out, "%s\n(shown once; only its hash is stored)\n", tok)
		})
		return nil
	case "disable":
		if len(args) != 1 {
			return usageErr("usage: pfctl user disable NAME")
		}
		if err := e.DisableUser(args[0], a.actor); err != nil {
			return err
		}
		fmt.Fprintf(a.out, "disabled %s; their token no longer works\n", args[0])
		return nil
	case "list":
		var users []*store.User
		e.Store.View(func(st *store.State, _ time.Time) error {
			for _, u := range st.Users {
				c := *u
				c.TokenHash = ""
				users = append(users, &c)
			}
			sort.Slice(users, func(i, j int) bool { return users[i].Name < users[j].Name })
			return nil
		})
		a.emit(users, func() {
			tw := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tROLE\tREPOS\tTOKEN\tSTATUS")
			for _, u := range users {
				st := "active"
				if u.Disabled {
					st = "disabled"
				}
				tok := "-"
				if u.TokenID != "" {
					tok = u.TokenID + "..."
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", u.Name, u.Role, orAll(u.Repos), tok, st)
			}
			tw.Flush()
		})
		return nil
	case "roles":
		perms := engine.Permissions()
		a.emit(perms, func() {
			var acts []string
			for k := range perms {
				acts = append(acts, k)
			}
			sort.Strings(acts)
			tw := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ACTION\t"+strings.Join(engine.Roles, "\t"))
			for _, act := range acts {
				line := act
				for _, r := range engine.Roles {
					mark := "-"
					for _, x := range perms[act] {
						if x == r {
							mark = "yes"
						}
					}
					line += "\t" + mark
				}
				fmt.Fprintln(tw, line)
			}
			tw.Flush()
		})
		return nil
	}
	return usageErr("usage: pfctl user add|token|disable|list|roles")
}

func orAll(r []string) string {
	if len(r) == 0 {
		return "all"
	}
	return strings.Join(r, ",")
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func (a *app) webhook(sub string, args []string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	switch sub {
	case "secret":
		fmt.Fprintf(a.out, "%s\n(stored in %s; configure your Git host's webhook with it)\n", e.Cfg.WebhookSecret, filepath.Join(e.Data, "keys", "webhook.secret"))
		return nil
	case "send":
		var event, delivery *string
		var tamper *bool
		_, pos, err := flags("webhook send", args, func(fs *flag.FlagSet) {
			event = fs.String("event", "pull_request", "")
			delivery = fs.String("delivery", "", "")
			tamper = fs.Bool("tamper", false, "")
		})
		if err != nil {
			return err
		}
		if len(pos) != 1 || *delivery == "" {
			return usageErr("usage: pfctl webhook send FILE --event E --delivery ID [--tamper]")
		}
		body, err := os.ReadFile(pos[0])
		if err != nil {
			return usageErr("%v", err)
		}
		h := http.Header{}
		h.Set("X-PF-Event", *event)
		h.Set("X-PF-Delivery", *delivery)
		h.Set("X-PF-Signature-256", engine.SignWebhook(e.Cfg.WebhookSecret, body))
		if *tamper {
			body = append(body, ' ')
		}
		res, err := e.ReceiveWebhook(h, body)
		if err != nil {
			return err
		}
		a.emit(res, func() {
			fmt.Fprintf(a.out, "%s %s: %s\n", res.Delivery.ID, strings.ToLower(res.Delivery.State), res.Message)
		})
		return nil
	case "list":
		var ds []*store.Delivery
		e.Store.View(func(st *store.State, _ time.Time) error {
			for _, d := range st.Deliveries {
				ds = append(ds, d)
			}
			sort.Slice(ds, func(i, j int) bool { return ds[i].At.Before(ds[j].At) })
			return nil
		})
		a.emit(ds, func() {
			tw := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "DELIVERY\tEVENT\tACTION\tPR\tSEQ\tSTATE\tSEEN\tREASON")
			for _, d := range ds {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\t%d\t%s\n", d.ID, d.Event, d.Action, d.PR, d.Sequence, d.State, d.Count, d.Reason)
			}
			tw.Flush()
		})
		return nil
	}
	return usageErr("usage: pfctl webhook send|secret|list")
}

func (a *app) prs() error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	var prs []*store.PullRequest
	e.Store.View(func(st *store.State, _ time.Time) error {
		for _, p := range st.PRs {
			prs = append(prs, p)
		}
		sort.Slice(prs, func(i, j int) bool { return prs[i].Key < prs[j].Key })
		return nil
	})
	a.emit(prs, func() {
		tw := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "PR\tSTATE\tHEAD\tSEQ\tRUN\tSTATUS")
		for _, p := range prs {
			h := p.Head
			if len(h) > 12 {
				h = h[:12]
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", p.Key, p.State, h, p.Sequence, p.RunID, p.Status)
		}
		tw.Flush()
	})
	return nil
}

func (a *app) reconcile() error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	if err := e.ReconcileAll(); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "reconciled pull requests and swept expired previews")
	return nil
}

func (a *app) cacheCmd(sub string) error {
	if sub != "stats" {
		return usageErr("usage: pfctl cache stats")
	}
	e, err := a.engine()
	if err != nil {
		return err
	}
	st := e.Cache.Scan()
	c := map[string]int64{}
	e.Store.View(func(s *store.State, _ time.Time) error {
		for k, v := range s.Counters {
			if strings.HasPrefix(k, "cache_") {
				c[k] = v
			}
		}
		return nil
	})
	a.emit(map[string]any{"disk": st, "counters": c}, func() {
		fmt.Fprintf(a.out, "%d signed entries; hits %d, misses %d, rejected %d\n", st.Entries, c["cache_hits_total"], c["cache_misses_total"], c["cache_rejected_total"])
	})
	return nil
}

func (a *app) admin(sub string, args []string) error {
	switch sub {
	case "backup":
		var out *string
		if _, _, err := flags("admin backup", args, func(fs *flag.FlagSet) { out = fs.String("out", "", "") }); err != nil {
			return err
		}
		if *out == "" {
			return usageErr("usage: pfctl admin backup --out FILE")
		}
		e, err := a.engine()
		if err != nil {
			return err
		}
		f, err := os.OpenFile(*out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return usageErr("%v", err)
		}
		m, err := e.Backup(f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(*out)
			return err
		}
		fmt.Fprintf(a.out, "backup %s: %d files (holds the signing key: keep it private)\n", *out, len(m.Files))
		return nil
	case "verify":
		if len(args) != 1 {
			return usageErr("usage: pfctl admin verify FILE")
		}
		f, err := os.Open(args[0])
		if err != nil {
			return usageErr("%v", err)
		}
		defer f.Close()
		m, err := engine.VerifyBackup(f)
		if err != nil {
			return &engine.Error{Kind: engine.Verify, Msg: "backup failed verification: " + err.Error()}
		}
		fmt.Fprintf(a.out, "backup verifies: %d files, every referenced artifact present and intact\n", len(m.Files))
		return nil
	case "restore":
		var to *string
		_, pos, err := flags("admin restore", args, func(fs *flag.FlagSet) { to = fs.String("to", "", "") })
		if err != nil {
			return err
		}
		if len(pos) != 1 || *to == "" {
			return usageErr("usage: pfctl admin restore FILE --to EMPTY_DIR")
		}
		f, err := os.Open(pos[0])
		if err != nil {
			return usageErr("%v", err)
		}
		defer f.Close()
		m, err := engine.Restore(f, *to)
		if err != nil {
			return err
		}
		fmt.Fprintf(a.out, "restored %d files into %s\n", len(m.Files), *to)
		return nil
	case "gc":
		var apply *bool
		var grace *time.Duration
		if _, _, err := flags("admin gc", args, func(fs *flag.FlagSet) {
			apply = fs.Bool("apply", false, "")
			grace = fs.Duration("grace", time.Hour, "")
		}); err != nil {
			return err
		}
		e, err := a.engine()
		if err != nil {
			return err
		}
		plan, err := e.PlanGC(*grace)
		if err != nil {
			return err
		}
		if !*apply {
			a.emit(plan, func() {
				fmt.Fprintf(a.out, "plan: keep %d, delete %d unreferenced blobs (%d bytes)\n", plan.Keep, len(plan.Delete), plan.Bytes)
				for _, p := range plan.Protected {
					fmt.Fprintln(a.out, "  -", p)
				}
				fmt.Fprintln(a.out, "run again with --apply to delete")
			})
			return nil
		}
		n, err := e.ApplyGC(plan, *grace, a.actor)
		if err != nil {
			return err
		}
		fmt.Fprintf(a.out, "deleted %d blobs\n", n)
		return nil
	case "metrics":
		e, err := a.engine()
		if err != nil {
			return err
		}
		m, err := e.Metrics()
		if err != nil {
			return err
		}
		fmt.Fprint(a.out, m)
		return nil
	}
	return usageErr("usage: pfctl admin backup|verify|restore|gc|metrics")
}

func (a *app) eventsCmd(args []string) error {
	var after *int64
	if _, _, err := flags("events", args, func(fs *flag.FlagSet) { after = fs.Int64("after", 0, "") }); err != nil {
		return err
	}
	e, err := a.engine()
	if err != nil {
		return err
	}
	var evs []*store.Event
	e.Store.View(func(st *store.State, _ time.Time) error {
		for _, ev := range st.Events {
			if ev.Seq > *after {
				evs = append(evs, ev)
			}
		}
		return nil
	})
	a.emit(evs, func() {
		for _, ev := range evs {
			fmt.Fprintf(a.out, "%6d %s %-18s %-26s %-22s %s\n", ev.Seq, ev.At.Format("15:04:05.000"), ev.Actor, ev.Type, ev.Entity, ev.Detail)
		}
	})
	return nil
}

// BenchResult is one measured scenario.
type BenchResult struct {
	Name    string  `json:"name"`
	N       int     `json:"n"`
	P50MS   float64 `json:"p50_ms"`
	P95MS   float64 `json:"p95_ms"`
	Target  float64 `json:"target_p95_ms"`
	Pass    bool    `json:"pass"`
	Details string  `json:"details"`
}

func (a *app) bench(args []string) error {
	var n *int
	if _, _, err := flags("bench", args, func(fs *flag.FlagSet) { n = fs.Int("n", 30, "") }); err != nil {
		return err
	}
	var results []BenchResult
	// Compiler: 100 jobs with up to 5 needs each (<= 500 edges).
	src := BenchPipeline(100, 5)
	var ds []float64
	for i := 0; i < *n; i++ {
		t := time.Now()
		if _, err := compiler.Compile([]byte(src)); err != nil {
			return err
		}
		ds = append(ds, float64(time.Since(t).Microseconds())/1000)
	}
	results = append(results, summarize("compile 100 jobs / ~480 edges", ds, 100, "plan W1 target: p95 <= 100 ms"))
	// Scheduler: claim latency with 200 ready tasks across 4 repositories.
	dir, err := os.MkdirTemp("", "pfbench-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	cds, err := BenchClaims(dir, 200)
	if err != nil {
		return err
	}
	results = append(results, summarize("claim with 200 ready tasks", cds, 250, "one state transaction per claim (file store)"))
	a.emit(results, func() {
		tw := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
		fmt.Fprintf(tw, "SCENARIO\tN\tP50 MS\tP95 MS\tTARGET\tRESULT\n")
		for _, r := range results {
			res := "pass"
			if !r.Pass {
				res = "over target"
			}
			fmt.Fprintf(tw, "%s\t%d\t%.2f\t%.2f\t%.0f\t%s\n", r.Name, r.N, r.P50MS, r.P95MS, r.Target, res)
		}
		tw.Flush()
		fmt.Fprintf(a.out, "(%s/%s, Go %s)\n", runtime.GOOS, runtime.GOARCH, runtime.Version())
	})
	return nil
}

func summarize(name string, ds []float64, target float64, details string) BenchResult {
	sort.Float64s(ds)
	q := func(p float64) float64 { return ds[int(p*float64(len(ds)-1))] }
	return BenchResult{Name: name, N: len(ds), P50MS: q(0.5), P95MS: q(0.95), Target: target, Pass: q(0.95) <= target, Details: details}
}

// BenchPipeline generates a valid pipeline with jobs jobs, each needing up
// to fan predecessors.
func BenchPipeline(jobs, fan int) string {
	var b strings.Builder
	b.WriteString("version: 1\nname: bench\njobs:\n")
	img := "registry.local/pf/toolchain@sha256:" + strings.Repeat("ab", 32)
	for i := 0; i < jobs; i++ {
		fmt.Fprintf(&b, "  j%03d:\n    image: %s\n    argv: [\"true\"]\n", i, img)
		var needs []string
		for k := 1; k <= fan && i-k >= 0; k++ {
			needs = append(needs, fmt.Sprintf("j%03d", i-k))
		}
		if len(needs) > 0 {
			fmt.Fprintf(&b, "    needs: [%s]\n", strings.Join(needs, ", "))
		}
	}
	return b.String()
}

// BenchClaims measures claim latency against a fresh engine with n ready
// tasks spread over several synthetic runs. No jobs run.
func BenchClaims(dir string, n int) ([]float64, error) {
	e, err := engine.Open(dir, engine.Config{MaxSlots: n + 1, MaxPerRepo: n + 1, CPUBudget: 10 * n, MemBudgetMiB: 1 << 30})
	if err != nil {
		return nil, err
	}
	g, err := compiler.Compile([]byte(BenchPipeline(compiler.MaxJobs, 0)))
	if err != nil {
		return nil, err
	}
	raw := compiler.Canonical(g)
	err = e.Store.Update(func(st *store.State, now time.Time) error {
		for r := 0; r*len(g.Jobs) < n; r++ {
			repo, run := fmt.Sprintf("repo_bench%d", r), fmt.Sprintf("run_bench%d", r)
			st.Repos[repo] = &store.Repo{ID: repo, Name: fmt.Sprintf("bench%d", r), Status: "enabled", CreatedAt: now}
			st.Runs[run] = &store.Run{ID: run, RepoID: repo, GraphHash: g.Hash, Graph: raw, State: store.RunQueued, Version: 1, CreatedAt: now}
			for i, j := range g.Jobs {
				st.Tasks[run+"/"+j.ID] = &store.Task{Key: run + "/" + j.ID, RunID: run, Node: j.ID, Index: i, State: store.TaskReady, ReadyAt: now, UpdatedAt: now}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var ds []float64
	for i := 0; i < n; i++ {
		t := time.Now()
		l, err := e.Claim("bench")
		if err != nil {
			return nil, err
		}
		if l == nil {
			break
		}
		ds = append(ds, float64(time.Since(t).Microseconds())/1000)
	}
	return ds, nil
}

// healthcheck is for container HEALTHCHECK lines: it needs no shell or curl.
func (a *app) healthcheck(args []string) error {
	var addr *string
	if _, _, err := flags("healthcheck", args, func(fs *flag.FlagSet) { addr = fs.String("addr", "127.0.0.1:8059", "") }); err != nil {
		return err
	}
	c := &http.Client{Timeout: 3 * time.Second}
	res, err := c.Get("http://" + *addr + "/healthz")
	if err != nil {
		return &engine.Error{Kind: engine.Unavailable, Msg: err.Error()}
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return &engine.Error{Kind: engine.Unavailable, Msg: fmt.Sprintf("/healthz answered %d", res.StatusCode)}
	}
	fmt.Fprintln(a.out, "ok")
	return nil
}
