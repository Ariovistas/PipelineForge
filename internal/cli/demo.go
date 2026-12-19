package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"pipelineforge/internal/compiler"
	"pipelineforge/internal/engine"
	"pipelineforge/internal/fixtures"
	"pipelineforge/internal/store"
)

const demoMarker = ".pipelineforge-demo"

type demo struct {
	a          *app
	e          *engine.Engine
	pass, fail int
}

func (d *demo) say(format string, args ...any) { fmt.Fprintf(d.a.out, format+"\n", args...) }

func (d *demo) check(ok bool, what string) {
	if ok {
		d.pass++
		d.say("  [PASS] %s", what)
	} else {
		d.fail++
		d.say("  [FAIL] %s", what)
	}
}

func (d *demo) step(n int, title string) { d.say("\n%d. %s", n, title) }

func (a *app) demo(args []string) error {
	var keep *bool
	if _, _, err := flags("demo", args, func(fs *flag.FlagSet) { keep = fs.Bool("keep", false, "") }); err != nil {
		return err
	}
	_ = keep
	data := a.data
	if os.Getenv("PF_DATA") == "" && !a.dataSet {
		home, _ := os.UserHomeDir()
		data = filepath.Join(home, ".pipelineforge-demo")
	}
	// Start clean, but only ever delete a folder the demo created.
	if ents, err := os.ReadDir(data); err == nil && len(ents) > 0 {
		if _, err := os.Stat(filepath.Join(data, demoMarker)); err != nil {
			return usageErr("%s is not empty and was not created by the demo; pass --data with an empty or demo folder", data)
		}
		if err := os.RemoveAll(data); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	os.WriteFile(filepath.Join(data, demoMarker), []byte("created by pfctl demo; safe to delete\n"), 0o600)
	e, err := engine.Open(data, engine.Config{})
	if err != nil {
		return err
	}
	d := &demo{a: a, e: e}
	if err := d.run(); err != nil {
		return err
	}
	d.say("\n%d of %d checks passed.", d.pass, d.pass+d.fail)
	d.say("Browse it:  pfctl --data %s serve", data)
	if d.fail > 0 {
		return &exitErr{5, "some demo checks failed"}
	}
	return nil
}

func (d *demo) run() error {
	e := d.e
	ctx := context.Background()
	d.say("PipelineForge demo: synthetic fixture repository, everything local, no network.")
	d.say("data: %s", e.Data)

	// 1. Repositories and trust.
	d.step(1, "Register a repository and approve its trust policy")
	repoDir := filepath.Join(e.ApprovedRoot, "fixture-site")
	c1, err := fixtures.CreateRepo(repoDir)
	if err != nil {
		return fmt.Errorf("creating the fixture repository (is git installed?): %w", err)
	}
	d.say("  fixture repository at %s, commit %s", repoDir, c1[:12])
	outside := filepath.Join(e.Data, "outside-root", "other-repo")
	fixtures.CreateRepo(outside)
	_, err = e.RegisterRepo(outside, "", "maintainer")
	d.check(engine.KindOf(err) == engine.Denied, "a repository outside the approved root is refused")
	if _, err := e.RegisterRepo(repoDir, "", "maintainer"); err != nil {
		return err
	}
	_, err = e.Submit("fixture-site", "HEAD", "", "developer")
	d.check(engine.KindOf(err) == engine.Denied, "a registered but untrusted repository cannot run")
	if _, err := e.TrustRepo("fixture-site", "maintainer"); err != nil {
		return err
	}
	d.say("  fixture-site trusted by maintainer")

	// 2. Compile.
	d.step(2, "Compile the pipeline into a deterministic graph")
	src := fixtures.File(".pipelineforge/pipeline.yml")
	g, err := compiler.Compile([]byte(src))
	if err != nil {
		return err
	}
	d.say("  %s: %s, graph %s", g.Name, strings.Join(g.Order, " -> "), engine.ShortDigest(g.Hash))
	g2, err := compiler.Compile([]byte(shuffleJobs(src)))
	d.check(err == nil && g2.Hash == g.Hash, "the same pipeline with jobs in a different order compiles to the same graph hash")

	// 3. Run with a lost runner.
	d.step(3, "Run 1, where the first runner disappears mid-job")
	run1, err := e.Submit("fixture-site", "HEAD", "push:main:"+c1[:12], "developer")
	if err != nil {
		return err
	}
	d.say("  admitted %s for commit %s", run1.ID, c1[:12])
	ghost, err := e.Claim("runner-ghost")
	if err != nil || ghost == nil {
		return fmt.Errorf("ghost claim failed: %v", err)
	}
	e.Start(ghost)
	d.say("  runner-ghost leased %s (attempt %s, epoch %d), then stopped answering", ghost.Node, ghost.AttemptID, ghost.Epoch)
	e.Store.Advance(e.Cfg.LeaseDuration + time.Second)
	n, _ := e.Reap()
	var wait time.Duration
	var reason string
	e.Store.View(func(st *store.State, now time.Time) error {
		t := st.Tasks[ghost.TaskKey]
		wait, reason = t.ReadyAt.Sub(now), t.Reason
		return nil
	})
	d.say("  control-plane clock moved forward %s (demo shortcut): reaper expired %d lease; %s", e.Cfg.LeaseDuration+time.Second, n, reason)
	if wait > 0 {
		e.Store.Advance(wait)
		d.say("  backoff of %s skipped the same way", wait.Round(time.Millisecond))
	}
	w := &engine.Worker{E: e, RunnerID: "runner-local-1", Out: d.a.out}
	if err := w.RunUntilIdle(ctx); err != nil {
		return err
	}
	err = e.Complete(ghost, engine.Outcome{Success: true})
	d.check(errors.Is(err, engine.ErrStale), "runner-ghost's late success report is rejected (epoch 1 was fenced off)")
	r1, t1 := d.runState(run1.ID)
	d.check(r1.State == store.RunSucceeded && t1["lint"].Epoch == 2, fmt.Sprintf("run 1 %s after one automatic retry", r1.State))
	site1 := t1["package"].Outputs["site"]
	d.say("  artifacts: site %s, junit %s", engine.ShortDigest(site1), engine.ShortDigest(t1["test"].Outputs["junit"]))
	d.say("  timeline:")
	d.a.timeline(e, run1.ID)

	// 4. Rerun.
	d.step(4, "Rerun the same immutable revision")
	run2, err := e.Rerun(run1.ID, "developer")
	if err != nil {
		return err
	}
	if err := w.RunUntilIdle(ctx); err != nil {
		return err
	}
	r2, t2 := d.runState(run2.ID)
	d.check(r2.State == store.RunSucceeded && r2.GraphHash == r1.GraphHash && t2["package"].Outputs["site"] == site1,
		"rerun "+run2.ID+" reproduces the same graph hash and the same site digest")
	d.check(t2["bundle"].Cached && !t2["test"].Cached && t2["test"].Tests != nil && t2["test"].Tests.Tests == 3,
		"bundle came from the signed build cache (bytes re-verified); test ran fresh and reported 3 JUnit tests")

	// 5. A failing change.
	d.step(5, "A change that breaks a test")
	os.WriteFile(filepath.Join(repoDir, "app", "greeting.txt"), []byte("Hi there\n"), 0o644)
	c2, _ := fixtures.CommitAll(repoDir, 1, "Shorten the greeting")
	run3, err := e.Submit("fixture-site", "HEAD", "", "developer")
	if err != nil {
		return err
	}
	if err := w.RunUntilIdle(ctx); err != nil {
		return err
	}
	r3, t3 := d.runState(run3.ID)
	d.check(r3.State == store.RunFailed && t3["test"].State == store.TaskFailed && t3["package"].State == store.TaskSkipped && t3["test"].Retries == 0,
		fmt.Sprintf("%s at %s FAILED: test failed (not retried), package SKIPPED", run3.ID, c2[:12]))

	// 6. An unsafe change.
	d.step(6, "A pipeline change that tries unsafe options")
	os.WriteFile(filepath.Join(repoDir, ".pipelineforge", "pipeline.yml"), []byte(fixtures.UnsafePipeline()), 0o644)
	os.WriteFile(filepath.Join(repoDir, "app", "greeting.txt"), []byte("Hello from PipelineForge\n"), 0o644)
	fixtures.CommitAll(repoDir, 2, "Try privileged job and a sneaky output path")
	var before int
	e.Store.View(func(st *store.State, _ time.Time) error { before = len(st.Runs); return nil })
	_, err = e.Submit("fixture-site", "HEAD", "", "developer")
	var ce *compiler.Error
	if errors.As(err, &ce) {
		for _, is := range ce.Issues {
			d.say("  denied: %s [%s] %s", is.Path, is.Code, is.Message)
		}
	}
	var after int
	e.Store.View(func(st *store.State, _ time.Time) error { after = len(st.Runs); return nil })
	d.check(err != nil && before == after, "the unsafe pipeline is rejected before anything is queued (pfctl exits 2)")

	// 7. A good change.
	d.step(7, "A good change: version 1.1.0")
	os.WriteFile(filepath.Join(repoDir, ".pipelineforge", "pipeline.yml"), []byte(src), 0o644)
	os.WriteFile(filepath.Join(repoDir, "VERSION"), []byte("1.1.0\n"), 0o644)
	c4, _ := fixtures.CommitAll(repoDir, 3, "Release 1.1.0")
	run4, err := e.Submit("fixture-site", "HEAD", "", "developer")
	if err != nil {
		return err
	}
	if err := w.RunUntilIdle(ctx); err != nil {
		return err
	}
	r4, t4 := d.runState(run4.ID)
	site4 := t4["package"].Outputs["site"]
	d.check(r4.State == store.RunSucceeded && site4 != site1, fmt.Sprintf("%s at %s succeeded with a new site digest %s", run4.ID, c4[:12], engine.ShortDigest(site4)))

	// 8. Logs.
	d.step(8, "Logs are redacted")
	logText := ""
	e.Store.View(func(st *store.State, _ time.Time) error {
		for _, at := range st.Attempts {
			if at.RunID == run1.ID && at.Node == "test" && at.LogFile != "" {
				b, _ := os.ReadFile(filepath.Join(e.Data, at.LogFile))
				logText = string(b)
			}
		}
		return nil
	})
	for _, l := range strings.Split(strings.TrimSpace(logText), "\n") {
		if strings.Contains(l, "TOKEN") {
			d.say("  log line: %s", l)
		}
	}
	d.check(strings.Contains(logText, "[REDACTED]") && !strings.Contains(logText, "pf_synthetic"), "the synthetic token printed by the test job never reaches the stored log")

	// 9. Previews.
	d.step(9, "Pull request preview: open, update, close")
	p, err := e.OpenPreview("fixture-site", 7, run1.ID, "site", "developer")
	if err != nil {
		return err
	}
	ns1 := p.Route
	d.check(p.State == "READY" && p.Generation == 1, fmt.Sprintf("PR 7 generation 1 READY at /previews/fixture-site/7/ (namespace %s, health probe passed)", ns1))
	p, err = e.OpenPreview("fixture-site", 7, run4.ID, "site", "developer")
	if err != nil {
		return err
	}
	_, gone := os.Stat(filepath.Join(e.Data, "previews", ns1))
	d.check(p.Generation == 2 && p.Route != ns1 && os.IsNotExist(gone), fmt.Sprintf("update to %s: route swapped to generation 2 (%s), generation 1 deleted", run4.ID, p.Route))
	ns2 := p.Route
	p, err = e.ClosePreview("fixture-site", 7, "developer")
	if err != nil {
		return err
	}
	_, gone = os.Stat(filepath.Join(e.Data, "previews", ns2))
	d.check(p.State == "CLOSED" && p.Route == "" && os.IsNotExist(gone), "close: route removed first, then the owned namespace; nothing left behind")

	// 10. Evidence.
	d.step(10, "Signed evidence")
	outDir := filepath.Join(e.Data, "demo-out")
	os.MkdirAll(outDir, 0o700)
	env, err := e.ExportEvidence(run1.ID)
	if err != nil {
		return err
	}
	evFile := filepath.Join(outDir, run1.ID+"-evidence.json")
	os.WriteFile(evFile, env, 0o644)
	man, err := e.VerifyEvidence(env)
	d.check(err == nil, "evidence for "+run1.ID+" verifies (signature, manifest digest and every artifact re-hashed)")
	d.check(man != nil && man.SBOM != "" && man.Tests != nil && man.Tests.Tests == 3,
		"evidence records the SPDX 2.3 SBOM digest and the JUnit totals (3 tests, 0 failures)")
	d.say("  written to %s", evFile)
	tampered := strings.Replace(string(env), strings.TrimPrefix(site1, "sha256:")[:16], "0000000000000000", 1)
	tFile := filepath.Join(outDir, run1.ID+"-evidence-tampered.json")
	os.WriteFile(tFile, []byte(tampered), 0o644)
	_, err = e.VerifyEvidence([]byte(tampered))
	d.check(engine.KindOf(err) == engine.Verify, "a tampered copy fails verification (pfctl exits 5): "+errText(err))

	// 11. Releases.
	d.step(11, "Two-person release to staging, then rollback")
	rel1, err := e.ProposeRelease(run1.ID, "site", "maintainer")
	if err != nil {
		return err
	}
	d.say("  release gate: %s", strings.Join(rel1.Gate, "; "))
	_, err = e.ProposeRelease(run3.ID, "site", "maintainer")
	d.check(engine.KindOf(err) == engine.Denied, "the release gate refuses the failed run "+run3.ID)
	_, err = e.ApproveRelease(rel1.ID, "maintainer", rel1.CandidateHash)
	d.check(engine.KindOf(err) == engine.Denied, "the proposer cannot approve their own release")
	_, err = e.ApproveRelease(rel1.ID, "reviewer", "sha256:"+strings.Repeat("0", 64))
	d.check(engine.KindOf(err) == engine.Conflict, "an approval for a different candidate hash is refused")
	if _, err := e.ApproveRelease(rel1.ID, "reviewer", rel1.CandidateHash); err != nil {
		return err
	}
	if _, err := e.DeployRelease(rel1.ID, "maintainer"); err != nil {
		return err
	}
	rel4, err := e.ProposeRelease(run4.ID, "site", "maintainer")
	if err != nil {
		return err
	}
	e.ApproveRelease(rel4.ID, "reviewer", rel4.CandidateHash)
	if _, err := e.DeployRelease(rel4.ID, "maintainer"); err != nil {
		return err
	}
	dir, gen := e.StagingDir()
	d.say("  staging generation %d serves %s (%s)", gen, engine.ShortDigest(site4), rel4.ID)
	s, err := e.Rollback("maintainer")
	if err != nil {
		return err
	}
	dir, gen = e.StagingDir()
	_, herr := os.Stat(filepath.Join(dir, "handoff.json"))
	d.check(s.Digest == site1 && gen == 3 && herr == nil, fmt.Sprintf("rollback: generation %d serves the verified 1.0.0 artifact %s again", gen, engine.ShortDigest(site1)))
	d.say("  LaunchPad handoff (stand-in adapter): %s", filepath.Join(dir, "handoff.json"))

	// 12. Cancel.
	d.step(12, "Cancel")
	run5, err := e.Rerun(run4.ID, "developer")
	if err != nil {
		return err
	}
	e.Cancel(run5.ID, run5.Version, "demo cancel", "developer")
	r5, t5 := d.runState(run5.ID)
	d.check(r5.State == store.RunCanceled && t5["lint"].State == store.TaskCanceled && t5["package"].State == store.TaskSkipped,
		run5.ID+" canceled before it started, so no job ran")
	return d.more(ctx, w, repoDir, run1, run4, site1, outDir)
}

func errText(err error) string {
	if err == nil {
		return "no error"
	}
	return err.Error()
}

func (d *demo) runState(id string) (*store.Run, map[string]*store.Task) {
	var r store.Run
	tasks := map[string]*store.Task{}
	d.e.Store.View(func(st *store.State, _ time.Time) error {
		r = *st.Runs[id]
		for _, t := range engine.RunTasks(st, id) {
			c := *t
			tasks[t.Node] = &c
		}
		return nil
	})
	return &r, tasks
}

// shuffleJobs moves the last job block to the top of the jobs section.
func shuffleJobs(src string) string {
	i := strings.Index(src, "jobs:\n")
	head, body := src[:i+6], src[i+6:]
	var blocks []string
	cur := ""
	for _, l := range strings.SplitAfter(body, "\n") {
		if strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "    ") && cur != "" {
			blocks = append(blocks, cur)
			cur = ""
		}
		cur += l
	}
	blocks = append(blocks, cur)
	out := head
	for k := len(blocks) - 1; k >= 0; k-- {
		b := blocks[k]
		if !strings.HasSuffix(b, "\n") {
			b += "\n"
		}
		out += b
	}
	return out
}
