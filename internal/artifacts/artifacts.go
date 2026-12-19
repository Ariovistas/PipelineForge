// Package artifacts is the trusted, content-addressed artifact store.
//
// Publication streams bytes to a temporary file, enforces a size limit,
// computes SHA-256, fsyncs and only then renames the file into place under
// its digest. Metadata is recorded by the caller after Publish returns, so
// committed metadata never points at missing or unverified bytes.
package artifacts

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// MaxSize is the per-file limit for the local profile.
const MaxSize = 64 << 20

// ErrCorrupt means stored bytes no longer match their digest.
var ErrCorrupt = errors.New("stored artifact does not match its digest")

// Store is a directory of blobs named by digest.
type Store struct{ Dir string }

// New returns a store rooted at dir.
func New(dir string) (*Store, error) {
	for _, d := range []string{"sha256", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	return &Store{Dir: dir}, nil
}

// Path returns where a digest's bytes live.
func (s *Store) Path(digest string) (string, error) {
	hexd, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(hexd) != 64 || strings.Trim(hexd, "0123456789abcdef") != "" {
		return "", fmt.Errorf("invalid digest %q", digest)
	}
	return filepath.Join(s.Dir, "sha256", hexd), nil
}

// Publish verifies and stores the regular file at src. It refuses
// symlinks, devices, directories and files over max bytes.
func (s *Store) Publish(src string, max int64) (string, int64, error) {
	if max <= 0 || max > MaxSize {
		max = MaxSize
	}
	st, err := os.Lstat(src)
	if err != nil {
		return "", 0, err
	}
	if !st.Mode().IsRegular() {
		return "", 0, fmt.Errorf("%s is not a regular file", filepath.Base(src))
	}
	if st.Size() > max {
		return "", 0, fmt.Errorf("%s is %d bytes; the limit is %d", filepath.Base(src), st.Size(), max)
	}
	in, err := os.Open(src)
	if err != nil {
		return "", 0, err
	}
	defer in.Close()
	// Make sure the opened file is the one we checked (no swap to a symlink).
	if fst, err := in.Stat(); err != nil || !os.SameFile(st, fst) {
		return "", 0, fmt.Errorf("%s changed while it was being published", filepath.Base(src))
	}
	tmp, err := os.CreateTemp(filepath.Join(s.Dir, "tmp"), "stage-*")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(in, max+1))
	if err != nil {
		tmp.Close()
		return "", 0, err
	}
	if n > max {
		tmp.Close()
		return "", 0, fmt.Errorf("%s grew past the %d byte limit", filepath.Base(src), max)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", 0, err
	}
	tmp.Close()
	digest := "sha256:" + hex.EncodeToString(h.Sum(nil))
	dst, _ := s.Path(digest)
	if _, err := os.Stat(dst); err == nil {
		// Reuse only after re-verifying the existing bytes. A damaged blob
		// is replaced by the freshly hashed bytes, which are known good.
		if err := s.Verify(digest); err == nil {
			return digest, n, nil
		}
		if err := os.Remove(dst); err != nil {
			return "", 0, fmt.Errorf("replace damaged %s: %w", digest, err)
		}
	}
	if err := os.Chmod(tmp.Name(), 0o400); err != nil {
		return "", 0, err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return "", 0, err
	}
	if d, err := os.Open(filepath.Dir(dst)); err == nil {
		d.Sync()
		d.Close()
	}
	return digest, n, nil
}

// Verify re-hashes stored bytes.
func (s *Store) Verify(digest string) error {
	p, err := s.Path(digest)
	if err != nil {
		return err
	}
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("artifact %s is missing", short(digest))
		}
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if "sha256:"+hex.EncodeToString(h.Sum(nil)) != digest {
		return fmt.Errorf("%w: %s", ErrCorrupt, short(digest))
	}
	return nil
}

// CopyVerified copies a blob to dst and checks the copy's digest.
func (s *Store) CopyVerified(digest, dst string) error {
	if err := s.Verify(digest); err != nil {
		return err
	}
	p, _ := s.Path(digest)
	in, err := os.Open(p)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o444)
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, h), in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if "sha256:"+hex.EncodeToString(h.Sum(nil)) != digest {
		os.Remove(dst)
		return fmt.Errorf("%w: copy of %s", ErrCorrupt, short(digest))
	}
	return nil
}

// HashFile returns a file's digest.
func HashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func short(d string) string {
	if len(d) > 19 {
		return d[:19]
	}
	return d
}
