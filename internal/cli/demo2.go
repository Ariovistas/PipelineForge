package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	"pipelineforge/internal/api"
	"pipelineforge/internal/engine"
	"pipelineforge/internal/fixtures"
	"pipelineforge/internal/store"
)

// more runs the demo's second half: build-cache tampering, the release
// gate and the staging smoke check, webhook-driven previews, roles,
// admission, backup and restore, and metrics.
func (d *demo) more(ctx context.Context, w *engine.Worker, repoDir string, run1, run4 *store.Run, site1, outDir string) error {
	e := d.e

	// 13. Cache tampering.
	d.step(13, "A tampered build-cache entry is rejected, not trusted")
	files, _ := filepath.Glob(filepath.Join(e.Data, "cache", "*", "*.json"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		os.WriteFile(f, bytes.Replace(b, []byte(`"size":`), []byte(`"size":1`), 1), 0o600)
	}
	d.say("  edited %d cache entries on disk (changed a recorded size)", len(files))
	run6, err := e.Rerun(run4.ID, "developer")
	if err != nil {
		return err
	}
	if err := w.RunUntilIdle(ctx); err != nil {
		return err
	}
	r6, t6 := d.runState(run6.ID)
	var rejected int64
	e.Store.View(func(st *store.State, _ time.Time) error { rejected = st.Counters["cache_rejected_total"]; return nil })
	d.check(r6.State == store.RunSucceeded && !t6["bundle"].Cached && rejected >= 1,
		fmt.Sprintf("%s: the entry's signature no longer verified, so it was evicted and bundle ran fresh (rejected %d)", run6.ID, rejected))

	// 14. Release gate and smoke check.
	d.step(14, "The release gate and the staging smoke check")
	good := fixtures.File("scripts/test.sh")
	os.WriteFile(filepath.Join(repoDir, "scripts", "test.sh"), []byte("#!/bin/sh\nmkdir -p out\necho 'test: (all tests deleted)'\n"+
		"printf '<testsuite name=\"fixture\" tests=\"0\" failures=\"0\"></testsuite>\\n' > out/junit.xml\n"), 0o644)
	fixtures.CommitAll(repoDir, 4, "Delete the tests (the job still exits 0)")
	run7, err := e.Submit("fixture-site", "HEAD", "", "developer")
	if err != nil {
		return err
	}
	w.RunUntilIdle(ctx)
	r7, _ := d.runState(run7.ID)
	_, err = e.ProposeRelease(run7.ID, "site", "maintainer")
	d.check(r7.State == store.RunSucceeded && engine.KindOf(err) == engine.Denied && strings.Contains(errText(err), "no tests"),
		fmt.Sprintf("%s is green but the gate refuses it: %s", run7.ID, errText(err)))
	os.WriteFile(filepath.Join(repoDir, "scripts", "test.sh"), []byte(good), 0o644)
	page := fixtures.File("app/page.html")
	os.WriteFile(filepath.Join(repoDir, "app", "page.html"), []byte(strings.Replace(page, `content="ok"`, `content="degraded"`, 1)), 0o644)
	fixtures.CommitAll(repoDir, 5, "Restore tests; page now reports degraded health")
	run8, err := e.Submit("fixture-site", "HEAD", "", "developer")
	if err != nil {
		return err
	}
	w.RunUntilIdle(ctx)
	rel8, err := e.ProposeRelease(run8.ID, "site", "maintainer")
	if err != nil {
		return err
	}
	e.ApproveRelease(rel8.ID, "reviewer", rel8.CandidateHash)
	_, genBefore := e.StagingDir()
	_, err = e.DeployRelease(rel8.ID, "operator")
	_, genAfter := e.StagingDir()
	var rel8State, health string
	var hist int
	e.Store.View(func(st *store.State, _ time.Time) error {
		rel8State, health, hist = st.Releases[rel8.ID].State, st.Staging.Health, len(st.Staging.History)
		return nil
	})
	d.check(engine.KindOf(err) == engine.Verify && rel8State == "FAILED" && genAfter == genBefore && health == "HEALTHY",
		fmt.Sprintf("%s passed tests and approval but failed the smoke check; it is FAILED and staging stays on generation %d", rel8.ID, genAfter))
	d.say("  staging history: %d entries (deploy, deploy, rollback, failed)", hist)

	// 15. Webhooks.
	d.step(15, "Signed webhooks drive a pull request preview")
	os.WriteFile(filepath.Join(repoDir, "app", "page.html"), []byte(page), 0o644)
	head, _ := fixtures.CommitAll(repoDir, 6, "Fix health marker (PR 12)")
	whDir := filepath.Join(outDir, "webhooks")
	os.MkdirAll(whDir, 0o700)
	send := func(id, action string, seq int, tamper bool) (*engine.WebhookResult, error) {
		body := fmt.Sprintf(`{"action":%q,"number":12,"sequence":%d,"repository":{"name":"fixture-site"},"pull_request":{"number":12,"head":{"sha":%q}}}`, action, seq, head)
		os.WriteFile(filepath.Join(whDir, id+".json"), []byte(body), 0o644)
		h := http.Header{}
		h.Set("X-PF-Event", "pull_request")
		h.Set("X-PF-Delivery", id)
		h.Set("X-PF-Signature-256", engine.SignWebhook(e.Cfg.WebhookSecret, []byte(body)))
		b := []byte(body)
		if tamper {
			b = bytes.Replace(b, []byte(`"number":12`), []byte(`"number":13`), 1)
		}
		return e.ReceiveWebhook(h, b)
	}
	res, err := send("dlv-0001", "opened", 1, false)
	if err != nil {
		return err
	}
	d.say("  dlv-0001 opened PR 12 at %s: %s", head[:12], res.Message)
	w.RunUntilIdle(ctx)
	e.ReconcileAll()
	var prStatus string
	e.Store.View(func(st *store.State, _ time.Time) error {
		for _, p := range st.PRs {
			if p.PR == 12 {
				prStatus = p.Status
			}
		}
		return nil
	})
	pdir := e.PreviewDir("fixture-site", 12)
	d.check(prStatus == "preview ready" && pdir != "", "the reconciler ran the PR head and routed its preview: /previews/fixture-site/12/")
	dup, err := send("dlv-0001", "opened", 1, false)
	d.check(err == nil && dup.Duplicate, "replaying dlv-0001 changes nothing (deduplicated by delivery id and body digest)")
	stale, err := send("dlv-0002", "synchronize", 1, false)
	d.check(err == nil && stale.Delivery.State == "STALE", "an out-of-order delivery with an older sequence is recorded as STALE and ignored")
	_, err = send("dlv-0003", "closed", 3, true)
	d.check(engine.KindOf(err) == engine.Denied, "a body changed after signing is quarantined: "+errText(err))
	if _, err := send("dlv-0004", "closed", 4, false); err != nil {
		return err
	}
	d.check(e.PreviewDir("fixture-site", 12) == "", "dlv-0004 closed PR 12; its preview route and namespace are gone")
	d.say("  recorded bodies: %s", whDir)

	// 16. Roles.
	d.step(16, "Roles over the HTTP API")
	srv := api.New(e)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	tokens := map[string]string{}
	for _, u := range [][2]string{{"ana", "maintainer"}, {"raj", "reviewer"}, {"olu", "operator"}, {"vic", "viewer"}} {
		if _, err := e.AddUser(u[0], u[1], nil, "local-admin"); err != nil {
			return err
		}
		tokens[u[0]], _ = e.IssueToken(u[0], "local-admin")
	}
	call := func(user, method, path, body string) int {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tokens[user])
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0
		}
		res.Body.Close()
		return res.StatusCode
	}
	d.check(call("vic", "GET", "/v1/overview", "") == 200 && call("vic", "POST", "/v1/runs", `{"repo":"fixture-site"}`) == 403,
		"vic (viewer) can read the overview but gets 403 submitting a run")
	code := call("ana", "POST", "/v1/runs", `{"repo":"fixture-site","rev":"HEAD"}`)
	d.check(code == 201, fmt.Sprintf("ana (maintainer) submits a run: HTTP %d", code))
	w.RunUntilIdle(ctx)
	var lastRun string
	e.Store.View(func(st *store.State, _ time.Time) error {
		for id := range st.Runs {
			if id > lastRun {
				lastRun = id
			}
		}
		return nil
	})
	req, _ := http.NewRequest("POST", ts.URL+"/v1/releases", strings.NewReader(fmt.Sprintf(`{"run_id":%q}`, lastRun)))
	req.Header.Set("Authorization", "Bearer "+tokens["ana"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	var rel store.Release
	json.NewDecoder(resp.Body).Decode(&rel)
	resp.Body.Close()
	body := fmt.Sprintf(`{"candidate_hash":%q}`, rel.CandidateHash)
	d.check(call("olu", "POST", "/v1/releases/"+rel.ID+"/approve", body) == 403 && call("raj", "POST", "/v1/releases/"+rel.ID+"/deploy", "") == 403,
		"olu (operator) cannot approve and raj (reviewer) cannot deploy")
	a1 := call("raj", "POST", "/v1/releases/"+rel.ID+"/approve", body)
	a2 := call("olu", "POST", "/v1/releases/"+rel.ID+"/deploy", "")
	_, gen := e.StagingDir()
	d.check(a1 == 200 && a2 == 200, fmt.Sprintf("raj approves %s and olu deploys it: staging generation %d", rel.ID, gen))
	e.DisableUser("vic", "local-admin")
	d.check(call("vic", "GET", "/v1/overview", "") == 401, "after vic is disabled the old token is refused (401)")

	// 17. Admission.
	d.step(17, "Admission control")
	e.Cfg.MaxQueuedRuns = 2
	var queued []*store.Run
	var qerr error
	for i := 0; i < 3 && qerr == nil; i++ {
		var r *store.Run
		r, qerr = e.Submit("fixture-site", "HEAD", fmt.Sprintf("manual:burst-%d", i), "developer")
		if qerr == nil {
			queued = append(queued, r)
		}
	}
	d.check(len(queued) == 2 && engine.KindOf(qerr) == engine.Quota, "a third queued run for the same repository is refused with a quota error (HTTP 429, exit 3)")
	for _, r := range queued {
		e.Cancel(r.ID, r.Version, "demo burst", "developer")
	}
	e.Cfg.MaxQueuedRuns = 20

	// 18. Backup and restore.
	d.step(18, "Backup, verify and restore")
	bfile := filepath.Join(outDir, "backup.tar.gz")
	os.Remove(bfile)
	f, err := os.Create(bfile)
	if err != nil {
		return err
	}
	m, err := e.Backup(f)
	f.Close()
	if err != nil {
		return err
	}
	rf, _ := os.Open(bfile)
	_, verr := engine.VerifyBackup(rf)
	rf.Close()
	d.check(verr == nil, fmt.Sprintf("backup of %d files verifies (every referenced artifact present and intact)", len(m.Files)))
	rdir := filepath.Join(outDir, "restored")
	os.RemoveAll(rdir)
	rf, _ = os.Open(bfile)
	_, rerr := engine.Restore(rf, rdir)
	rf.Close()
	ok := false
	if rerr == nil {
		if e2, err := engine.Open(rdir, engine.Config{}); err == nil {
			if env, err := e2.ExportEvidence(run1.ID); err == nil {
				_, err = e.VerifyEvidence(env)
				ok = err == nil
			}
		}
	}
	d.check(ok, "the restored copy re-exports "+run1.ID+"'s evidence, and the original key verifies it")
	plan, _ := e.PlanGC(time.Hour)
	d.say("  garbage collection plan: keep %d blobs, delete %d", plan.Keep, len(plan.Delete))

	// 19. Metrics.
	d.step(19, "Metrics")
	mt, _ := e.Metrics()
	for _, l := range strings.Split(mt, "\n") {
		for _, k := range []string{"cache_hits_total ", "cache_rejected_total ", "webhook_duplicates_total ", "webhook_quarantined_total ", "fencing_rejections_total "} {
			if strings.Contains(l, k) && !strings.HasPrefix(l, "#") {
				d.say("  %s", l)
			}
		}
	}
	d.check(strings.Contains(mt, `pipelineforge_runs{state="SUCCEEDED"}`), "GET /metrics serves Prometheus text")
	_ = site1
	return nil
}
