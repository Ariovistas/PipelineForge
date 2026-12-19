// Package cache is PipelineForge's content-addressed build cache.
//
// Only jobs that declare `cache: true` (pure build steps) take part, and
// never a job that produces a test report: a cache hit must not stand in
// for tests or approvals. The key covers every semantic input: compiler
// version, toolchain image digest, platform, the job's normalized spec, the
// snapshot's source digest (which includes lock files) and the ordered
// digests of predecessor artifacts. Entries are partitioned by repository,
// signed by the control plane and, on every hit, re-checked: signature,
// partition, key fields and the actual bytes of every output. Anything
// that does not match is evicted and the job runs fresh. A miss is normal.
package cache

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"
)

// Schema of an entry.
const Schema = "pipelineforge.cache/v1"

const domain = "pipelineforge-cache-entry"

// Key lists the inputs that decide whether outputs can be reused.
type Key struct {
	Compiler     string   `json:"compiler"`
	Image        string   `json:"image"`
	Platform     string   `json:"platform"`
	SpecHash     string   `json:"spec_hash"`
	SourceDigest string   `json:"source_digest"`
	Inputs       []string `json:"inputs"` // "job/name=digest", sorted
	Partition    string   `json:"partition"`
}

// Digest is the cache key.
func (k Key) Digest() string {
	c := k
	c.Inputs = append([]string{}, k.Inputs...)
	sort.Strings(c.Inputs)
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// Output is one cached output.
type Output struct {
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	MediaType string `json:"media_type"`
}

// Entry maps a key to verified outputs.
type Entry struct {
	Schema    string            `json:"schema"`
	Key       string            `json:"key"`
	Fields    Key               `json:"fields"`
	Outputs   map[string]Output `json:"outputs"`
	FromRun   string            `json:"from_run"`
	FromAtt   string            `json:"from_attempt"`
	CreatedAt time.Time         `json:"created_at"`
}

type envelope struct {
	Entry     json.RawMessage `json:"entry"`
	Signature string          `json:"signature"`
}

// Signer is what the cache needs from the evidence key.
type Signer interface {
	SignBytes(domain string, b []byte) string
}

// Cache is a directory of signed entries, one folder per partition.
type Cache struct {
	Dir    string
	Signer Signer
	Pub    ed25519.PublicKey
	Verify func(digest string) error // re-hashes an artifact's bytes
	// VerifySig checks a signature; set by the engine.
	VerifySig func(pub ed25519.PublicKey, domain string, b []byte, sig string) bool
}

var partRe = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

func (c *Cache) path(partition, key string) (string, error) {
	if !partRe.MatchString(partition) {
		return "", fmt.Errorf("bad cache partition %q", partition)
	}
	if len(key) != 71 || key[:7] != "sha256:" {
		return "", fmt.Errorf("bad cache key %q", key)
	}
	return filepath.Join(c.Dir, partition, key[7:]+".json"), nil
}

// Result of a lookup.
type Result struct {
	Entry  *Entry
	Hit    bool
	Reason string // why it missed or was rejected
	Reject bool   // an entry existed but failed verification and was evicted
}

// Lookup finds and fully verifies an entry for k.
func (c *Cache) Lookup(k Key) Result {
	key := k.Digest()
	p, err := c.path(k.Partition, key)
	if err != nil {
		return Result{Reason: err.Error()}
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return Result{Reason: "no entry for this key"}
	}
	if err != nil {
		return Result{Reason: "unreadable entry: " + err.Error()}
	}
	reject := func(why string) Result {
		os.Remove(p)
		return Result{Reason: why, Reject: true}
	}
	var env envelope
	if json.Unmarshal(b, &env) != nil {
		return reject("entry is not valid JSON")
	}
	if c.VerifySig == nil || !c.VerifySig(c.Pub, domain, env.Entry, env.Signature) {
		return reject("entry signature does not verify")
	}
	var e Entry
	if json.Unmarshal(env.Entry, &e) != nil || e.Schema != Schema {
		return reject("entry schema is not supported")
	}
	if e.Fields.Partition != k.Partition {
		return reject(fmt.Sprintf("entry belongs to partition %q, not %q", e.Fields.Partition, k.Partition))
	}
	if e.Key != key || e.Fields.Digest() != key {
		return reject("entry key does not match its fields")
	}
	names := make([]string, 0, len(e.Outputs))
	for n := range e.Outputs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := c.Verify(e.Outputs[n].Digest); err != nil {
			return reject(fmt.Sprintf("output %s failed verification: %v", n, err))
		}
	}
	return Result{Entry: &e, Hit: true, Reason: "verified hit"}
}

// Put stores a signed entry. Existing entries are left alone (first writer
// wins; both describe the same verified bytes).
func (c *Cache) Put(k Key, outputs map[string]Output, run, attempt string, at time.Time) (string, error) {
	key := k.Digest()
	p, err := c.path(k.Partition, key)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(p); err == nil {
		return key, nil
	}
	e := Entry{Schema: Schema, Key: key, Fields: k, Outputs: outputs, FromRun: run, FromAtt: attempt, CreatedAt: at.UTC()}
	raw, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(envelope{Entry: raw, Signature: c.Signer.SignBytes(domain, raw)}) // not indented: indenting would change the signed bytes
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return "", err
	}
	return key, os.Rename(tmp, p)
}

// Stats summarizes the cache on disk.
type Stats struct {
	Entries    int            `json:"entries"`
	Partitions map[string]int `json:"partitions"`
}

// Scan counts entries per partition.
func (c *Cache) Scan() Stats {
	s := Stats{Partitions: map[string]int{}}
	parts, _ := os.ReadDir(c.Dir)
	for _, p := range parts {
		if !p.IsDir() {
			continue
		}
		es, _ := filepath.Glob(filepath.Join(c.Dir, p.Name(), "*.json"))
		s.Partitions[p.Name()] = len(es)
		s.Entries += len(es)
	}
	return s
}

// Referenced returns every artifact digest that a cache entry points to,
// so garbage collection never removes bytes a valid entry still needs.
func (c *Cache) Referenced() map[string]bool {
	out := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join(c.Dir, "*", "*.json"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var env envelope
		var e Entry
		if json.Unmarshal(b, &env) != nil || json.Unmarshal(env.Entry, &e) != nil {
			continue
		}
		for _, o := range e.Outputs {
			out[o.Digest] = true
		}
	}
	return out
}
