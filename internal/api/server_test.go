package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pipelineforge/internal/engine"
	"pipelineforge/internal/fixtures"
)

func setup(t *testing.T) (*Server, *httptest.Server, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	e, err := engine.Open(t.TempDir(), engine.Config{})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.ApprovedRoot, "fixture-site")
	fixtures.CreateRepo(dir)
	e.RegisterRepo(dir, "", "m")
	e.TrustRepo("fixture-site", "m")
	r, err := e.Submit("fixture-site", "HEAD", "", "dev")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := (&engine.Worker{E: e, RunnerID: "t"}).RunUntilIdle(ctx); err != nil {
		t.Fatal(err)
	}
	s := New(e)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return s, ts, r.ID
}

func get(t *testing.T, url, tok string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestTokenIsRequired(t *testing.T) {
	s, ts, run := setup(t)
	for _, p := range []string{"/v1/overview", "/v1/runs/" + run, "/v1/evidence/" + run, "/staging/"} {
		if res := get(t, ts.URL+p, ""); res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s without token: %d", p, res.StatusCode)
		}
		if res := get(t, ts.URL+p, "wrong"); res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s wrong token: %d", p, res.StatusCode)
		}
	}
	if res := get(t, ts.URL+"/v1/overview", s.Token); res.StatusCode != 200 {
		t.Fatalf("overview with token: %d", res.StatusCode)
	}
	// The static page itself carries no data and needs no token.
	if res := get(t, ts.URL+"/", ""); res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatalf("index: %d %q", res.StatusCode, res.Header.Get("Content-Security-Policy"))
	}
}

func TestEmptyTokenNeverAuthenticates(t *testing.T) {
	_, ts, _ := setup(t)
	s := &Server{}
	h := httptest.NewServer(s.Handler())
	defer h.Close()
	if res := get(t, h.URL+"/v1/overview", ""); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("empty server token let a request in: %d", res.StatusCode)
	}
	_ = ts
}

func TestRunDetailAndProblems(t *testing.T) {
	s, ts, run := setup(t)
	res := get(t, ts.URL+"/v1/runs/"+run, s.Token)
	var body map[string]any
	json.NewDecoder(res.Body).Decode(&body)
	if res.StatusCode != 200 || body["run"] == nil {
		t.Fatalf("run detail: %d %v", res.StatusCode, body)
	}
	res = get(t, ts.URL+"/v1/runs/run_nope", s.Token)
	var p map[string]any
	json.NewDecoder(res.Body).Decode(&p)
	if res.StatusCode != 404 || p["code"] != "not_found" || p["correlation_id"] == "" {
		t.Fatalf("problem: %d %v", res.StatusCode, p)
	}
}

func TestCancelNeedsExpectedVersion(t *testing.T) {
	s, ts, run := setup(t)
	req, _ := http.NewRequest("POST", ts.URL+"/v1/runs/"+run+"/cancel", bytes.NewBufferString(`{}`))
	req.Header.Set("Authorization", "Bearer "+s.Token)
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != 400 {
		t.Fatalf("cancel without version: %d", res.StatusCode)
	}
}

func TestLoopbackOnly(t *testing.T) {
	err := ListenAndServe(context.Background(), nil, "0.0.0.0:0", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback bind: %v", err)
	}
}
