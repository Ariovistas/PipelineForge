package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"pipelineforge/internal/store"
)

// Previews.
//
// The full plan provisions each pull request preview as a Kubernetes
// namespace from a fixed Helm chart. This build keeps the same desired-state
// model and ownership rules but provisions a local "namespace" directory
// that pfd serves at /previews/<repo>/<pr>/. Each generation gets a name
// derived from a hash of (repo, PR, generation), an owner record with a
// random UID, and a readiness probe before the route is swapped to it.

func previewKey(repoID string, pr int) string { return fmt.Sprintf("%s#%d", repoID, pr) }

// Namespace derives a preview namespace name; branch text never enters it.
func Namespace(repoID string, pr, gen int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d", repoID, pr, gen)))
	return "pv-" + hex.EncodeToString(h[:6])
}

type owner struct {
	RepoID     string `json:"repo_id"`
	PR         int    `json:"pr"`
	Generation int    `json:"generation"`
	UID        string `json:"uid"`
}

func (e *Engine) nsDir(ns string) string { return filepath.Join(e.Data, "previews", ns) }

// OpenPreview sets a pull request's desired preview to a verified artifact
// from a succeeded run, then reconciles.
func (e *Engine) OpenPreview(repoRef string, pr int, runID, artifact, actor string) (*store.Preview, error) {
	if pr <= 0 {
		return nil, errf(Invalid, "pull request number must be positive")
	}
	digest, repoID, err := e.outputDigest(runID, artifact)
	if err != nil {
		return nil, err
	}
	if err := e.CAS.Verify(digest); err != nil {
		return nil, &Error{Kind: Verify, Msg: "artifact failed verification: " + err.Error(), Err: err}
	}
	key := ""
	err = e.Store.Update(func(st *store.State, now time.Time) error {
		r := findRepo(st, repoRef)
		if r == nil || r.ID != repoID {
			return errf(Invalid, "run %s does not belong to repository %q", runID, repoRef)
		}
		key = previewKey(repoID, pr)
		open := 0
		for k, p := range st.Previews {
			if k != key && p.Desired == "OPEN" {
				open++
			}
		}
		if open >= e.Cfg.MaxPreviews {
			return errf(Quota, "%d previews are already open (limit %d); close one first", open, e.Cfg.MaxPreviews)
		}
		p := st.Previews[key]
		if p == nil {
			p = &store.Preview{Key: key, RepoID: repoID, PR: pr}
			st.Previews[key] = p
		}
		// Cancel any generation still pending; it can never be routed now.
		for _, g := range p.Gens {
			if g.State == "PENDING" {
				g.State = "RETIRED"
				g.RetiredAt = &now
			}
		}
		p.Generation++
		p.Gens = append(p.Gens, &store.PreviewGen{Generation: p.Generation, Digest: digest, RunID: runID,
			Namespace: Namespace(repoID, pr, p.Generation), State: "PENDING", CreatedAt: now})
		p.Desired, p.State, p.ExpiresAt, p.UpdatedAt = "OPEN", "PROVISIONING", now.Add(e.Cfg.PreviewTTL), now
		st.Emit(now, actor, "preview.open", key, fmt.Sprintf("generation %d -> %s", p.Generation, ShortDigest(digest)))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return e.ReconcilePreview(key)
}

// ClosePreview sets the desired state to CLOSED and reconciles.
func (e *Engine) ClosePreview(repoRef string, pr int, actor string) (*store.Preview, error) {
	key := ""
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		r := findRepo(st, repoRef)
		if r == nil {
			return errf(NotFound, "no repository %q", repoRef)
		}
		key = previewKey(r.ID, pr)
		p := st.Previews[key]
		if p == nil {
			return errf(NotFound, "no preview for %s PR %d", r.Name, pr)
		}
		p.Desired, p.UpdatedAt = "CLOSED", now
		st.Emit(now, actor, "preview.close", key, "")
		return nil
	})
	if err != nil {
		return nil, err
	}
	return e.ReconcilePreview(key)
}

// SweepPreviews closes previews whose TTL has passed.
func (e *Engine) SweepPreviews() ([]string, error) {
	var keys []string
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		for k, p := range st.Previews {
			if p.Desired == "OPEN" && now.After(p.ExpiresAt) {
				p.Desired, p.UpdatedAt = "CLOSED", now
				st.Emit(now, "sweeper", "preview.expired", k, "")
				keys = append(keys, k)
			}
		}
		return nil
	})
	sort.Strings(keys)
	for _, k := range keys {
		if _, err := e.ReconcilePreview(k); err != nil {
			return keys, err
		}
	}
	return keys, err
}

// ReconcilePreview drives one preview toward its desired state.
func (e *Engine) ReconcilePreview(key string) (*store.Preview, error) {
	var p store.Preview
	if err := e.Store.View(func(st *store.State, _ time.Time) error {
		pp, ok := st.Previews[key]
		if !ok {
			return errf(NotFound, "no preview %s", key)
		}
		b, _ := json.Marshal(pp)
		return json.Unmarshal(b, &p)
	}); err != nil {
		return nil, err
	}
	if p.Desired == "CLOSED" {
		return e.closeAll(key)
	}
	var pending *store.PreviewGen
	for _, g := range p.Gens {
		if g.State == "PENDING" && g.Generation == p.Generation {
			pending = g
		}
	}
	if pending != nil {
		uid, perr := e.provision(p.RepoID, p.PR, pending)
		err := e.Store.Update(func(st *store.State, now time.Time) error {
			cur := st.Previews[key]
			g := genOf(cur, pending.Generation)
			if perr != nil {
				g.State = "FAILED"
				cur.State = "PROVISIONING"
				st.Emit(now, "reconciler", "preview.failed", key, perr.Error())
				return nil
			}
			g.UID = uid
			if cur.Desired != "OPEN" || cur.Generation != g.Generation {
				// A stale result never changes the active route.
				g.State = "RETIRED"
				g.RetiredAt = &now
				st.Emit(now, "reconciler", "preview.stale_generation", key, fmt.Sprintf("generation %d", g.Generation))
				return nil
			}
			g.State = "READY"
			cur.Route, cur.State, cur.UpdatedAt = g.Namespace, "READY", now
			for _, old := range cur.Gens {
				if old.Generation != g.Generation && old.State == "READY" {
					old.State = "RETIRED"
					old.RetiredAt = &now
				}
			}
			st.Emit(now, "reconciler", "preview.routed", key, fmt.Sprintf("generation %d (%s)", g.Generation, g.Namespace))
			return nil
		})
		if err != nil {
			return nil, err
		}
		if perr != nil {
			return nil, &Error{Kind: Verify, Msg: "preview provisioning failed: " + perr.Error()}
		}
	}
	// Remove retired generations' namespaces (only ones we own).
	return e.cleanupRetired(key)
}

func genOf(p *store.Preview, gen int) *store.PreviewGen {
	for _, g := range p.Gens {
		if g.Generation == gen {
			return g
		}
	}
	return nil
}

func (e *Engine) provision(repoID string, pr int, g *store.PreviewGen) (string, error) {
	dir := e.nsDir(g.Namespace)
	if _, err := os.Stat(dir); err == nil {
		return "", fmt.Errorf("namespace %s already exists and is not owned by this generation", g.Namespace)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	uid := nonce()
	ob, _ := json.Marshal(owner{RepoID: repoID, PR: pr, Generation: g.Generation, UID: uid})
	if err := os.WriteFile(filepath.Join(dir, ".owner.json"), ob, 0o600); err != nil {
		return "", err
	}
	if err := e.CAS.CopyVerified(g.Digest, filepath.Join(dir, "index.html")); err != nil {
		return uid, err
	}
	if err := probe(dir, g.Digest); err != nil {
		return uid, err
	}
	return uid, nil
}

// deleteOwned removes a namespace only if its owner record matches.
func (e *Engine) deleteOwned(repoID string, pr int, g *store.PreviewGen) error {
	dir := e.nsDir(g.Namespace)
	b, err := os.ReadFile(filepath.Join(dir, ".owner.json"))
	if os.IsNotExist(err) {
		if _, serr := os.Stat(dir); os.IsNotExist(serr) {
			return nil // already gone
		}
		return fmt.Errorf("namespace %s has no owner record; leaving it for an operator", g.Namespace)
	}
	if err != nil {
		return err
	}
	var o owner
	if json.Unmarshal(b, &o) != nil || o.RepoID != repoID || o.PR != pr || o.Generation != g.Generation || (g.UID != "" && o.UID != g.UID) {
		return fmt.Errorf("namespace %s is owned by something else; not deleting it", g.Namespace)
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		return fmt.Errorf("namespace %s still exists after deletion", g.Namespace)
	}
	return nil
}

func (e *Engine) cleanupRetired(key string) (*store.Preview, error) {
	var p store.Preview
	e.Store.View(func(st *store.State, _ time.Time) error {
		b, _ := json.Marshal(st.Previews[key])
		return json.Unmarshal(b, &p)
	})
	results := map[int]error{}
	for _, g := range p.Gens {
		if g.State == "RETIRED" || g.State == "FAILED" {
			results[g.Generation] = e.deleteOwned(p.RepoID, p.PR, g)
		}
	}
	var out *store.Preview
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		cur := st.Previews[key]
		for gen, err := range results {
			g := genOf(cur, gen)
			if err != nil {
				g.State = "CLEANUP_BLOCKED"
				cur.State = "CLEANUP_BLOCKED"
				st.Emit(now, "reconciler", "preview.cleanup_blocked", key, err.Error())
			} else {
				g.State = "DELETED"
			}
		}
		out = cur
		return nil
	})
	return out, err
}

func (e *Engine) closeAll(key string) (*store.Preview, error) {
	// Route first, then namespaces.
	var p store.Preview
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		cur := st.Previews[key]
		cur.Route = ""
		for _, g := range cur.Gens {
			if g.State == "READY" || g.State == "PENDING" {
				g.State = "RETIRED"
				g.RetiredAt = &now
			}
		}
		st.Emit(now, "reconciler", "preview.route_removed", key, "")
		b, _ := json.Marshal(cur)
		return json.Unmarshal(b, &p)
	})
	if err != nil {
		return nil, err
	}
	out, err := e.cleanupRetired(key)
	if err != nil {
		return nil, err
	}
	err = e.Store.Update(func(st *store.State, now time.Time) error {
		cur := st.Previews[key]
		if cur.State != "CLEANUP_BLOCKED" {
			cur.State = "CLOSED"
			st.Emit(now, "reconciler", "preview.closed", key, "all owned namespaces removed")
		}
		cur.UpdatedAt = now
		out = cur
		return nil
	})
	return out, err
}

// PreviewDir returns the routed directory for repo/pr, or "".
func (e *Engine) PreviewDir(repoRef string, pr int) string {
	dir := ""
	e.Store.View(func(st *store.State, _ time.Time) error {
		r := findRepo(st, repoRef)
		if r == nil {
			return nil
		}
		if p := st.Previews[previewKey(r.ID, pr)]; p != nil && p.Route != "" && p.Desired == "OPEN" {
			dir = e.nsDir(p.Route)
		}
		return nil
	})
	return dir
}
