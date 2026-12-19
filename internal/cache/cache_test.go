package cache

import (
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pipelineforge/internal/evidence"
)

func newCache(t *testing.T, good map[string]bool) *Cache {
	t.Helper()
	s, err := evidence.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Cache{Dir: t.TempDir(), Signer: s, Pub: s.Pub, VerifySig: evidence.VerifyBytes,
		Verify: func(d string) error {
			if good[d] {
				return nil
			}
			return errors.New("digest mismatch")
		}}
}

func baseKey() Key {
	return Key{Compiler: "c/1", Image: "img@sha256:" + strings.Repeat("a", 64), Platform: "linux/amd64", SpecHash: "sha256:spec",
		SourceDigest: "sha256:src", Inputs: []string{"test/junit=sha256:j", "lint/report=sha256:r"}, Partition: "repo_000001"}
}

var outs = map[string]Output{"site": {Digest: "sha256:site", Size: 10, MediaType: "text/html"}}

func TestRepeatHitReturnsTheSameVerifiedOutputs(t *testing.T) {
	c := newCache(t, map[string]bool{"sha256:site": true})
	k := baseKey()
	if r := c.Lookup(k); r.Hit || r.Reject {
		t.Fatalf("cold cache should miss: %+v", r)
	}
	if _, err := c.Put(k, outs, "run_1", "att_1", time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	r := c.Lookup(k)
	if !r.Hit || r.Entry.Outputs["site"].Digest != "sha256:site" || r.Entry.FromRun != "run_1" {
		t.Fatalf("expected a verified hit: %+v", r)
	}
	// Input order does not matter: the key sorts them.
	k2 := k
	k2.Inputs = []string{k.Inputs[1], k.Inputs[0]}
	if !c.Lookup(k2).Hit {
		t.Fatal("reordered inputs should hit the same entry")
	}
}

func TestEveryKeyDimensionForcesAMiss(t *testing.T) {
	c := newCache(t, map[string]bool{"sha256:site": true})
	k := baseKey()
	c.Put(k, outs, "run_1", "att_1", time.Now())
	mut := map[string]func(*Key){
		"compiler":  func(k *Key) { k.Compiler = "c/2" },
		"image":     func(k *Key) { k.Image = "img@sha256:" + strings.Repeat("b", 64) },
		"platform":  func(k *Key) { k.Platform = "linux/arm64" },
		"spec":      func(k *Key) { k.SpecHash = "sha256:spec2" },
		"source":    func(k *Key) { k.SourceDigest = "sha256:src2" },
		"inputs":    func(k *Key) { k.Inputs = []string{"test/junit=sha256:j2", "lint/report=sha256:r"} },
		"partition": func(k *Key) { k.Partition = "repo_000002" },
	}
	for name, f := range mut {
		m := baseKey()
		f(&m)
		if m.Digest() == k.Digest() {
			t.Errorf("%s: key did not change", name)
		}
		if r := c.Lookup(m); r.Hit {
			t.Errorf("%s: changed key still hit", name)
		}
	}
}

func TestTamperedEntryOrBlobIsRejectedAndEvicted(t *testing.T) {
	good := map[string]bool{"sha256:site": true}
	c := newCache(t, good)
	k := baseKey()
	c.Put(k, outs, "run_1", "att_1", time.Now())
	p, _ := c.path(k.Partition, k.Digest())

	b, _ := os.ReadFile(p)
	os.WriteFile(p, []byte(strings.Replace(string(b), "sha256:site", "sha256:evil", 1)), 0o600)
	r := c.Lookup(k)
	if r.Hit || !r.Reject || !strings.Contains(r.Reason, "signature") {
		t.Fatalf("tampered manifest should be rejected: %+v", r)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("rejected entry should be evicted")
	}

	c.Put(k, outs, "run_1", "att_1", time.Now())
	delete(good, "sha256:site") // the blob's bytes changed
	r = c.Lookup(k)
	if r.Hit || !r.Reject || !strings.Contains(r.Reason, "failed verification") {
		t.Fatalf("corrupt blob should be rejected: %+v", r)
	}
}

func TestEntryCopiedToAnotherRepositoryIsRejected(t *testing.T) {
	c := newCache(t, map[string]bool{"sha256:site": true})
	k := baseKey()
	c.Put(k, outs, "run_1", "att_1", time.Now())
	src, _ := c.path(k.Partition, k.Digest())
	other := k
	other.Partition = "repo_000002"
	// Plant the first repository's entry under the key the second would use.
	dst, _ := c.path(other.Partition, other.Digest())
	os.MkdirAll(filepath.Dir(dst), 0o700)
	b, _ := os.ReadFile(src)
	os.WriteFile(dst, b, 0o600)
	r := c.Lookup(other)
	if r.Hit || !r.Reject || !strings.Contains(r.Reason, "partition") {
		t.Fatalf("cross-repository reuse must be refused: %+v", r)
	}
}

func TestEntriesSignedByAnotherKeyAreRejected(t *testing.T) {
	c := newCache(t, map[string]bool{"sha256:site": true})
	k := baseKey()
	c.Put(k, outs, "run_1", "att_1", time.Now())
	other, _ := evidence.LoadOrCreate(t.TempDir())
	c.Pub = ed25519.PublicKey(other.Pub)
	if r := c.Lookup(k); r.Hit || !r.Reject {
		t.Fatalf("foreign signature accepted: %+v", r)
	}
}

func TestBadPartitionAndScan(t *testing.T) {
	c := newCache(t, map[string]bool{"sha256:site": true})
	k := baseKey()
	k.Partition = "../escape"
	if _, err := c.Put(k, outs, "r", "a", time.Now()); err == nil {
		t.Fatal("path-like partition accepted")
	}
	c.Put(baseKey(), outs, "r", "a", time.Now())
	if s := c.Scan(); s.Entries != 1 || s.Partitions["repo_000001"] != 1 {
		t.Fatalf("scan %+v", s)
	}
	if !c.Referenced()["sha256:site"] {
		t.Fatal("referenced digests missing")
	}
}
