package artifacts

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPublishVerifyAndTamper(t *testing.T) {
	dir := t.TempDir()
	s, err := New(filepath.Join(dir, "cas"))
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "a.txt")
	os.WriteFile(src, []byte("hello\n"), 0o644)
	d, n, err := s.Publish(src, 0)
	if err != nil || n != 6 {
		t.Fatalf("publish: %v %d", err, n)
	}
	if d != "sha256:5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03" {
		t.Fatalf("digest %s", d)
	}
	// Same bytes again reuse the blob after re-verification.
	if d2, _, err := s.Publish(src, 0); err != nil || d2 != d {
		t.Fatalf("republish: %v %s", err, d2)
	}
	p, _ := s.Path(d)
	os.Chmod(p, 0o600)
	os.WriteFile(p, []byte("tampered\n"), 0o600)
	if err := s.Verify(d); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("want corrupt, got %v", err)
	}
	// Publishing the true bytes again never reuses the damaged blob: it is
	// replaced with the freshly hashed copy.
	if d2, _, err := s.Publish(src, 0); err != nil || d2 != d {
		t.Fatalf("republish over a corrupt blob: %v", err)
	}
	if err := s.Verify(d); err != nil {
		t.Fatalf("blob not repaired: %v", err)
	}
}

func TestPublishRefusesSymlinksAndOversize(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(filepath.Join(dir, "cas"))
	target := filepath.Join(dir, "secret")
	os.WriteFile(target, []byte("x"), 0o600)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err == nil {
		if _, _, err := s.Publish(link, 0); err == nil {
			t.Fatal("symlink must be refused")
		}
	}
	big := filepath.Join(dir, "big")
	os.WriteFile(big, make([]byte, 100), 0o600)
	if _, _, err := s.Publish(big, 10); err == nil {
		t.Fatal("oversize must be refused")
	}
	if _, _, err := s.Publish(dir, 0); err == nil {
		t.Fatal("directory must be refused")
	}
}
