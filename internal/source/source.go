// Package source registers local Git repositories and takes immutable
// snapshots of exact commits.
//
// Git runs with hooks disabled, no system config and no prompts. A
// snapshot refuses symlinks, submodules, special files, path tricks and
// oversized trees, and records a SHA-256 manifest sorted by path.
package source

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Limits for one snapshot.
const (
	MaxFiles     = 2000
	MaxFileBytes = 8 << 20
	MaxTreeBytes = 64 << 20
)

// PipelinePath is where a repository keeps its pipeline.
const PipelinePath = ".pipelineforge/pipeline.yml"

var (
	// ErrOutsideRoot means a path is not inside the approved root.
	ErrOutsideRoot = errors.New("path is outside the approved repository root")
	commitRe       = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	revRe          = regexp.MustCompile(`^[A-Za-z0-9._/@^~-]{1,200}$`)
)

// Git runs git safely in a repository.
func Git(repo string, stdin io.Reader, args ...string) ([]byte, error) {
	full := append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "protocol.allow=never", "-c", "core.fsmonitor=false", "-C", repo}, args...)
	cmd := exec.Command("git", full...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	cmd.Stdin = stdin
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("git %s: %s", args[0], msg)
	}
	return out.Bytes(), nil
}

// CheckInside resolves p and checks it is inside root.
func CheckInside(root, p string) (string, error) {
	r, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("approved root: %w", err)
	}
	r, _ = filepath.Abs(r)
	a, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	a, err = filepath.EvalSymlinks(a)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(r, a)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", ErrOutsideRoot
	}
	return a, nil
}

// IsRepo reports whether p is the top of a Git work tree.
func IsRepo(p string) error {
	out, err := Git(p, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("not a Git repository: %w", err)
	}
	top, _ := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	want, _ := filepath.EvalSymlinks(p)
	if top != want {
		return fmt.Errorf("%s is inside a repository but not its top folder", p)
	}
	return nil
}

// Result describes a snapshot written to disk.
type Result struct {
	Commit         string
	Tree           string
	CommitTime     int64
	SourceDigest   string
	PipelineDigest string
	Pipeline       []byte
	Files          int
	Bytes          int64
}

type entry struct {
	mode, typ, sha, path string
	size                 int64
}

// ResolveCommit turns a revision into an exact commit ID. A missing
// revision is an error, never a fallback to HEAD.
func ResolveCommit(repo, rev string) (string, error) {
	if !revRe.MatchString(rev) || strings.HasPrefix(rev, "-") {
		return "", fmt.Errorf("revision %q is not allowed", rev)
	}
	out, err := Git(repo, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("BLOCKED_SOURCE: revision %q does not name a commit", rev)
	}
	c := strings.TrimSpace(string(out))
	if !commitRe.MatchString(c) {
		return "", fmt.Errorf("BLOCKED_SOURCE: unexpected commit ID %q", c)
	}
	return c, nil
}

// Snapshot copies the tree of commit into dst (which must not exist).
func Snapshot(repo, commit, dst string) (*Result, error) {
	if !commitRe.MatchString(commit) {
		return nil, fmt.Errorf("snapshot needs an exact commit ID")
	}
	treeOut, err := Git(repo, nil, "rev-parse", commit+"^{tree}")
	if err != nil {
		return nil, err
	}
	timeOut, err := Git(repo, nil, "show", "-s", "--format=%ct", commit)
	if err != nil {
		return nil, err
	}
	ct, _ := strconv.ParseInt(strings.TrimSpace(string(timeOut)), 10, 64)
	ls, err := Git(repo, nil, "ls-tree", "-r", "-l", "-z", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	var entries []entry
	var total int64
	seen := map[string]string{}
	for _, rec := range bytes.Split(ls, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		meta, p, ok := strings.Cut(string(rec), "\t")
		if !ok {
			return nil, fmt.Errorf("unexpected tree listing")
		}
		f := strings.Fields(meta)
		if len(f) != 4 {
			return nil, fmt.Errorf("unexpected tree listing for %q", p)
		}
		e := entry{mode: f[0], typ: f[1], sha: f[2], path: p}
		switch {
		case e.mode == "120000":
			return nil, fmt.Errorf("rejected: %s is a symbolic link", p)
		case e.mode == "160000" || e.typ == "commit":
			return nil, fmt.Errorf("rejected: %s is a submodule (not supported in v1)", p)
		case e.mode != "100644" && e.mode != "100755":
			return nil, fmt.Errorf("rejected: %s has unsupported mode %s", p, e.mode)
		}
		if err := checkPath(p); err != nil {
			return nil, err
		}
		fold := strings.ToLower(p)
		if prev, dup := seen[fold]; dup {
			return nil, fmt.Errorf("rejected: %s and %s collide on case-insensitive file systems", prev, p)
		}
		seen[fold] = p
		e.size, _ = strconv.ParseInt(f[3], 10, 64)
		if e.size > MaxFileBytes {
			return nil, fmt.Errorf("rejected: %s is %d bytes (limit %d)", p, e.size, MaxFileBytes)
		}
		total += e.size
		entries = append(entries, e)
	}
	if len(entries) > MaxFiles {
		return nil, fmt.Errorf("rejected: %d files (limit %d)", len(entries), MaxFiles)
	}
	if total > MaxTreeBytes {
		return nil, fmt.Errorf("rejected: %d bytes (limit %d)", total, MaxTreeBytes)
	}
	sort.Slice(entries, func(a, b int) bool { return entries[a].path < entries[b].path })

	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dst), ".snap-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	// Stream blobs through one cat-file process.
	var req bytes.Buffer
	for _, e := range entries {
		req.WriteString(e.sha + "\n")
	}
	blobs, err := Git(repo, &req, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	r := bufio.NewReader(bytes.NewReader(blobs))
	var manifest strings.Builder
	res := &Result{Commit: commit, Tree: strings.TrimSpace(string(treeOut)), CommitTime: ct, Files: len(entries), Bytes: total}
	for _, e := range entries {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("reading blobs: %w", err)
		}
		hf := strings.Fields(hdr)
		if len(hf) != 3 || hf[0] != e.sha || hf[1] != "blob" {
			return nil, fmt.Errorf("unexpected blob header for %s", e.path)
		}
		n, _ := strconv.ParseInt(hf[2], 10, 64)
		if n != e.size {
			return nil, fmt.Errorf("size mismatch for %s", e.path)
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, err
		}
		if _, err := r.ReadByte(); err != nil {
			return nil, err
		}
		target := filepath.Join(tmp, filepath.FromSlash(e.path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return nil, err
		}
		perm := os.FileMode(0o644)
		if e.mode == "100755" {
			perm = 0o755
		}
		if err := os.WriteFile(target, data, perm); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		fmt.Fprintf(&manifest, "%s %s %s\n", hex.EncodeToString(sum[:]), e.mode, e.path)
		if e.path == PipelinePath {
			res.Pipeline = data
			res.PipelineDigest = "sha256:" + hex.EncodeToString(sum[:])
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, ".pf-manifest"), []byte(manifest.String()), 0o444); err != nil {
		return nil, err
	}
	ms := sha256.Sum256([]byte(manifest.String()))
	res.SourceDigest = "sha256:" + hex.EncodeToString(ms[:])
	if res.Pipeline == nil {
		return nil, fmt.Errorf("BLOCKED_SOURCE: commit has no %s", PipelinePath)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return nil, err
	}
	return res, nil
}

func checkPath(p string) error {
	switch {
	case p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.ContainsAny(p, "\x00:"):
		return fmt.Errorf("rejected: unsafe path %q", p)
	case path.Clean(p) != p:
		return fmt.Errorf("rejected: path %q is not clean", p)
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." || part == "." || part == ".git" || part == ".pf-manifest" {
			return fmt.Errorf("rejected: unsafe path %q", p)
		}
	}
	return nil
}

// ReadManifest returns the manifest stored with a snapshot.
func ReadManifest(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, ".pf-manifest"))
	return string(b), err
}
