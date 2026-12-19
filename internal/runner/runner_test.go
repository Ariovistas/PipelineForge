package runner

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func snap(t *testing.T) string {
	t.Helper()
	if Supported() != nil {
		t.Skip("the local runner needs Linux or macOS")
	}
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "hello.txt"), []byte("hi\n"), 0o644)
	return d
}

func spec(t *testing.T, argv ...string) Spec {
	return Spec{SnapshotDir: snap(t), WorkRoot: t.TempDir(), Argv: argv, Timeout: 10 * time.Second,
		Env: map[string]string{"PF_JOB": "j"}}
}

func TestOutputAndScrubbedEnv(t *testing.T) {
	os.Setenv("PF_TEST_LEAK", "leaked-value")
	defer os.Unsetenv("PF_TEST_LEAK")
	s := spec(t, "sh", "-c", `env > out/env.txt; cat hello.txt`)
	s.Outputs = map[string]string{"env": "out/env.txt"}
	r := Run(context.Background(), s)
	defer Cleanup(r.Workspace)
	if !r.Success() {
		t.Fatalf("result %+v log %s", r, r.Log)
	}
	b, _ := os.ReadFile(r.Outputs["env"])
	if strings.Contains(string(b), "leaked-value") || !strings.Contains(string(b), "PF_JOB=j") || !strings.Contains(string(b), "CI=true") {
		t.Fatalf("environment not scrubbed:\n%s", b)
	}
	if !strings.Contains(string(r.Log), "hi") {
		t.Fatalf("log %q", r.Log)
	}
}

func TestTimeoutKillsTheJob(t *testing.T) {
	s := spec(t, "sleep", "20")
	s.Timeout = 300 * time.Millisecond
	start := time.Now()
	r := Run(context.Background(), s)
	defer Cleanup(r.Workspace)
	if !r.TimedOut || r.Success() || time.Since(start) > 5*time.Second {
		t.Fatalf("timeout not enforced: %+v", r)
	}
}

func TestSourceIsReadOnly(t *testing.T) {
	if runtime.GOOS != "windows" && os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	r := Run(context.Background(), spec(t, "sh", "-c", `echo x >> hello.txt`))
	defer Cleanup(r.Workspace)
	if r.Success() {
		t.Fatal("job could write to its source snapshot")
	}
}

func TestBadOutputsAreRejected(t *testing.T) {
	s := spec(t, "sh", "-c", `ln -s /etc/passwd out/link.txt`)
	s.Outputs = map[string]string{"link": "out/link.txt"}
	r := Run(context.Background(), s)
	Cleanup(r.Workspace)
	if r.Success() || r.Err == "" {
		t.Fatalf("symlink output accepted: %+v", r)
	}
	s = spec(t, "true")
	s.Outputs = map[string]string{"missing": "out/none.txt"}
	r = Run(context.Background(), s)
	Cleanup(r.Workspace)
	if r.Success() {
		t.Fatal("missing output accepted")
	}
}

func TestArgvMustBeOnSafePath(t *testing.T) {
	r := Run(context.Background(), spec(t, "./evil.sh"))
	Cleanup(r.Workspace)
	if r.Success() || r.Err == "" {
		t.Fatalf("relative command accepted: %+v", r)
	}
}

func TestRedact(t *testing.T) {
	// Fake credentials are built at runtime so the source never holds strings
	// that look like real keys to secret scanners.
	fakeAWS := "AKIA" + "ABCDEFGHIJKLMNOP"
	fakeGH := "ghp" + "_" + "0123456789abcdefghij0123456789abcd"
	in := "API_TOKEN=abc123\nAuthorization: Bearer xyz.abc0123456789abcdef\nkey " + fakeAWS + "\n" + fakeGH + "\nplain line\n"
	out := string(Redact([]byte(in)))
	for _, s := range []string{"abc123", "xyz.abc", fakeAWS, fakeGH[:14]} {
		if strings.Contains(out, s) {
			t.Fatalf("%q survived redaction:\n%s", s, out)
		}
	}
	if !strings.Contains(out, "plain line") {
		t.Fatal("redaction removed ordinary text")
	}
}
