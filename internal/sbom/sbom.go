// Package sbom generates a small, deterministic SPDX 2.3 JSON document for
// a source snapshot and the pinned toolchain images of a pipeline.
//
// The full plan uses Syft inside the build. This generator runs in the
// control plane, not in a job, so a job cannot forge its own inventory. It
// lists every file in the snapshot with its SHA-256 and every toolchain
// image as a package with its pinned digest. Times come from the commit, so
// the same snapshot always yields the same bytes and the same digest.
package sbom

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Version is the SPDX version written.
const Version = "SPDX-2.3"

// Input describes what to inventory.
type Input struct {
	Name         string            // repository name
	Commit       string            // source commit
	CommitTime   int64             // unix seconds, used as the creation time
	SnapshotDir  string            // snapshot files on disk
	Toolchain    map[string]string // job -> pinned image reference
	SourceDigest string
}

// Document is the subset of SPDX 2.3 that we emit.
type Document struct {
	SPDXVersion       string         `json:"spdxVersion"`
	DataLicense       string         `json:"dataLicense"`
	SPDXID            string         `json:"SPDXID"`
	Name              string         `json:"name"`
	DocumentNamespace string         `json:"documentNamespace"`
	CreationInfo      CreationInfo   `json:"creationInfo"`
	Packages          []Package      `json:"packages"`
	Files             []File         `json:"files"`
	Relationships     []Relationship `json:"relationships"`
}

// CreationInfo says who made the document and when.
type CreationInfo struct {
	Created  string   `json:"created"`
	Creators []string `json:"creators"`
}

// Package is one SPDX package.
type Package struct {
	SPDXID           string     `json:"SPDXID"`
	Name             string     `json:"name"`
	VersionInfo      string     `json:"versionInfo,omitempty"`
	DownloadLocation string     `json:"downloadLocation"`
	FilesAnalyzed    bool       `json:"filesAnalyzed"`
	Checksums        []Checksum `json:"checksums,omitempty"`
	ExternalRefs     []ExtRef   `json:"externalRefs,omitempty"`
	Comment          string     `json:"comment,omitempty"`
	VerificationCode *VerCode   `json:"packageVerificationCode,omitempty"`
}

// VerCode is SPDX's package verification code.
type VerCode struct {
	Value string `json:"packageVerificationCodeValue"`
}

// ExtRef is an external reference (we use purl for images).
type ExtRef struct {
	Category string `json:"referenceCategory"`
	Type     string `json:"referenceType"`
	Locator  string `json:"referenceLocator"`
}

// File is one SPDX file.
type File struct {
	SPDXID    string     `json:"SPDXID"`
	FileName  string     `json:"fileName"`
	Checksums []Checksum `json:"checksums"`
}

// Checksum is an SPDX checksum.
type Checksum struct {
	Algorithm string `json:"algorithm"`
	Value     string `json:"checksumValue"`
}

// Relationship links elements.
type Relationship struct {
	Element string `json:"spdxElementId"`
	Type    string `json:"relationshipType"`
	Related string `json:"relatedSpdxElement"`
}

// MaxFiles bounds the inventory.
const MaxFiles = 50000

// Generate builds the document bytes.
func Generate(in Input) ([]byte, error) {
	created := time.Unix(in.CommitTime, 0).UTC().Format(time.RFC3339)
	ns := fmt.Sprintf("https://pipelineforge.invalid/spdx/%s/%s", safe(in.Name), in.Commit)
	doc := Document{SPDXVersion: Version, DataLicense: "CC0-1.0", SPDXID: "SPDXRef-DOCUMENT",
		Name: in.Name + "@" + short(in.Commit), DocumentNamespace: ns,
		CreationInfo: CreationInfo{Created: created, Creators: []string{"Tool: pipelineforge-sbom-1.0"}}}
	var files []File
	var sha1s []string
	err := filepath.WalkDir(in.SnapshotDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if len(files) >= MaxFiles {
			return fmt.Errorf("snapshot has more than %d files", MaxFiles)
		}
		rel, _ := filepath.Rel(in.SnapshotDir, p)
		s256, s1, err := hashes(p)
		if err != nil {
			return err
		}
		files = append(files, File{FileName: "./" + filepath.ToSlash(rel),
			Checksums: []Checksum{{"SHA1", s1}, {"SHA256", s256}}})
		sha1s = append(sha1s, s1)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(a, b int) bool { return files[a].FileName < files[b].FileName })
	for i := range files {
		files[i].SPDXID = fmt.Sprintf("SPDXRef-File-%d", i+1)
	}
	sort.Strings(sha1s)
	vc := sha1.Sum([]byte(strings.Join(sha1s, "")))
	src := Package{SPDXID: "SPDXRef-Package-source", Name: in.Name, VersionInfo: in.Commit, DownloadLocation: "NOASSERTION",
		FilesAnalyzed: true, VerificationCode: &VerCode{Value: hex.EncodeToString(vc[:])},
		Comment: "Source snapshot " + in.SourceDigest}
	doc.Packages = append(doc.Packages, src)
	doc.Relationships = append(doc.Relationships, Relationship{"SPDXRef-DOCUMENT", "DESCRIBES", src.SPDXID})
	for _, f := range files {
		doc.Relationships = append(doc.Relationships, Relationship{src.SPDXID, "CONTAINS", f.SPDXID})
	}
	images := map[string]bool{}
	for _, img := range in.Toolchain {
		images[img] = true
	}
	var names []string
	for img := range images {
		names = append(names, img)
	}
	sort.Strings(names)
	for i, img := range names {
		repo, digest, _ := strings.Cut(img, "@")
		p := Package{SPDXID: fmt.Sprintf("SPDXRef-Image-%d", i+1), Name: repo, VersionInfo: digest, DownloadLocation: "NOASSERTION",
			Comment: "Pinned build toolchain image (used to build, not shipped)"}
		if alg, val, ok := strings.Cut(digest, ":"); ok && alg == "sha256" {
			p.Checksums = []Checksum{{"SHA256", val}}
			p.ExternalRefs = []ExtRef{{"PACKAGE-MANAGER", "purl", "pkg:oci/" + lastSeg(repo) + "@" + digest}}
		}
		doc.Packages = append(doc.Packages, p)
		doc.Relationships = append(doc.Relationships, Relationship{p.SPDXID, "BUILD_TOOL_OF", src.SPDXID})
	}
	doc.Files = files
	return json.MarshalIndent(doc, "", "  ")
}

// Summary is a short reading of a document for the UI and CLI.
type Summary struct {
	Version  string `json:"spdx_version"`
	Name     string `json:"name"`
	Files    int    `json:"files"`
	Packages int    `json:"packages"`
	Created  string `json:"created"`
}

// Summarize parses a document and checks the fields we rely on.
func Summarize(b []byte) (*Summary, error) {
	var d Document
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("SBOM is not valid JSON: %w", err)
	}
	if d.SPDXVersion != Version || d.SPDXID != "SPDXRef-DOCUMENT" || len(d.Packages) == 0 {
		return nil, fmt.Errorf("SBOM is not an SPDX 2.3 document")
	}
	return &Summary{Version: d.SPDXVersion, Name: d.Name, Files: len(d.Files), Packages: len(d.Packages), Created: d.CreationInfo.Created}, nil
}

func hashes(p string) (string, string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	h2, h1 := sha256.New(), sha1.New()
	if _, err := io.Copy(io.MultiWriter(h2, h1), f); err != nil {
		return "", "", err
	}
	return hex.EncodeToString(h2.Sum(nil)), hex.EncodeToString(h1.Sum(nil)), nil
}

func safe(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func lastSeg(s string) string {
	if i := strings.LastIndex(s, "/"); i >= 0 {
		return s[i+1:]
	}
	return s
}
