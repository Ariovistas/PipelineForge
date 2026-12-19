package sbom

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func fixture(t *testing.T) Input {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "app"), 0o755)
	os.WriteFile(filepath.Join(d, "app", "a.txt"), []byte("alpha\n"), 0o644)
	os.WriteFile(filepath.Join(d, "VERSION"), []byte("1.0.0\n"), 0o644)
	return Input{Name: "fixture-site", Commit: "0123456789abcdef0123456789abcdef01234567", CommitTime: 1764579600, SnapshotDir: d,
		Toolchain: map[string]string{"lint": "registry.local/pf/toolchain@sha256:abcdef", "test": "registry.local/pf/toolchain@sha256:abcdef"}}
}

func TestDeterministicAndComplete(t *testing.T) {
	in := fixture(t)
	a, err := Generate(in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Generate(in)
	if string(a) != string(b) {
		t.Fatal("same input must give identical bytes")
	}
	s, err := Summarize(a)
	if err != nil {
		t.Fatal(err)
	}
	if s.Files != 2 || s.Packages != 2 || s.Created != "2025-12-01T09:00:00Z" {
		t.Fatalf("summary %+v", s)
	}
	var d Document
	json.Unmarshal(a, &d)
	if d.Files[0].FileName != "./VERSION" || len(d.Files[0].Checksums) != 2 {
		t.Fatalf("files %+v", d.Files)
	}
	if d.Packages[1].ExternalRefs[0].Locator != "pkg:oci/toolchain@sha256:abcdef" {
		t.Fatalf("purl %+v", d.Packages[1].ExternalRefs)
	}
}

func TestChangesWithContent(t *testing.T) {
	in := fixture(t)
	a, _ := Generate(in)
	os.WriteFile(filepath.Join(in.SnapshotDir, "VERSION"), []byte("1.0.1\n"), 0o644)
	b, _ := Generate(in)
	if string(a) == string(b) {
		t.Fatal("a changed file must change the SBOM")
	}
}

func TestSummarizeRejectsOther(t *testing.T) {
	for _, b := range []string{"{", `{"spdxVersion":"SPDX-2.2","SPDXID":"SPDXRef-DOCUMENT"}`, `{"spdxVersion":"SPDX-2.3","SPDXID":"x","packages":[{}]}`} {
		if _, err := Summarize([]byte(b)); err == nil {
			t.Fatalf("accepted %s", b)
		}
	}
}
