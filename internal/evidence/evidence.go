// Package evidence builds, signs and verifies release evidence manifests.
//
// The signing key lives in the control plane's data directory, never in a
// job workspace. A signature proves who signed which bytes, not that the
// build was correct. The full plan uses Cosign and Syft; this project uses
// an Ed25519 key from the Go standard library and a control-plane SPDX
// generator (package sbom). Manifests record the SBOM digest, JUnit totals,
// which jobs were served from the build cache and the release gate result.
package evidence

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Schema names the manifest format written today.
const Schema = "pipelineforge.evidence/v2"

// SchemaV1 is the 0.1 format; it still verifies.
const SchemaV1 = "pipelineforge.evidence/v1"

// Tests are the totals of the run's JUnit report.
type Tests struct {
	Tests    int `json:"tests"`
	Failures int `json:"failures"`
	Errors   int `json:"errors"`
	Skipped  int `json:"skipped"`
}

// Attempt is one recorded attempt.
type Attempt struct {
	Job      string `json:"job"`
	ID       string `json:"attempt_id"`
	Epoch    int    `json:"epoch"`
	Runner   string `json:"runner"`
	Outcome  string `json:"outcome"`
	ExitCode *int   `json:"exit_code,omitempty"`
	LogHash  string `json:"log_digest,omitempty"`
}

// Output is one published output.
type Output struct {
	Job       string `json:"job"`
	Name      string `json:"name"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	MediaType string `json:"media_type"`
}

// Manifest is the evidence for one run. It contains no timestamps that
// change after the run finishes, so its hash is a stable release candidate.
type Manifest struct {
	Schema         string            `json:"schema"`
	RepoID         string            `json:"repo_id"`
	RepoName       string            `json:"repo_name"`
	Commit         string            `json:"commit"`
	Tree           string            `json:"tree"`
	SnapshotID     string            `json:"snapshot_id"`
	SourceDigest   string            `json:"source_digest"`
	PipelineDigest string            `json:"pipeline_digest"`
	Compiler       string            `json:"compiler"`
	GraphHash      string            `json:"graph_hash"`
	RunID          string            `json:"run_id"`
	RunState       string            `json:"run_state"`
	FinishedAt     string            `json:"finished_at"`
	Toolchain      map[string]string `json:"toolchain"` // job -> pinned image
	Runner         string            `json:"runner_profile"`
	Attempts       []Attempt         `json:"attempts"`
	Outputs        []Output          `json:"outputs"`
	TestReport     string            `json:"test_report_digest,omitempty"`
	SBOM           string            `json:"sbom"` // v2: digest of the SPDX document in the artifact store
	Tests          *Tests            `json:"tests,omitempty"`
	CachedJobs     []string          `json:"cached_jobs,omitempty"`
}

// Digest returns the manifest's canonical digest.
func (m *Manifest) Digest() string {
	b, _ := json.Marshal(m)
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// Envelope is the exported, signed form.
type Envelope struct {
	Manifest       json.RawMessage `json:"manifest"`
	ManifestDigest string          `json:"manifest_digest"`
	KeyID          string          `json:"key_id"`
	Signature      string          `json:"signature"`
	ExportedAt     time.Time       `json:"exported_at"`
}

// Signer holds the control plane's evidence key.
type Signer struct {
	priv ed25519.PrivateKey
	Pub  ed25519.PublicKey
}

// KeyID identifies a public key.
func KeyID(pub ed25519.PublicKey) string {
	h := sha256.Sum256(pub)
	return "ed25519:" + hex.EncodeToString(h[:8])
}

// LoadOrCreate loads the key in dir or creates one (mode 0600).
func LoadOrCreate(dir string) (*Signer, error) {
	p := filepath.Join(dir, "evidence.ed25519")
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		seed := make([]byte, ed25519.SeedSize)
		if _, err := rand.Read(seed); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, []byte(hex.EncodeToString(seed)+"\n"), 0o600); err != nil {
			return nil, err
		}
		b = []byte(hex.EncodeToString(seed))
	} else if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("evidence key in %s is damaged", p)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	s := &Signer{priv: priv, Pub: priv.Public().(ed25519.PublicKey)}
	os.WriteFile(filepath.Join(dir, "evidence.pub"), []byte(base64.StdEncoding.EncodeToString(s.Pub)+"\n"), 0o644)
	return s, nil
}

// Sign wraps a manifest in a signed envelope.
func (s *Signer) Sign(m *Manifest, at time.Time) ([]byte, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	d := m.Digest()
	env := Envelope{Manifest: raw, ManifestDigest: d, KeyID: KeyID(s.Pub),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(s.priv, []byte(d))), ExportedAt: at}
	return json.MarshalIndent(env, "", "  ")
}

// Verify checks an envelope against a trusted public key. It returns the
// manifest when the signature and digest are good.
func Verify(b []byte, trusted ed25519.PublicKey) (*Manifest, error) {
	var env Envelope
	if err := json.Unmarshal(b, &env); err != nil {
		return nil, fmt.Errorf("evidence file is not valid JSON: %w", err)
	}
	if env.KeyID != KeyID(trusted) {
		return nil, fmt.Errorf("signed by %s, which is not the trusted key %s", env.KeyID, KeyID(trusted))
	}
	sig, err := base64.StdEncoding.DecodeString(env.Signature)
	if err != nil || !ed25519.Verify(trusted, []byte(env.ManifestDigest), sig) {
		return nil, errors.New("signature does not verify")
	}
	var m Manifest
	if err := json.Unmarshal(env.Manifest, &m); err != nil {
		return nil, fmt.Errorf("manifest is not valid: %w", err)
	}
	if m.Schema != Schema && m.Schema != SchemaV1 {
		return nil, fmt.Errorf("unsupported evidence schema %q", m.Schema)
	}
	if m.Digest() != env.ManifestDigest {
		return nil, errors.New("manifest was changed after signing (digest mismatch)")
	}
	return &m, nil
}

// SignBytes signs arbitrary bytes with a domain prefix so a signature for
// one purpose (say, a cache manifest) can never be replayed as another.
func (s *Signer) SignBytes(domain string, b []byte) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(s.priv, append([]byte(domain+"\n"), b...)))
}

// VerifyBytes checks a SignBytes signature.
func VerifyBytes(pub ed25519.PublicKey, domain string, b []byte, sig string) bool {
	raw, err := base64.StdEncoding.DecodeString(sig)
	return err == nil && ed25519.Verify(pub, append([]byte(domain+"\n"), b...), raw)
}
