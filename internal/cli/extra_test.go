package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"pipelineforge/internal/fixtures"
)

// flow sets up a data folder with one trusted repository and a green run.
func flow(t *testing.T) (data, repo, run string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	data = t.TempDir()
	repo = filepath.Join(data, "repos", "fixture-site")
	if _, err := fixtures.CreateRepo(repo); err != nil {
		t.Fatal(err)
	}
	for _, s := range [][]string{{"repo", "add", repo}, {"repo", "trust", "fixture-site"}} {
		if code, out := pf(append([]string{"--data", data}, s...)...); code != 0 {
			t.Fatalf("%v: %d %s", s, code, out)
		}
	}
	code, out := pf("--data", data, "--json", "run", "submit", "fixture-site", "--wait")
	if code != 0 {
		t.Fatalf("submit: %d %s", code, out)
	}
	i := strings.Index(out, `"run_`)
	if i < 0 {
		i = strings.Index(out, "run_")
	}
	run = strings.Trim(strings.Fields(out[i:])[0], `",`)
	return data, repo, run
}

func must(t *testing.T, want int, args ...string) string {
	t.Helper()
	code, out := pf(args...)
	if code != want {
		t.Fatalf("pfctl %s: exit %d, want %d:\n%s", strings.Join(args, " "), code, want, out)
	}
	return out
}

func TestUserCommands(t *testing.T) {
	data := t.TempDir()
	d := []string{"--data", data}
	must(t, 0, append(d, "user", "add", "ana", "--role", "maintainer")...)
	must(t, 2, append(d, "user", "add", "Bad Name", "--role", "viewer")...)
	tok := must(t, 0, append(d, "user", "token", "ana")...)
	if !strings.Contains(tok, "pft_") {
		t.Fatalf("token output: %s", tok)
	}
	secret := tok[strings.Index(tok, "pft_"):]
	secret = strings.Fields(secret)[0]
	if out := must(t, 0, append(d, "user", "list")...); !strings.Contains(out, "ana") || strings.Contains(out, secret) {
		t.Fatalf("list must show users and never tokens: %s", out)
	}
	if out := must(t, 0, append(d, "user", "roles")...); !strings.Contains(out, "reviewer") {
		t.Fatalf("roles: %s", out)
	}
	must(t, 0, append(d, "user", "disable", "ana")...)
	must(t, 2, append(d, "user", "disable", "nobody")...)
}

func TestWebhookAndBackupCommands(t *testing.T) {
	data, repo, run := flow(t)
	d := []string{"--data", data}
	head, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	body := filepath.Join(t.TempDir(), "opened.json")
	os.WriteFile(body, []byte(fmt.Sprintf(`{"action":"opened","number":3,"sequence":1,"repository":{"name":"fixture-site"},"pull_request":{"number":3,"head":{"sha":%q}}}`, strings.TrimSpace(string(head)))), 0o644)
	if out := must(t, 0, append(d, "webhook", "secret")...); !strings.Contains(out, "pfwh_") {
		t.Fatalf("secret: %s", out)
	}
	must(t, 0, append(d, "webhook", "send", body, "--delivery", "c1")...)
	if out := must(t, 0, append(d, "webhook", "send", body, "--delivery", "c1")...); !strings.Contains(out, "duplicate") {
		t.Fatalf("replay: %s", out)
	}
	must(t, 3, append(d, "webhook", "send", body, "--delivery", "c2", "--tamper")...)
	must(t, 0, append(d, "reconcile")...)
	if out := must(t, 0, append(d, "prs")...); !strings.Contains(out, "#3") {
		t.Fatalf("prs: %s", out)
	}
	if out := must(t, 0, append(d, "webhook", "list")...); !strings.Contains(out, "QUARANTINED") {
		t.Fatalf("deliveries: %s", out)
	}
	sb := filepath.Join(t.TempDir(), "sbom.json")
	must(t, 0, append(d, "sbom", run, "--out", sb)...)
	if b, _ := os.ReadFile(sb); !strings.Contains(string(b), "SPDX-2.3") {
		t.Fatal("sbom file is not SPDX")
	}
	must(t, 0, append(d, "cache", "stats")...)
	if out := must(t, 0, append(d, "admin", "metrics")...); !strings.Contains(out, "pipelineforge_runs") {
		t.Fatalf("metrics: %s", out)
	}
	must(t, 0, append(d, "events")...)
	bk := filepath.Join(t.TempDir(), "backup.tar.gz")
	must(t, 0, append(d, "admin", "backup", "--out", bk)...)
	must(t, 0, append(d, "admin", "verify", bk)...)
	restored := filepath.Join(t.TempDir(), "restored")
	must(t, 0, append(d, "admin", "restore", bk, "--to", restored)...)
	if out := must(t, 0, "--data", restored, "run", "list"); !strings.Contains(out, run) {
		t.Fatalf("restored data lacks %s: %s", run, out)
	}
	must(t, 0, append(d, "admin", "gc")...)
	must(t, 5, append(d, "admin", "verify", body)...)
}

func TestBenchMeetsTargets(t *testing.T) {
	out := must(t, 0, "--data", t.TempDir(), "bench", "-n", "3")
	if !strings.Contains(out, "compile") || strings.Contains(out, "FAIL") {
		t.Fatalf("bench: %s", out)
	}
}

func TestHealthcheckWithoutServer(t *testing.T) {
	// Nothing listens on this port, so the check must fail with exit 4.
	must(t, 4, "--data", t.TempDir(), "healthcheck", "--addr", "127.0.0.1:1")
}
