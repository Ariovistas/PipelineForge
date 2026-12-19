// Package cli implements pfctl, PipelineForge's command-line interface.
//
// Exit codes: 0 success, 1 internal error, 2 invalid input or not found,
// 3 denied or blocked (including conflicts and quotas), 4 a dependency is
// unavailable, 5 verification failed.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"pipelineforge/internal/api"
	"pipelineforge/internal/compiler"
	"pipelineforge/internal/engine"
	"pipelineforge/internal/runner"
	"pipelineforge/internal/store"
)

// Version of pfctl.
const Version = "1.0.0"

type app struct {
	out, errw io.Writer
	data      string
	dataSet   bool
	asJSON    bool
	actor     string
}

type exitErr struct {
	code int
	msg  string
}

func (e *exitErr) Error() string { return e.msg }

func usageErr(format string, a ...any) error { return &exitErr{2, fmt.Sprintf(format, a...)} }

const usage = `pfctl - PipelineForge (` + Version + `)

Usage: pfctl [--data DIR] [--json] [--as NAME] <command> ...

  demo                                  run the end-to-end demo on synthetic data
  doctor                                check this machine
  repo add PATH [--name N]              register a local Git repository (starts disabled)
  repo trust NAME                       approve a repository's trust policy
  repo list
  pipeline validate FILE                compile a pipeline file and print its graph
  run submit REPO [--rev R] [--trigger KEY] [--wait]
  run rerun RUN [--wait]                rerun the same immutable revision
  run status RUN | run list | run timeline RUN
  run cancel RUN [--version N] [--reason TEXT]
  worker [--runner ID]                  run queued jobs until idle
  preview open REPO --pr N --run RUN [--artifact site]
  preview close REPO --pr N | preview list | preview sweep
  release propose RUN [--artifact site]
  release approve REL --candidate HASH  (a different person than the proposer)
  release deploy REL --confirm | release rollback --confirm | release list
  evidence export RUN [--out FILE] | evidence verify FILE
  healthcheck [--addr 127.0.0.1:8059]   exit 0 when the server answers /healthz
  serve [--addr 127.0.0.1:8059] [--worker] [--allow-remote] [--token-file F]
                                        start the API and operator workspace (same as pfd)
  logs ATTEMPT [--follow]               stream an attempt's redacted log
  sbom RUN [--out FILE]                 print a succeeded run's SPDX 2.3 SBOM
  user add NAME --role R [--repo NAME]  roles: admin maintainer reviewer operator viewer
  user token NAME | user disable NAME | user list | user roles
  webhook send FILE --event E --delivery ID   sign and deliver a recorded webhook body
  webhook secret | webhook list | prs   (pull requests the reconciler tracks)
  reconcile                             reconcile pull requests and sweep previews once
  cache stats                           signed build-cache entries and hit counters
  admin backup --out FILE | admin verify FILE | admin restore FILE --to DIR
  admin gc [--apply] [--grace 1h]       plan (or apply) artifact garbage collection
  admin metrics                         print Prometheus metrics
  events [--after N]                    print the audit log
  bench                                 run the compiler and scheduler benchmarks

Data lives in --data (default: $PF_DATA or ~/.pipelineforge).
Exit codes: 0 ok, 2 invalid, 3 denied or blocked, 4 dependency unavailable, 5 verification failed.
`

// Main runs pfctl and returns the exit code.
func Main(args []string, out, errw io.Writer) int {
	a := &app{out: out, errw: errw}
	a.data = os.Getenv("PF_DATA")
	if a.data == "" {
		home, _ := os.UserHomeDir()
		a.data = filepath.Join(home, ".pipelineforge")
	}
	a.actor = os.Getenv("PF_ACTOR")
	if a.actor == "" {
		a.actor = "local-admin"
	}
	// Global flags may come before the command.
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch {
		case args[0] == "--json":
			a.asJSON = true
			args = args[1:]
		case (args[0] == "--data" || args[0] == "--as") && len(args) > 1:
			if args[0] == "--data" {
				a.data, a.dataSet = args[1], true
			} else {
				a.actor = args[1]
			}
			args = args[2:]
		case strings.HasPrefix(args[0], "--data="):
			a.data, a.dataSet = strings.TrimPrefix(args[0], "--data="), true
			args = args[1:]
		case strings.HasPrefix(args[0], "--as="):
			a.actor = strings.TrimPrefix(args[0], "--as=")
			args = args[1:]
		case args[0] == "-h" || args[0] == "--help":
			fmt.Fprint(out, usage)
			return 0
		case args[0] == "--version":
			fmt.Fprintln(out, "pfctl", Version)
			return 0
		default:
			fmt.Fprintf(errw, "unknown option %s\n\n%s", args[0], usage)
			return 2
		}
	}
	if len(args) == 0 {
		fmt.Fprint(errw, usage)
		return 2
	}
	err := a.dispatch(args)
	return a.finish(err)
}

func (a *app) finish(err error) int {
	if err == nil {
		return 0
	}
	code := 1
	var ee *exitErr
	switch {
	case errors.As(err, &ee):
		code = ee.code
	default:
		switch engine.KindOf(err) {
		case engine.Invalid, engine.NotFound:
			code = 2
		case engine.Denied, engine.Conflict, engine.Quota:
			code = 3
		case engine.Unavailable:
			code = 4
		case engine.Verify:
			code = 5
		}
		if errors.Is(err, store.ErrBusy) {
			code = 4
		}
	}
	if a.asJSON {
		json.NewEncoder(a.out).Encode(map[string]any{"error": err.Error(), "kind": string(engine.KindOf(err)), "exit_code": code})
	} else {
		fmt.Fprintln(a.errw, "error:", err)
	}
	return code
}

func (a *app) engine() (*engine.Engine, error) { return engine.Open(a.data, engine.Config{}) }

func (a *app) emit(v any, human func()) {
	if a.asJSON {
		enc := json.NewEncoder(a.out)
		enc.SetIndent("", "  ")
		enc.Encode(v)
		return
	}
	human()
}

// flags parses subcommand flags, allowing flags after positionals.
func flags(name string, args []string, def func(fs *flag.FlagSet)) (*flag.FlagSet, []string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	def(fs)
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return nil, nil, usageErr("%s: %v", name, err)
		}
		args = fs.Args()
		if len(args) > 0 {
			pos = append(pos, args[0])
			args = args[1:]
		}
	}
	return fs, pos, nil
}

func (a *app) dispatch(args []string) error {
	cmd, rest := args[0], args[1:]
	sub := ""
	if len(rest) > 0 {
		sub = rest[0]
	}
	switch cmd {
	case "demo":
		return a.demo(rest)
	case "doctor":
		return a.doctor()
	case "serve":
		return a.serve(rest)
	case "worker":
		return a.worker(rest)
	case "logs":
		return a.logs(rest)
	case "repo":
		return a.repo(sub, tail(rest))
	case "pipeline":
		if sub != "validate" {
			return usageErr("usage: pfctl pipeline validate FILE")
		}
		return a.validate(tail(rest))
	case "run":
		return a.run(sub, tail(rest))
	case "preview":
		return a.preview(sub, tail(rest))
	case "release":
		return a.release(sub, tail(rest))
	case "evidence":
		return a.evidence(sub, tail(rest))
	case "sbom":
		return a.sbomCmd(rest)
	case "user":
		return a.user(sub, tail(rest))
	case "webhook":
		return a.webhook(sub, tail(rest))
	case "prs":
		return a.prs()
	case "reconcile":
		return a.reconcile()
	case "cache":
		return a.cacheCmd(sub)
	case "admin":
		return a.admin(sub, tail(rest))
	case "events":
		return a.eventsCmd(rest)
	case "bench":
		return a.bench(rest)
	case "healthcheck":
		return a.healthcheck(rest)
	case "help":
		fmt.Fprint(a.out, usage)
		return nil
	}
	return usageErr("unknown command %q (try pfctl help)", cmd)
}

func tail(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s[1:]
}

// ---- doctor ----

func (a *app) doctor() error {
	type check struct {
		Name, Status, Detail string
	}
	var checks []check
	add := func(n string, ok bool, d string) {
		s := "ok"
		if !ok {
			s = "missing"
		}
		checks = append(checks, check{n, s, d})
	}
	if p, err := exec.LookPath("git"); err == nil {
		v, _ := exec.Command("git", "--version").Output()
		add("git", true, strings.TrimSpace(string(v))+" ("+p+")")
	} else {
		add("git", false, "install Git to register and snapshot repositories")
	}
	if err := runner.Supported(); err != nil {
		add("job runner", false, err.Error())
	} else {
		_, err := exec.LookPath("sh")
		add("job runner", err == nil, "local process runner with a fresh workspace per attempt (local stand-in for a VM)")
	}
	e, err := a.engine()
	add("data directory", err == nil, a.data)
	if err == nil {
		add("evidence key", true, "ed25519 key in "+filepath.Join(e.Data, "keys"))
		add("approved repository root", true, e.ApprovedRoot)
	}
	bad := false
	a.emit(checks, func() {
		for _, c := range checks {
			mark := "ok "
			if c.Status != "ok" {
				mark = "!! "
				bad = true
			}
			fmt.Fprintf(a.out, "%s %-26s %s\n", mark, c.Name, c.Detail)
		}
	})
	for _, c := range checks {
		if c.Status != "ok" {
			bad = true
		}
	}
	if bad {
		return &exitErr{4, "some prerequisites are missing"}
	}
	return nil
}

// ---- repositories ----

func (a *app) repo(sub string, args []string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	switch sub {
	case "add":
		var name *string
		_, pos, err := flags("repo add", args, func(fs *flag.FlagSet) { name = fs.String("name", "", "") })
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usageErr("usage: pfctl repo add PATH [--name N]")
		}
		r, err := e.RegisterRepo(pos[0], *name, a.actor)
		if err != nil {
			return err
		}
		a.emit(r, func() {
			fmt.Fprintf(a.out, "registered %s (%s) at %s, status %s\n", r.Name, r.ID, r.Path, r.Status)
			if r.Status != "enabled" {
				fmt.Fprintf(a.out, "next: pfctl repo trust %s\n", r.Name)
			}
		})
		return nil
	case "trust":
		if len(args) != 1 {
			return usageErr("usage: pfctl repo trust NAME")
		}
		r, err := e.TrustRepo(args[0], a.actor)
		if err != nil {
			return err
		}
		a.emit(r, func() { fmt.Fprintf(a.out, "%s is now %s (trusted by %s)\n", r.Name, r.Status, r.TrustedBy) })
		return nil
	case "list":
		var repos []*store.Repo
		e.Store.View(func(st *store.State, _ time.Time) error {
			for _, r := range st.Repos {
				repos = append(repos, r)
			}
			return nil
		})
		sort.Slice(repos, func(i, j int) bool { return repos[i].ID < repos[j].ID })
		a.emit(repos, func() {
			tw := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tSTATUS\tPATH")
			for _, r := range repos {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.ID, r.Name, r.Status, r.Path)
			}
			tw.Flush()
		})
		return nil
	}
	return usageErr("usage: pfctl repo add|trust|list")
}

// ---- pipelines ----

func (a *app) validate(args []string) error {
	if len(args) != 1 {
		return usageErr("usage: pfctl pipeline validate FILE")
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		return usageErr("%v", err)
	}
	g, err := compiler.Compile(b)
	if err != nil {
		var ce *compiler.Error
		if a.asJSON && errors.As(err, &ce) {
			a.emit(map[string]any{"valid": false, "issues": ce.Issues}, nil)
			return &exitErr{2, "pipeline rejected"}
		}
		return err
	}
	a.emit(g, func() {
		fmt.Fprintf(a.out, "valid: %s, %d jobs\ngraph hash: %s\n", g.Name, len(g.Jobs), g.Hash)
		for _, j := range g.Jobs {
			needs := "-"
			if len(j.Needs) > 0 {
				needs = strings.Join(j.Needs, ",")
			}
			fmt.Fprintf(a.out, "  %d. %-10s level %d  needs %-12s timeout %ds  argv %s\n", indexOf(g.Order, j.ID)+1, j.ID, j.Level, needs, j.TimeoutSeconds, strings.Join(j.Argv, " "))
		}
	})
	return nil
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return -1
}

// ---- runs ----

func (a *app) run(sub string, args []string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	switch sub {
	case "submit":
		var rev, trig *string
		var wait *bool
		_, pos, err := flags("run submit", args, func(fs *flag.FlagSet) {
			rev = fs.String("rev", "HEAD", "")
			trig = fs.String("trigger", "", "")
			wait = fs.Bool("wait", false, "")
		})
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usageErr("usage: pfctl run submit REPO [--rev R] [--trigger KEY] [--wait]")
		}
		r, err := e.Submit(pos[0], *rev, *trig, a.actor)
		if err != nil {
			return err
		}
		return a.afterSubmit(e, r, *wait)
	case "rerun":
		var wait *bool
		_, pos, err := flags("run rerun", args, func(fs *flag.FlagSet) { wait = fs.Bool("wait", false, "") })
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usageErr("usage: pfctl run rerun RUN [--wait]")
		}
		r, err := e.Rerun(pos[0], a.actor)
		if err != nil {
			return err
		}
		return a.afterSubmit(e, r, *wait)
	case "status":
		if len(args) != 1 {
			return usageErr("usage: pfctl run status RUN")
		}
		return a.status(e, args[0])
	case "timeline":
		if len(args) != 1 {
			return usageErr("usage: pfctl run timeline RUN")
		}
		return a.timeline(e, args[0])
	case "list":
		var runs []*store.Run
		names := map[string]string{}
		e.Store.View(func(st *store.State, _ time.Time) error {
			for _, r := range st.Runs {
				runs = append(runs, r)
			}
			for id, r := range st.Repos {
				names[id] = r.Name
			}
			return nil
		})
		sort.Slice(runs, func(i, j int) bool { return runs[i].ID < runs[j].ID })
		a.emit(runs, func() {
			tw := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "RUN\tREPO\tSTATE\tGRAPH\tTRIGGER")
			for _, r := range runs {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.ID, names[r.RepoID], r.State, engine.ShortDigest(r.GraphHash), r.TriggerKey)
			}
			tw.Flush()
		})
		return nil
	case "cancel":
		var ver *int
		var reason *string
		_, pos, err := flags("run cancel", args, func(fs *flag.FlagSet) {
			ver = fs.Int("version", 0, "")
			reason = fs.String("reason", "", "")
		})
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usageErr("usage: pfctl run cancel RUN [--version N] [--reason TEXT]")
		}
		r, err := e.Cancel(pos[0], *ver, *reason, a.actor)
		if err != nil {
			return err
		}
		a.emit(r, func() { fmt.Fprintf(a.out, "cancel recorded for %s; state %s\n", r.ID, r.State) })
		return nil
	}
	return usageErr("usage: pfctl run submit|rerun|status|timeline|list|cancel")
}

func (a *app) afterSubmit(e *engine.Engine, r *store.Run, wait bool) error {
	if !wait {
		a.emit(r, func() {
			fmt.Fprintf(a.out, "admitted %s (graph %s); start a worker with: pfctl worker\n", r.ID, engine.ShortDigest(r.GraphHash))
		})
		return nil
	}
	if !a.asJSON {
		fmt.Fprintf(a.out, "admitted %s (graph %s)\n", r.ID, engine.ShortDigest(r.GraphHash))
	}
	if err := a.work(e, "runner-local-1"); err != nil {
		return err
	}
	return a.status(e, r.ID)
}

func (a *app) work(e *engine.Engine, runnerID string) error {
	w := &engine.Worker{E: e, RunnerID: runnerID}
	if !a.asJSON {
		w.Out = a.out
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return w.RunUntilIdle(ctx)
}

func (a *app) worker(args []string) error {
	var id *string
	if _, _, err := flags("worker", args, func(fs *flag.FlagSet) { id = fs.String("runner", "runner-local-1", "") }); err != nil {
		return err
	}
	e, err := a.engine()
	if err != nil {
		return err
	}
	return a.work(e, *id)
}

type runView struct {
	Run      *store.Run       `json:"run"`
	Tasks    []*store.Task    `json:"tasks"`
	Attempts []*store.Attempt `json:"attempts"`
}

func loadRun(e *engine.Engine, id string) (*runView, error) {
	v := &runView{}
	err := e.Store.View(func(st *store.State, _ time.Time) error {
		r, err := engine.FindRun(st, id)
		if err != nil {
			return err
		}
		v.Run = r
		v.Tasks = engine.RunTasks(st, id)
		for _, at := range st.Attempts {
			if at.RunID == id {
				v.Attempts = append(v.Attempts, at)
			}
		}
		sort.Slice(v.Attempts, func(i, j int) bool { return v.Attempts[i].ID < v.Attempts[j].ID })
		return nil
	})
	return v, err
}

func (a *app) status(e *engine.Engine, id string) error {
	v, err := loadRun(e, id)
	if err != nil {
		return err
	}
	a.emit(v, func() {
		fmt.Fprintf(a.out, "%s %s (version %d, graph %s)\n", v.Run.ID, v.Run.State, v.Run.Version, engine.ShortDigest(v.Run.GraphHash))
		tw := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
		for _, t := range v.Tasks {
			var outs []string
			for n, d := range t.Outputs {
				outs = append(outs, n+"="+engine.ShortDigest(d))
			}
			sort.Strings(outs)
			info := strings.Join(outs, " ")
			if t.Reason != "" {
				info = strings.TrimSpace(info + " " + t.Reason)
			}
			fmt.Fprintf(tw, "  %s\t%s\tepoch %d\t%s\n", t.Node, t.State, t.Epoch, info)
		}
		tw.Flush()
	})
	if v.Run.State == store.RunFailed {
		return &exitErr{3, "run " + v.Run.ID + " failed"}
	}
	return nil
}

func (a *app) timeline(e *engine.Engine, id string) error {
	var evs []*store.Event
	var start time.Time
	err := e.Store.View(func(st *store.State, _ time.Time) error {
		r, err := engine.FindRun(st, id)
		if err != nil {
			return err
		}
		start = r.CreatedAt
		for _, ev := range st.Events {
			if ev.Entity == id || strings.HasPrefix(ev.Entity, id+"/") {
				evs = append(evs, ev)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	a.emit(evs, func() {
		for _, ev := range evs {
			fmt.Fprintf(a.out, "  +%7.3fs  %-24s %-22s %s\n", ev.At.Sub(start).Seconds(), ev.Type, strings.TrimPrefix(ev.Entity, id+"/"), ev.Detail)
		}
	})
	return nil
}

func (a *app) logs(args []string) error {
	var follow *bool
	_, args, ferr := flags("logs", args, func(fs *flag.FlagSet) { follow = fs.Bool("follow", false, "") })
	if ferr != nil {
		return ferr
	}
	if len(args) != 1 {
		return usageErr("usage: pfctl logs ATTEMPT [--follow]")
	}
	if *follow {
		return a.followLog(args[0])
	}
	e, err := a.engine()
	if err != nil {
		return err
	}
	var file string
	err = e.Store.View(func(st *store.State, _ time.Time) error {
		at, ok := st.Attempts[args[0]]
		if !ok {
			return usageErr("no attempt %q", args[0])
		}
		file = at.LogFile
		return nil
	})
	if err != nil {
		return err
	}
	if file == "" {
		return usageErr("attempt %s has no log yet", args[0])
	}
	b, err := os.ReadFile(filepath.Join(e.Data, file))
	if err != nil {
		return err
	}
	a.out.Write(b)
	return nil
}

// ---- previews ----

func (a *app) preview(sub string, args []string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	switch sub {
	case "open", "close":
		var pr *int
		var run, art *string
		_, pos, err := flags("preview "+sub, args, func(fs *flag.FlagSet) {
			pr = fs.Int("pr", 0, "")
			run = fs.String("run", "", "")
			art = fs.String("artifact", "site", "")
		})
		if err != nil {
			return err
		}
		if len(pos) != 1 || *pr == 0 || (sub == "open" && *run == "") {
			return usageErr("usage: pfctl preview open REPO --pr N --run RUN [--artifact site] | preview close REPO --pr N")
		}
		var p *store.Preview
		if sub == "open" {
			p, err = e.OpenPreview(pos[0], *pr, *run, *art, a.actor)
		} else {
			p, err = e.ClosePreview(pos[0], *pr, a.actor)
		}
		if err != nil {
			return err
		}
		a.emit(p, func() { printPreview(a.out, pos[0], p) })
		return nil
	case "sweep":
		keys, err := e.SweepPreviews()
		if err != nil {
			return err
		}
		a.emit(keys, func() { fmt.Fprintf(a.out, "expired previews closed: %d\n", len(keys)) })
		return nil
	case "list":
		var ps []*store.Preview
		names := map[string]string{}
		e.Store.View(func(st *store.State, _ time.Time) error {
			for _, p := range st.Previews {
				ps = append(ps, p)
			}
			for id, r := range st.Repos {
				names[id] = r.Name
			}
			return nil
		})
		sort.Slice(ps, func(i, j int) bool { return ps[i].Key < ps[j].Key })
		a.emit(ps, func() {
			for _, p := range ps {
				printPreview(a.out, names[p.RepoID], p)
			}
		})
		return nil
	}
	return usageErr("usage: pfctl preview open|close|list|sweep")
}

func printPreview(w io.Writer, repo string, p *store.Preview) {
	route := "(no route)"
	if p.Route != "" {
		route = fmt.Sprintf("/previews/%s/%d/ -> %s", repo, p.PR, p.Route)
	}
	fmt.Fprintf(w, "%s PR %d: %s (desired %s), generation %d, %s, expires %s\n", repo, p.PR, p.State, p.Desired, p.Generation, route, p.ExpiresAt.Format(time.RFC3339))
	for _, g := range p.Gens {
		fmt.Fprintf(w, "    gen %d  %-8s %s  %s\n", g.Generation, g.State, g.Namespace, engine.ShortDigest(g.Digest))
	}
}

// ---- releases ----

func (a *app) release(sub string, args []string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	switch sub {
	case "propose":
		var art *string
		_, pos, err := flags("release propose", args, func(fs *flag.FlagSet) { art = fs.String("artifact", "site", "") })
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usageErr("usage: pfctl release propose RUN [--artifact site]")
		}
		r, err := e.ProposeRelease(pos[0], *art, a.actor)
		if err != nil {
			return err
		}
		a.emit(r, func() {
			fmt.Fprintf(a.out, "proposed %s for %s\ncandidate %s\nnext: a different reviewer runs pfctl --as REVIEWER release approve %s --candidate %s\n", r.ID, engine.ShortDigest(r.Digest), r.CandidateHash, r.ID, r.CandidateHash)
		})
		return nil
	case "approve":
		var cand *string
		_, pos, err := flags("release approve", args, func(fs *flag.FlagSet) { cand = fs.String("candidate", "", "") })
		if err != nil {
			return err
		}
		if len(pos) != 1 || *cand == "" {
			return usageErr("usage: pfctl release approve REL --candidate HASH")
		}
		r, err := e.ApproveRelease(pos[0], a.actor, *cand)
		if err != nil {
			return err
		}
		a.emit(r, func() {
			fmt.Fprintf(a.out, "%s approved by %s until %s\n", r.ID, r.Approval.Reviewer, r.Approval.ExpiresAt.Format(time.RFC3339))
		})
		return nil
	case "deploy", "rollback":
		var confirm *bool
		_, pos, err := flags("release "+sub, args, func(fs *flag.FlagSet) { confirm = fs.Bool("confirm", false, "") })
		if err != nil {
			return err
		}
		if sub == "deploy" && len(pos) != 1 {
			return usageErr("usage: pfctl release deploy REL --confirm")
		}
		if !*confirm {
			return &exitErr{3, "this changes the staging environment; repeat with --confirm"}
		}
		if sub == "deploy" {
			r, err := e.DeployRelease(pos[0], a.actor)
			if err != nil {
				return err
			}
			a.emit(r, func() {
				fmt.Fprintf(a.out, "%s deployed to staging generation %d (%s)\n", r.ID, r.Generation, engine.ShortDigest(r.Digest))
			})
			return nil
		}
		s, err := e.Rollback(a.actor)
		if err != nil {
			return err
		}
		a.emit(s, func() {
			fmt.Fprintf(a.out, "rolled back: staging generation %d now serves %s\n", s.Generation, engine.ShortDigest(s.Digest))
		})
		return nil
	case "list":
		var rs []*store.Release
		var stg store.Staging
		e.Store.View(func(st *store.State, _ time.Time) error {
			for _, r := range st.Releases {
				rs = append(rs, r)
			}
			stg = *st.Staging
			return nil
		})
		sort.Slice(rs, func(i, j int) bool { return rs[i].ID < rs[j].ID })
		a.emit(map[string]any{"releases": rs, "staging": stg}, func() {
			tw := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "RELEASE\tRUN\tSTATE\tDIGEST\tPROPOSED BY\tAPPROVED BY")
			for _, r := range rs {
				ap := "-"
				if r.Approval != nil {
					ap = r.Approval.Reviewer
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.RunID, r.State, engine.ShortDigest(r.Digest), r.ProposedBy, ap)
			}
			tw.Flush()
			if stg.Generation == 0 {
				fmt.Fprintln(a.out, "staging: nothing deployed yet")
			} else {
				fmt.Fprintf(a.out, "staging: generation %d serves %s\n", stg.Generation, engine.ShortDigest(stg.Digest))
			}
		})
		return nil
	}
	return usageErr("usage: pfctl release propose|approve|deploy|rollback|list")
}

// ---- evidence ----

func (a *app) evidence(sub string, args []string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	switch sub {
	case "export":
		var outFile *string
		_, pos, err := flags("evidence export", args, func(fs *flag.FlagSet) { outFile = fs.String("out", "", "") })
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usageErr("usage: pfctl evidence export RUN [--out FILE]")
		}
		b, err := e.ExportEvidence(pos[0])
		if err != nil {
			return err
		}
		if *outFile == "" {
			a.out.Write(append(b, '\n'))
			return nil
		}
		if err := os.WriteFile(*outFile, b, 0o644); err != nil {
			return err
		}
		if !a.asJSON {
			fmt.Fprintf(a.out, "wrote %s\n", *outFile)
		}
		return nil
	case "verify":
		if len(args) != 1 {
			return usageErr("usage: pfctl evidence verify FILE")
		}
		b, err := os.ReadFile(args[0])
		if err != nil {
			return usageErr("%v", err)
		}
		m, err := e.VerifyEvidence(b)
		if err != nil {
			return err
		}
		a.emit(m, func() {
			fmt.Fprintf(a.out, "verified: run %s of %s at %s, %d outputs re-hashed, signed by %s\n", m.RunID, m.RepoName, m.Commit[:12], len(m.Outputs), "this control plane")
		})
		return nil
	}
	return usageErr("usage: pfctl evidence export|verify")
}

// ---- server ----

func (a *app) serve(args []string) error {
	var addr, tokenFile *string
	var worker, remote *bool
	if _, _, err := flags("serve", args, func(fs *flag.FlagSet) {
		addr = fs.String("addr", "127.0.0.1:8059", "")
		worker = fs.Bool("worker", false, "")
		remote = fs.Bool("allow-remote", false, "")
		tokenFile = fs.String("token-file", "", "")
	}); err != nil {
		return err
	}
	e, err := a.engine()
	if err != nil {
		return err
	}
	tok := ""
	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			return usageErr("token file: %v", err)
		}
		tok = strings.TrimSpace(string(b))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return api.Serve(ctx, e, api.Options{Addr: *addr, Worker: *worker, AllowRemote: *remote, Token: tok, Out: a.out})
}
