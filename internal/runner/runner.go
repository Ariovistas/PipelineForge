// Package runner executes one job attempt in a fresh, disposable workspace.
//
// Local stand-in: the full plan runs each attempt in a disposable Linux VM.
// This runner uses a fresh temporary workspace and a child process group on
// the host instead. It gives each attempt a read-only copy of the snapshot,
// a scrubbed environment (no host variables, no credentials), a hard
// timeout, log size limits with redaction and strict output collection. It
// is not an isolation boundary; only run trusted fixture code with it.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// MaxLogBytes bounds the stored log of one attempt.
const MaxLogBytes = 1 << 20

// Input is a predecessor artifact made available read-only under in/.
type Input struct {
	Job, Name, Src string
}

// Spec describes one attempt.
type Spec struct {
	SnapshotDir string
	WorkRoot    string
	Argv        []string
	Timeout     time.Duration
	Outputs     map[string]string // name -> relative path under out/
	Inputs      []Input
	Env         map[string]string // PF_* values only
	// LogSink, when set, receives raw output as it is produced (for live,
	// redacted log streaming). It must be safe for concurrent writes.
	LogSink io.Writer
}

// Result of one attempt.
type Result struct {
	ExitCode  int
	TimedOut  bool
	Canceled  bool
	Log       []byte
	Truncated bool
	Outputs   map[string]string // name -> absolute path of the staged file
	Err       string            // infrastructure or output error
	Workspace string
}

// Success reports whether the job ran and produced every output.
func (r *Result) Success() bool { return r.ExitCode == 0 && !r.TimedOut && !r.Canceled && r.Err == "" }

var safePath = "/usr/local/bin:/usr/bin:/bin"

// Run executes spec. ctx cancellation kills the process group.
func Run(ctx context.Context, spec Spec) *Result {
	res := &Result{ExitCode: -1}
	ws, err := os.MkdirTemp(spec.WorkRoot, "attempt-*")
	if err != nil {
		res.Err = "workspace: " + err.Error()
		return res
	}
	res.Workspace = ws
	src := filepath.Join(ws, "src")
	if err := copyTree(spec.SnapshotDir, src); err != nil {
		res.Err = "workspace: " + err.Error()
		return res
	}
	for _, in := range spec.Inputs {
		d := filepath.Join(src, "in", in.Job)
		os.MkdirAll(d, 0o755)
		if err := copyFile(in.Src, filepath.Join(d, in.Name), 0o444); err != nil {
			res.Err = "input " + in.Job + "/" + in.Name + ": " + err.Error()
			return res
		}
	}
	// Source is read-only; only out/, home and tmp are writable.
	if err := readOnly(src); err != nil {
		res.Err = "workspace: " + err.Error()
		return res
	}
	for _, d := range []string{filepath.Join(src, "out"), filepath.Join(ws, "home"), filepath.Join(ws, "tmp")} {
		os.Chmod(filepath.Dir(d), 0o755)
		if err := os.MkdirAll(d, 0o755); err != nil {
			res.Err = "workspace: " + err.Error()
			return res
		}
	}
	os.Chmod(src, 0o555)

	bin, err := lookPath(spec.Argv[0])
	if err != nil {
		res.Err = err.Error()
		return res
	}
	tctx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()
	cmd := exec.Command(bin, spec.Argv[1:]...)
	cmd.Dir = src
	env := []string{"PATH=" + safePath, "HOME=" + filepath.Join(ws, "home"), "TMPDIR=" + filepath.Join(ws, "tmp"), "LANG=C", "LC_ALL=C", "TZ=UTC", "CI=true"}
	for k, v := range spec.Env {
		if strings.HasPrefix(k, "PF_") || k == "SOURCE_DATE_EPOCH" {
			env = append(env, k+"="+v)
		}
	}
	cmd.Env = env
	logw := &capWriter{max: MaxLogBytes}
	var sink io.Writer = logw
	if spec.LogSink != nil {
		sink = io.MultiWriter(logw, spec.LogSink)
	}
	cmd.Stdout, cmd.Stderr = sink, sink
	setGroup(cmd)
	if err := cmd.Start(); err != nil {
		res.Err = "start: " + err.Error()
		return res
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-tctx.Done():
		killGroup(cmd)
		waitErr = <-done
		if errors.Is(tctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			res.TimedOut = true
		} else {
			res.Canceled = true
		}
	}
	killGroup(cmd) // nothing may outlive the attempt
	res.Log = Redact(logw.buf.Bytes())
	res.Truncated = logw.truncated
	var ee *exec.ExitError
	switch {
	case waitErr == nil:
		res.ExitCode = 0
	case errors.As(waitErr, &ee):
		res.ExitCode = ee.ExitCode()
	default:
		res.Err = waitErr.Error()
	}
	if res.TimedOut || res.Canceled || res.ExitCode != 0 {
		return res
	}
	res.Outputs = map[string]string{}
	outRoot := filepath.Join(src, "out")
	for name, rel := range spec.Outputs {
		p := filepath.Join(src, filepath.FromSlash(rel))
		if r, err := filepath.Rel(outRoot, p); err != nil || strings.HasPrefix(r, "..") {
			res.Err = fmt.Sprintf("output %s: path escapes out/", name)
			return res
		}
		// Refuse a symlink anywhere along the path.
		cur := outRoot
		for _, part := range strings.Split(strings.TrimPrefix(filepath.ToSlash(rel), "out/"), "/") {
			cur = filepath.Join(cur, part)
			st, err := os.Lstat(cur)
			if err != nil {
				res.Err = fmt.Sprintf("output %s: declared file %s was not produced", name, rel)
				return res
			}
			if st.Mode()&fs.ModeSymlink != 0 {
				res.Err = fmt.Sprintf("output %s: %s is a symbolic link", name, rel)
				return res
			}
		}
		st, _ := os.Lstat(p)
		if !st.Mode().IsRegular() {
			res.Err = fmt.Sprintf("output %s: %s is not a regular file", name, rel)
			return res
		}
		res.Outputs[name] = p
	}
	return res
}

// Cleanup removes an attempt workspace.
func Cleanup(ws string) error {
	if ws == "" {
		return nil
	}
	filepath.WalkDir(ws, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(p, 0o755)
		}
		return nil
	})
	return os.RemoveAll(ws)
}

func lookPath(name string) (string, error) {
	if strings.Contains(name, "/") {
		return "", fmt.Errorf("argv[0] %q must be a program name found on the runner PATH, not a path", name)
	}
	for _, d := range strings.Split(safePath, ":") {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("program %q is not available on this runner", name)
}

type capWriter struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	room := w.max - w.buf.Len()
	if room <= 0 {
		w.truncated = true
		return len(p), nil
	}
	if len(p) > room {
		w.buf.Write(p[:room])
		w.truncated = true
		return len(p), nil
	}
	return w.buf.Write(p)
}

var redactions = []struct {
	re  *regexp.Regexp
	rep string
}{
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`), "[REDACTED PRIVATE KEY]"},
	{regexp.MustCompile(`(?i)\b([A-Z0-9_]*(?:TOKEN|SECRET|PASSWORD|PASSWD|API_?KEY|ACCESS_?KEY)[A-Z0-9_]*)(\s*[=:]\s*)("[^"]*"|'[^']*'|\S+)`), "$1$2[REDACTED]"},
	{regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), "[REDACTED]"},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}\b`), "[REDACTED]"},
	{regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{16,}`), "Bearer [REDACTED]"},
}

// Redact removes likely secrets from log text.
func Redact(b []byte) []byte {
	for _, r := range redactions {
		b = r.re.ReplaceAll(b, []byte(r.rep))
	}
	return b
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		t := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(t, 0o755)
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			return copyFile(p, t, info.Mode().Perm()|0o200)
		default:
			return fmt.Errorf("snapshot contains a non-regular file: %s", rel)
		}
	})
}

func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func readOnly(root string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil // directories are locked after out/ exists
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.Chmod(p, info.Mode().Perm()&^0o222)
	})
}
