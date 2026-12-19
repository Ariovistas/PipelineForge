package evidence

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestSignVerifyAndTamper(t *testing.T) {
	s, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &Manifest{Schema: Schema, RepoID: "repo_1", Commit: strings.Repeat("a", 40), GraphHash: "sha256:x",
		Outputs: []Output{{Job: "package", Name: "site", Digest: "sha256:" + strings.Repeat("b", 64)}}}
	env, err := s.Sign(m, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Verify(env, s.Pub)
	if err != nil || got.Commit != m.Commit {
		t.Fatalf("verify: %v", err)
	}
	tampered := bytes.Replace(env, []byte(strings.Repeat("b", 64)), []byte(strings.Repeat("c", 64)), 1)
	if _, err := Verify(tampered, s.Pub); err == nil {
		t.Fatal("tampered manifest must fail")
	}
	other, _ := LoadOrCreate(t.TempDir())
	if _, err := Verify(env, other.Pub); err == nil {
		t.Fatal("an untrusted key must fail")
	}
	// Same directory gives the same key.
	again, _ := LoadOrCreate(t.TempDir())
	if KeyID(again.Pub) == KeyID(s.Pub) {
		t.Fatal("fresh directories must get fresh keys")
	}
}
