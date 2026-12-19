package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pipelineforge/internal/engine"
	"pipelineforge/internal/fixtures"
	"pipelineforge/internal/store"
)

func call(t *testing.T, method, url, tok, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var m map[string]any
	b, _ := io.ReadAll(res.Body)
	json.Unmarshal(b, &m)
	if m == nil {
		m = map[string]any{"_raw": string(b)}
	}
	return res.StatusCode, m
}

func tokenFor(t *testing.T, s *Server, name, role string) string {
	t.Helper()
	if _, err := s.E.AddUser(name, role, nil, "test"); err != nil {
		t.Fatal(err)
	}
	tok, err := s.E.IssueToken(name, "test")
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestHealthAndReady(t *testing.T) {
	_, ts, _ := setup(t)
	for _, p := range []string{"/healthz", "/readyz"} {
		if code, _ := call(t, "GET", ts.URL+p, "", ""); code != 200 {
			t.Errorf("%s: %d", p, code)
		}
	}
}

func TestRoleEnforcementOverHTTP(t *testing.T) {
	s, ts, run := setup(t)
	view := tokenFor(t, s, "vic", "viewer")
	maint := tokenFor(t, s, "ana", "maintainer")
	rev := tokenFor(t, s, "raj", "reviewer")
	op := tokenFor(t, s, "olu", "operator")

	if code, me := call(t, "GET", ts.URL+"/v1/me", view, ""); code != 200 || me["principal"].(map[string]any)["role"] != "viewer" {
		t.Fatalf("me: %d %v", code, me)
	}
	if code, _ := call(t, "POST", ts.URL+"/v1/runs", view, `{"repo":"fixture-site"}`); code != 403 {
		t.Fatalf("viewer submit: %d", code)
	}
	if code, _ := call(t, "GET", ts.URL+"/v1/admin/users", maint, ""); code != 403 {
		t.Fatalf("maintainer list users: %d", code)
	}
	// Propose (maintainer) -> approve (reviewer) -> deploy (operator).
	code, rel := call(t, "POST", ts.URL+"/v1/releases", maint, fmt.Sprintf(`{"run_id":%q,"artifact":"site"}`, run))
	if code != 201 {
		t.Fatalf("propose: %d %v", code, rel)
	}
	id, hash := rel["id"].(string), rel["candidate_hash"].(string)
	if code, _ := call(t, "POST", ts.URL+"/v1/releases/"+id+"/approve", op, fmt.Sprintf(`{"candidate_hash":%q}`, hash)); code != 403 {
		t.Fatalf("operator approve: %d", code)
	}
	if code, _ := call(t, "POST", ts.URL+"/v1/releases/"+id+"/deploy", rev, `{}`); code != 403 {
		t.Fatalf("reviewer deploy: %d", code)
	}
	if code, b := call(t, "POST", ts.URL+"/v1/releases/"+id+"/approve", rev, `{"candidate_hash":"sha256:00"}`); code != 409 {
		t.Fatalf("approve with wrong hash: %d %v", code, b)
	}
	if code, b := call(t, "POST", ts.URL+"/v1/releases/"+id+"/approve", rev, fmt.Sprintf(`{"candidate_hash":%q}`, hash)); code != 200 {
		t.Fatalf("approve: %d %v", code, b)
	}
	if code, b := call(t, "POST", ts.URL+"/v1/releases/"+id+"/deploy", op, `{}`); code != 200 {
		t.Fatalf("deploy: %d %v", code, b)
	}
	if code, st := call(t, "GET", ts.URL+"/v1/staging", view, ""); code != 200 || fmt.Sprint(st["generation"]) != "1" {
		t.Fatalf("staging: %d %v", code, st)
	}
	// Disabling a user takes effect on the next request.
	s.E.DisableUser("vic", "test")
	if code, _ := call(t, "GET", ts.URL+"/v1/overview", view, ""); code != 401 {
		t.Fatalf("disabled user: %d", code)
	}
}

func TestRepoScopedMaintainer(t *testing.T) {
	s, ts, run := setup(t)
	other := filepath.Join(s.E.ApprovedRoot, "other-site")
	if _, err := fixtures.CreateRepo(other); err != nil {
		t.Fatal(err)
	}
	if _, err := s.E.RegisterRepo(other, "", "m"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.E.AddUser("scoped", "maintainer", []string{"other-site"}, "test"); err != nil {
		t.Fatal(err)
	}
	tok, _ := s.E.IssueToken("scoped", "test")
	if code, _ := call(t, "POST", ts.URL+"/v1/runs", tok, `{"repo":"fixture-site"}`); code != 403 {
		t.Fatalf("submit outside grant: %d", code)
	}
	if code, _ := call(t, "POST", ts.URL+"/v1/runs/"+run+"/rerun", tok, `{}`); code != 403 {
		t.Fatalf("rerun outside grant: %d", code)
	}
}

func TestAdminUsersOverHTTP(t *testing.T) {
	s, ts, _ := setup(t)
	code, b := call(t, "POST", ts.URL+"/v1/admin/users", s.Token, `{"name":"ana","role":"reviewer"}`)
	if code != 201 && code != 200 {
		t.Fatalf("add: %d %v", code, b)
	}
	code, b = call(t, "POST", ts.URL+"/v1/admin/users/ana/token", s.Token, `{}`)
	tok, _ := b["token"].(string)
	if code != 200 || !strings.HasPrefix(tok, "pft_") {
		t.Fatalf("token: %d %v", code, b)
	}
	code, list := call(t, "GET", ts.URL+"/v1/admin/users", s.Token, "")
	raw, _ := json.Marshal(list)
	if code != 200 || strings.Contains(string(raw), tok) || strings.Contains(string(raw), "token_hash") {
		t.Fatalf("user list leaks secrets: %s", raw)
	}
	if code, _ := call(t, "GET", ts.URL+"/v1/admin/roles", tok, ""); code != 200 {
		t.Fatalf("roles: %d", code)
	}
}

func TestWebhookEndpoint(t *testing.T) {
	s, ts, _ := setup(t)
	var head string
	s.E.Store.View(func(st *store.State, _ time.Time) error {
		for _, r := range st.Runs {
			head = st.Snapshots[r.SnapshotID].Commit
		}
		return nil
	})
	body := fmt.Sprintf(`{"action":"opened","number":9,"sequence":1,"repository":{"name":"fixture-site"},"pull_request":{"number":9,"head":{"sha":%q}}}`, head)
	send := func(id, sig, b string) int {
		req, _ := http.NewRequest("POST", ts.URL+"/v1/webhooks", strings.NewReader(b))
		req.Header.Set("X-GitHub-Event", "pull_request")
		req.Header.Set("X-GitHub-Delivery", id)
		req.Header.Set("X-Hub-Signature-256", sig)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	good := engine.SignWebhook(s.E.Cfg.WebhookSecret, []byte(body))
	if c := send("w1", good, body); c != 202 && c != 200 {
		t.Fatalf("signed delivery: %d", c)
	}
	if c := send("w1", good, body); c != 200 && c != 202 {
		t.Fatalf("replay: %d", c)
	}
	var runs int
	s.E.Store.View(func(st *store.State, _ time.Time) error { runs = len(st.Runs); return nil })
	if runs != 2 {
		t.Fatalf("one PR delivery, replayed, should add exactly one run: %d", runs)
	}
	if c := send("w2", good, body+" "); c != 403 {
		t.Fatalf("tampered: %d", c)
	}
	if c := send("w3", "sha256:nope", body); c != 403 {
		t.Fatalf("bad signature: %d", c)
	}
	code, d := call(t, "GET", ts.URL+"/v1/deliveries", s.Token, "")
	if code != 200 {
		t.Fatalf("deliveries: %d %v", code, d)
	}
	code, prs := call(t, "GET", ts.URL+"/v1/pull-requests", s.Token, "")
	raw, _ := json.Marshal(prs)
	if code != 200 || !strings.Contains(string(raw), "open") {
		t.Fatalf("pull requests: %d %s", code, raw)
	}
}

func TestValidateEndpoint(t *testing.T) {
	s, ts, _ := setup(t)
	good := fixtures.File(".pipelineforge/pipeline.yml")
	if code, b := call(t, "POST", ts.URL+"/v1/pipelines/validate", s.Token, good); code != 200 || b["valid"] != true {
		t.Fatalf("good pipeline: %d %v", code, b)
	}
	code, b := call(t, "POST", ts.URL+"/v1/pipelines/validate", s.Token, fixtures.UnsafePipeline())
	raw, _ := json.Marshal(b)
	if code != 422 || b["valid"] != false || !strings.Contains(string(raw), "unpinned_image") {
		t.Fatalf("bad pipeline: %d %s", code, raw)
	}
}

func TestLogStreamResumes(t *testing.T) {
	s, ts, run := setup(t)
	_, detail := call(t, "GET", ts.URL+"/v1/runs/"+run, s.Token, "")
	atts := detail["attempts"].([]any)
	var att string
	for _, a := range atts {
		m := a.(map[string]any)
		if m["task_key"] == run+"/lint" || strings.HasSuffix(fmt.Sprint(m["task_key"]), "/lint") {
			att = m["id"].(string)
		}
	}
	if att == "" {
		t.Fatalf("no lint attempt in %v", atts)
	}
	read := func(lastID string) []string {
		req, _ := http.NewRequest("GET", ts.URL+"/v1/attempts/"+att+"/log-stream?token="+s.Token, nil)
		if lastID != "" {
			req.Header.Set("Last-Event-ID", lastID)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
			t.Fatalf("content type %q", ct)
		}
		var ids []string
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "id: ") {
				ids = append(ids, strings.TrimPrefix(sc.Text(), "id: "))
			}
			if sc.Text() == "event: end" {
				break
			}
		}
		return ids
	}
	all := read("")
	if len(all) < 2 {
		t.Fatalf("records %v", all)
	}
	rest := read(all[0])
	if len(rest) != len(all)-1 || rest[0] != all[1] {
		t.Fatalf("resume after %s gave %v (all %v)", all[0], rest, all)
	}
	// A token in the query string is accepted only on GET.
	req, _ := http.NewRequest("POST", ts.URL+"/v1/runs?token="+s.Token, bytes.NewBufferString(`{}`))
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != 401 {
		t.Fatalf("query token on POST: %d", res.StatusCode)
	}
}

func TestMetricsAndListings(t *testing.T) {
	s, ts, run := setup(t)
	res := get(t, ts.URL+"/metrics", s.Token)
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || !strings.Contains(string(b), "pipelineforge_runs") || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("metrics: %d %s", res.StatusCode, b)
	}
	for _, p := range []string{"/v1/overview", "/v1/repos", "/v1/runs", "/v1/releases", "/v1/previews", "/v1/events", "/v1/admin/cache", "/v1/admin/gc-plan", "/v1/runs/" + run + "/sbom", "/v1/evidence/" + run} {
		if code, b := call(t, "GET", ts.URL+p, s.Token, ""); code != 200 {
			t.Errorf("%s: %d %v", p, code, b)
		}
	}
}
