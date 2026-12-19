package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"pipelineforge/internal/fixtures"
)

func pf(args ...string) (int, string) {
	var out bytes.Buffer
	code := Main(args, &out, &out)
	return code, out.String()
}

func TestDemoPassesEveryCheck(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	data := filepath.Join(t.TempDir(), "demo")
	code, out := pf("--data", data, "demo")
	if code != 0 || !strings.Contains(out, "39 of 39 checks passed") || strings.Contains(out, "[FAIL]") {
		t.Fatalf("demo exit %d:\n%s", code, out)
	}
	// Running it again on its own folder starts clean.
	if code, out := pf("--data", data, "demo"); code != 0 {
		t.Fatalf("second demo exit %d:\n%s", code, out)
	}
}

func TestDemoRefusesForeignFolder(t *testing.T) {
	data := t.TempDir()
	os.WriteFile(filepath.Join(data, "keep-me.txt"), []byte("x"), 0o600)
	if code, _ := pf("--data", data, "demo"); code != 2 {
		t.Fatalf("want exit 2, got %d", code)
	}
	if _, err := os.Stat(filepath.Join(data, "keep-me.txt")); err != nil {
		t.Fatal("demo deleted a folder it did not create")
	}
}

func TestValidateExitCodes(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.yml")
	bad := filepath.Join(dir, "bad.yml")
	os.WriteFile(good, []byte(fixtures.File(".pipelineforge/pipeline.yml")), 0o644)
	os.WriteFile(bad, []byte(fixtures.UnsafePipeline()), 0o644)
	if code, out := pf("--data", t.TempDir(), "pipeline", "validate", good); code != 0 || !strings.Contains(out, "lint") {
		t.Fatalf("good pipeline: %d %s", code, out)
	}
	if code, out := pf("--data", t.TempDir(), "pipeline", "validate", bad); code != 2 || !strings.Contains(out, "unpinned_image") {
		t.Fatalf("bad pipeline: %d %s", code, out)
	}
	if code, _ := pf("no-such-command"); code != 2 {
		t.Fatalf("unknown command: %d", code)
	}
}

func TestCLIFlow(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	data := t.TempDir()
	repo := filepath.Join(data, "repos", "fixture-site")
	if _, err := fixtures.CreateRepo(repo); err != nil {
		t.Fatal(err)
	}
	steps := [][]string{
		{"repo", "add", repo},
		{"repo", "trust", "fixture-site"},
		{"run", "submit", "fixture-site", "--wait"},
		{"run", "list"},
	}
	for _, s := range steps {
		if code, out := pf(append([]string{"--data", data}, s...)...); code != 0 {
			t.Fatalf("%v exit %d:\n%s", s, code, out)
		}
	}
	code, out := pf("--data", data, "--json", "run", "list")
	if code != 0 || !strings.Contains(out, "SUCCEEDED") {
		t.Fatalf("run list: %d %s", code, out)
	}
}
