package engine

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"pipelineforge/internal/store"
)

// ---- metrics ----

// Metrics renders Prometheus text exposition for the control plane.
func (e *Engine) Metrics() (string, error) {
	var b strings.Builder
	err := e.Store.View(func(st *store.State, now time.Time) error {
		gauge := func(name, help string, labels map[string]float64) {
			fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", name, help, name)
			keys := make([]string, 0, len(labels))
			for k := range labels {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if k == "" {
					fmt.Fprintf(&b, "%s %g\n", name, labels[k])
				} else {
					fmt.Fprintf(&b, "%s{%s} %g\n", name, k, labels[k])
				}
			}
		}
		runs := map[string]float64{}
		for _, s := range []string{store.RunQueued, store.RunRunning, store.RunSucceeded, store.RunFailed, store.RunCanceled} {
			runs[`state="`+s+`"`] = 0
		}
		for _, r := range st.Runs {
			runs[`state="`+r.State+`"`]++
		}
		gauge("pipelineforge_runs", "Runs by state.", runs)
		tasks := map[string]float64{}
		var cpu, mem float64
		for _, t := range st.Tasks {
			tasks[`state="`+t.State+`"`]++
			if activeTask(t.State) {
				c := ClassOf(t.Resources)
				cpu += float64(c.CPU)
				mem += float64(c.MemMiB)
			}
		}
		gauge("pipelineforge_tasks", "Tasks by state.", tasks)
		gauge("pipelineforge_reserved_cpu", "CPUs reserved by active tasks.", map[string]float64{"": cpu})
		gauge("pipelineforge_reserved_memory_mib", "Memory reserved by active tasks.", map[string]float64{"": mem})
		gauge("pipelineforge_cpu_budget", "Worker pool CPU budget.", map[string]float64{"": float64(e.Cfg.CPUBudget)})
		open := 0.0
		for _, p := range st.Previews {
			if p.Desired == "OPEN" {
				open++
			}
		}
		gauge("pipelineforge_previews_open", "Previews desired open.", map[string]float64{"": open})
		gauge("pipelineforge_staging_generation", "Current staging generation.", map[string]float64{"": float64(st.Staging.Generation)})
		gauge("pipelineforge_artifacts", "Artifacts recorded.", map[string]float64{"": float64(len(st.Artifacts))})
		gauge("pipelineforge_cache_entries", "Signed build-cache entries on disk.", map[string]float64{"": float64(e.Cache.Scan().Entries)})
		names := make([]string, 0, len(st.Counters))
		for n := range st.Counters {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Fprintf(&b, "# TYPE pipelineforge_%s counter\npipelineforge_%s %d\n", n, n, st.Counters[n])
		}
		return nil
	})
	return b.String(), err
}

// Ready checks that the state can be read and the data folder written.
func (e *Engine) Ready() error {
	if err := e.Store.View(func(*store.State, time.Time) error { return nil }); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Join(e.Data, "work"), "ready-*")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

// ---- backup and restore ----

// BackupManifest lists every file in a backup with its digest.
type BackupManifest struct {
	Schema    string            `json:"schema"`
	CreatedAt time.Time         `json:"created_at"`
	State     int               `json:"state_schema"`
	Files     map[string]string `json:"files"` // relative path -> sha256 digest
}

// backupDirs are copied; work folders and preview namespaces are rebuilt.
var backupDirs = []string{"db", "artifacts/sha256", "keys", "cache", "logs", "snapshots", "staging"}

// Backup writes a gzipped tar of the authoritative state, artifact bytes,
// signing keys, cache entries and logs, with a manifest of digests. The
// archive holds the evidence signing key, so keep it as private as the
// data folder.
func (e *Engine) Backup(w io.Writer) (*BackupManifest, error) {
	m := &BackupManifest{Schema: "pipelineforge.backup/v1", CreatedAt: e.Store.Now(), State: store.SchemaVersion, Files: map[string]string{}}
	var files []string
	// Take the state under its lock so the copy is consistent.
	var stateBytes []byte
	err := e.Store.View(func(st *store.State, _ time.Time) error {
		b, err := json.MarshalIndent(st, "", " ")
		stateBytes = b
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, d := range backupDirs {
		filepath.WalkDir(filepath.Join(e.Data, d), func(p string, de os.DirEntry, err error) error {
			if err != nil || de.IsDir() || !de.Type().IsRegular() {
				return nil
			}
			rel, _ := filepath.Rel(e.Data, p)
			rel = filepath.ToSlash(rel)
			if rel == "db/state.json" || strings.HasPrefix(rel, "db/state.json.tmp") || rel == "db/state.lock" {
				return nil
			}
			files = append(files, rel)
			return nil
		})
	}
	sort.Strings(files)
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	add := func(name string, b []byte, mode int64) error {
		h := sha256.Sum256(b)
		if name != "MANIFEST.json" {
			m.Files[name] = "sha256:" + hex.EncodeToString(h[:])
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(b)), ModTime: m.CreatedAt}); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	if err := add("db/state.json", stateBytes, 0o600); err != nil {
		return nil, err
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(e.Data, filepath.FromSlash(f)))
		if err != nil {
			return nil, err
		}
		if err := add(f, b, 0o600); err != nil {
			return nil, err
		}
	}
	mb, _ := json.MarshalIndent(m, "", "  ")
	if err := add("MANIFEST.json", mb, 0o600); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	e.audit("admin", "backup.created", "", fmt.Sprintf("%d files", len(m.Files)))
	return m, nil
}

// MaxBackupFile bounds one file read from a backup.
const MaxBackupFile = 256 << 20

// readBackup reads and checks an archive: every listed file present with
// the right digest, nothing unlisted, no unsafe paths.
func readBackup(r io.Reader) (*BackupManifest, map[string][]byte, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, nil, fmt.Errorf("not a gzip archive: %w", err)
	}
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("damaged archive: %w", err)
		}
		name := h.Name
		if h.Typeflag != tar.TypeReg || strings.HasPrefix(name, "/") || strings.Contains(name, "..") || filepath.Clean(name) != filepath.FromSlash(name) {
			return nil, nil, fmt.Errorf("archive entry %q is not allowed", name)
		}
		if h.Size > MaxBackupFile {
			return nil, nil, fmt.Errorf("archive entry %q is too large", name)
		}
		b, err := io.ReadAll(io.LimitReader(tr, MaxBackupFile+1))
		if err != nil {
			return nil, nil, err
		}
		files[name] = b
	}
	mb, ok := files["MANIFEST.json"]
	if !ok {
		return nil, nil, errors.New("archive has no MANIFEST.json")
	}
	var m BackupManifest
	if err := json.Unmarshal(mb, &m); err != nil || m.Schema != "pipelineforge.backup/v1" {
		return nil, nil, errors.New("MANIFEST.json is not a PipelineForge backup manifest")
	}
	delete(files, "MANIFEST.json")
	for name, want := range m.Files {
		b, ok := files[name]
		if !ok {
			return nil, nil, fmt.Errorf("%s is listed but missing", name)
		}
		h := sha256.Sum256(b)
		if "sha256:"+hex.EncodeToString(h[:]) != want {
			return nil, nil, fmt.Errorf("%s does not match its recorded digest", name)
		}
	}
	for name := range files {
		if _, ok := m.Files[name]; !ok {
			return nil, nil, fmt.Errorf("%s is in the archive but not in the manifest", name)
		}
	}
	return &m, files, nil
}

// VerifyBackup checks an archive without restoring it, including that
// every artifact the state references is present and matches its name.
func VerifyBackup(r io.Reader) (*BackupManifest, error) {
	m, files, err := readBackup(r)
	if err != nil {
		return nil, err
	}
	var st store.State
	if err := json.Unmarshal(files["db/state.json"], &st); err != nil {
		return nil, fmt.Errorf("state in backup is damaged: %w", err)
	}
	for d := range st.Artifacts {
		name := "artifacts/sha256/" + strings.TrimPrefix(d, "sha256:")
		b, ok := files[name]
		if !ok {
			return nil, fmt.Errorf("artifact %s is referenced but not in the backup", ShortDigest(d))
		}
		h := sha256.Sum256(b)
		if "sha256:"+hex.EncodeToString(h[:]) != d {
			return nil, fmt.Errorf("artifact %s bytes do not match its digest", ShortDigest(d))
		}
	}
	return m, nil
}

// Restore unpacks a verified backup into an empty (or missing) data folder.
func Restore(r io.Reader, data string) (*BackupManifest, error) {
	if ents, err := os.ReadDir(data); err == nil && len(ents) > 0 {
		return nil, errf(Conflict, "%s is not empty; restore only into an empty folder", data)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	m, err := VerifyBackup(strings.NewReader(string(b)))
	if err != nil {
		return nil, &Error{Kind: Verify, Msg: "backup failed verification: " + err.Error(), Err: err}
	}
	_, files, _ := readBackup(strings.NewReader(string(b)))
	for name, content := range files {
		dst := filepath.Join(data, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return nil, err
		}
		mode := os.FileMode(0o600)
		if strings.HasPrefix(name, "artifacts/") {
			mode = 0o400
		}
		if err := os.WriteFile(dst, content, mode); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// ---- garbage collection ----

// GCPlan lists unreferenced artifact blobs that are safe to delete.
type GCPlan struct {
	Keep      int      `json:"keep"`
	Delete    []string `json:"delete"`
	Bytes     int64    `json:"bytes"`
	Protected []string `json:"protected_reasons"`
}

// PlanGC finds artifact bytes nothing references: no task output of a run,
// SBOM, release, staging generation (current or previous), preview
// generation or cache entry. Recorded artifacts newer than grace are kept.
func (e *Engine) PlanGC(grace time.Duration) (*GCPlan, error) {
	ref := e.Cache.Referenced()
	reasons := map[string]bool{}
	recorded := map[string]time.Time{}
	var now time.Time
	err := e.Store.View(func(st *store.State, n time.Time) error {
		now = n
		for _, t := range st.Tasks {
			for _, d := range t.Outputs {
				ref[d] = true
			}
		}
		for _, r := range st.Runs {
			if r.SBOM != "" {
				ref[r.SBOM] = true
			}
		}
		for _, r := range st.Releases {
			ref[r.Digest] = true
		}
		if st.Staging.Digest != "" {
			ref[st.Staging.Digest] = true
			ref[st.Staging.Previous] = true
		}
		for _, p := range st.Previews {
			for _, g := range p.Gens {
				ref[g.Digest] = true
			}
		}
		for d, a := range st.Artifacts {
			recorded[d] = a.VerifiedAt
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	reasons["task outputs, SBOMs, releases, staging, previews and cache entries are kept"] = true
	plan := &GCPlan{}
	ents, _ := os.ReadDir(filepath.Join(e.CAS.Dir, "sha256"))
	for _, en := range ents {
		d := "sha256:" + en.Name()
		if ref[d] {
			plan.Keep++
			continue
		}
		if at, ok := recorded[d]; ok && now.Sub(at) < grace {
			plan.Keep++
			reasons[fmt.Sprintf("recorded artifacts younger than %s are kept", grace)] = true
			continue
		}
		info, _ := en.Info()
		if info != nil {
			plan.Bytes += info.Size()
		}
		plan.Delete = append(plan.Delete, d)
	}
	for r := range reasons {
		plan.Protected = append(plan.Protected, r)
	}
	sort.Strings(plan.Protected)
	sort.Strings(plan.Delete)
	return plan, nil
}

// ApplyGC deletes exactly the plan's blobs after re-checking each is still
// unreferenced, so a plan made before a new run cannot delete its outputs.
func (e *Engine) ApplyGC(plan *GCPlan, grace time.Duration, actor string) (int, error) {
	fresh, err := e.PlanGC(grace)
	if err != nil {
		return 0, err
	}
	ok := map[string]bool{}
	for _, d := range fresh.Delete {
		ok[d] = true
	}
	n := 0
	for _, d := range plan.Delete {
		if !ok[d] {
			continue
		}
		p, err := e.CAS.Path(d)
		if err != nil {
			continue
		}
		if os.Remove(p) == nil {
			n++
		}
	}
	e.Store.Update(func(st *store.State, now time.Time) error {
		for _, d := range plan.Delete {
			if ok[d] {
				delete(st.Artifacts, d)
			}
		}
		st.Count("gc_deleted_total", int64(n))
		st.Emit(now, actor, "gc.applied", "", fmt.Sprintf("%d blobs deleted", n))
		return nil
	})
	return n, nil
}
