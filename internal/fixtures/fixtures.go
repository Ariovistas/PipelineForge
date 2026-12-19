// Package fixtures holds the synthetic demo repository and the revisions
// the demo commits to it. Everything here is made-up sample content.
package fixtures

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

//go:embed all:files
var files embed.FS

// Write copies the fixture repository files into dir.
func Write(dir string) error {
	return fs.WalkDir(files, "files", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p, "files"), "/")
		t := filepath.Join(dir, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(t, 0o755)
		}
		b, err := files.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(t, b, 0o644)
	})
}

// File returns one fixture file's content.
func File(rel string) string {
	b, err := files.ReadFile("files/" + rel)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// UnsafePipeline is a pipeline change the compiler must deny.
func UnsafePipeline() string {
	p := File(".pipelineforge/pipeline.yml")
	p = strings.Replace(p, "    argv: [\"sh\", \"scripts/lint.sh\"]\n", "    argv: [\"sh\", \"scripts/lint.sh\"]\n    privileged: true\n", 1)
	p = strings.Replace(p, "path: out/junit.xml", "path: ../../home/.ssh/id_rsa", 1)
	i := strings.LastIndex(p, "registry.local/pf/toolchain@sha256:")
	return p[:i] + "registry.local/pf/toolchain:latest\n" + p[strings.Index(p[i:], "\n")+i+1:]
}

// Git runs git in dir with a fixed identity and a fixed date, so demo
// commit IDs (and therefore artifact digests) are reproducible.
func Git(dir string, step int, args ...string) (string, error) {
	date := fmt.Sprintf("2026-12-01T%02d:00:00Z", 9+step)
	cmd := exec.Command("git", append([]string{"-c", "user.name=PipelineForge Demo", "-c", "user.email=demo@pipelineforge.invalid",
		"-c", "init.defaultBranch=main", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull, "-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// CreateRepo writes the fixture and makes its first commit.
func CreateRepo(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := Write(dir); err != nil {
		return "", err
	}
	if _, err := Git(dir, 0, "init", "-q"); err != nil {
		return "", err
	}
	return CommitAll(dir, 0, "Initial fixture site")
}

// CommitAll commits every change and returns the commit ID.
func CommitAll(dir string, step int, msg string) (string, error) {
	if _, err := Git(dir, step, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := Git(dir, step, "commit", "-q", "-m", msg); err != nil {
		return "", err
	}
	return Git(dir, step, "rev-parse", "HEAD")
}
