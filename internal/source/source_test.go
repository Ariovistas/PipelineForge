package source

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"pipelineforge/internal/fixtures"
)

func repo(t *testing.T) (string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := filepath.Join(t.TempDir(), "r")
	c, err := fixtures.CreateRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, c
}

func TestSnapshotIsDeterministic(t *testing.T) {
	dir, c := repo(t)
	a, err := Snapshot(dir, c, filepath.Join(t.TempDir(), "a"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Snapshot(dir, c, filepath.Join(t.TempDir(), "b"))
	if err != nil {
		t.Fatal(err)
	}
	if a.SourceDigest != b.SourceDigest || a.PipelineDigest == "" || len(a.Pipeline) == 0 {
		t.Fatalf("snapshots differ: %+v %+v", a, b)
	}
}

func TestMissingRevisionDoesNotFallBack(t *testing.T) {
	dir, _ := repo(t)
	if _, err := ResolveCommit(dir, "no-such-branch"); err == nil {
		t.Fatal("missing revision resolved")
	}
	if _, err := ResolveCommit(dir, "--upload-pack=evil"); err == nil {
		t.Fatal("option-like revision accepted")
	}
}

func TestSymlinksAreRejected(t *testing.T) {
	dir, _ := repo(t)
	os.Symlink("/etc/passwd", filepath.Join(dir, "app", "leak"))
	c, err := fixtures.CommitAll(dir, 1, "add symlink")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Snapshot(dir, c, filepath.Join(t.TempDir(), "s")); err == nil {
		t.Fatal("snapshot with a symlink was accepted")
	}
}

func TestCheckInside(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "ok"), 0o755)
	if _, err := CheckInside(root, filepath.Join(root, "ok")); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckInside(root, filepath.Join(root, "..", "x")); err == nil {
		t.Fatal("path outside root accepted")
	}
	link := filepath.Join(root, "link")
	os.Symlink(t.TempDir(), link)
	if _, err := CheckInside(root, link); err == nil {
		t.Fatal("symlink escaping root accepted")
	}
}
