package engine

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"pipelineforge/internal/store"
)

// MaxWebhookBytes bounds a delivery body.
const MaxWebhookBytes = 1 << 20

// WebhookHeaders are read from either PipelineForge's own names or the
// GitHub-compatible names, so recorded fixtures from either work.
var (
	hdrDelivery  = []string{"X-PF-Delivery", "X-GitHub-Delivery"}
	hdrEvent     = []string{"X-PF-Event", "X-GitHub-Event"}
	hdrSignature = []string{"X-PF-Signature-256", "X-Hub-Signature-256"}
)

func first(h http.Header, names []string) string {
	for _, n := range names {
		if v := h.Get(n); v != "" {
			return v
		}
	}
	return ""
}

// SignWebhook returns the signature header value for body.
func SignWebhook(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// prPayload is the subset of a pull_request / push payload we read.
type prPayload struct {
	Action     string `json:"action"`
	Number     int    `json:"number"`
	Sequence   int64  `json:"sequence"`
	Repository struct {
		Name string `json:"name"`
	} `json:"repository"`
	PullRequest struct {
		Number int `json:"number"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"pull_request"`
	Ref   string `json:"ref"`
	After string `json:"after"`
}

// WebhookResult says what a delivery did.
type WebhookResult struct {
	Delivery  *store.Delivery `json:"delivery"`
	Duplicate bool            `json:"duplicate"`
	RunID     string          `json:"run_id,omitempty"`
	Message   string          `json:"message"`
}

// ReceiveWebhook authenticates the raw body, removes duplicates, records
// the desired state of the pull request and starts the work it implies.
// It is safe to replay: the same delivery and body change nothing twice.
func (e *Engine) ReceiveWebhook(h http.Header, body []byte) (*WebhookResult, error) {
	if len(body) > MaxWebhookBytes {
		return nil, errf(Invalid, "delivery body is larger than %d bytes", MaxWebhookBytes)
	}
	sum := sha256.Sum256(body)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	id, event := first(h, hdrDelivery), first(h, hdrEvent)
	sig := first(h, hdrSignature)
	quarantine := func(kind Kind, why string) (*WebhookResult, error) {
		e.Store.Update(func(st *store.State, now time.Time) error {
			qid := "q-" + digest[7:23]
			if id != "" && len(id) <= 80 {
				qid = "q-" + id
			}
			st.Deliveries[qid] = &store.Delivery{ID: qid, Digest: digest, Event: event, State: "QUARANTINED", Reason: why, At: now}
			st.Count("webhook_quarantined_total", 1)
			st.Emit(now, "webhook", "webhook.quarantined", qid, why)
			return nil
		})
		return nil, errf(kind, "delivery rejected: %s", why)
	}
	want := SignWebhook(e.Cfg.WebhookSecret, body)
	if sig == "" || !hmac.Equal([]byte(sig), []byte(want)) {
		return quarantine(Denied, "signature does not match the raw body")
	}
	if id == "" || len(id) > 80 || strings.ContainsAny(id, "/\\ \t\n") {
		return quarantine(Invalid, "missing or malformed delivery id")
	}
	var p prPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return quarantine(Invalid, "body is not JSON")
	}
	if p.Sequence == 0 {
		if s, err := strconv.ParseInt(h.Get("X-PF-Sequence"), 10, 64); err == nil {
			p.Sequence = s
		}
	}
	pr := p.Number
	if pr == 0 {
		pr = p.PullRequest.Number
	}
	res := &WebhookResult{}
	var dupe bool
	var repoID string
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		if d, ok := st.Deliveries[id]; ok {
			if d.Digest != digest {
				return errf(Conflict, "delivery %s was already received with a different body", id)
			}
			d.Count++
			st.Count("webhook_duplicates_total", 1)
			res.Delivery, res.Duplicate, dupe = d, true, true
			res.Message = "duplicate delivery ignored"
			return nil
		}
		r := findRepo(st, p.Repository.Name)
		if r == nil {
			return errf(NotFound, "no repository named %q is registered", p.Repository.Name)
		}
		repoID = r.ID
		d := &store.Delivery{ID: id, Digest: digest, Event: event, Action: p.Action, RepoID: r.ID, PR: pr,
			Head: p.PullRequest.Head.SHA, Sequence: p.Sequence, State: "ACCEPTED", Count: 1, At: now}
		st.Deliveries[id] = d
		st.Count("webhook_deliveries_total", 1)
		res.Delivery = d
		if event != "pull_request" {
			if event == "push" {
				d.Head = p.After
			}
			return nil
		}
		if pr <= 0 {
			return errf(Invalid, "pull_request delivery without a number")
		}
		key := previewKey(r.ID, pr)
		cur := st.PRs[key]
		if cur != nil && p.Sequence <= cur.Sequence {
			d.State, d.Reason = "STALE", fmt.Sprintf("sequence %d is not newer than %d", p.Sequence, cur.Sequence)
			st.Count("webhook_stale_total", 1)
			res.Message = "older than the state we already have; recorded, nothing changed"
			return nil
		}
		if cur == nil {
			cur = &store.PullRequest{Key: key, RepoID: r.ID, PR: pr}
			st.PRs[key] = cur
		}
		cur.Sequence, cur.UpdatedAt = p.Sequence, now
		switch p.Action {
		case "opened", "reopened", "synchronize":
			if !isSHA(p.PullRequest.Head.SHA) {
				return errf(Invalid, "head sha %q is not a full commit id", p.PullRequest.Head.SHA)
			}
			cur.State, cur.Head, cur.RunID, cur.Status = "open", p.PullRequest.Head.SHA, "", "waiting for a run"
		case "closed":
			cur.State, cur.Status = "closed", "closing preview"
		default:
			d.Reason = "action " + p.Action + " needs no work"
		}
		st.Emit(now, "webhook", "webhook.accepted", id, fmt.Sprintf("%s %s PR %d seq %d", event, p.Action, pr, p.Sequence))
		return nil
	})
	if err != nil {
		return nil, err
	}
	if dupe {
		return res, nil
	}
	if event == "push" && isSHA(p.After) && p.Ref == "refs/heads/main" {
		run, err := e.Submit(repoID, p.After, "push:"+p.After, "webhook")
		if err != nil {
			return res, err
		}
		res.RunID, res.Message = run.ID, "push to main queued run "+run.ID
		return res, nil
	}
	if event == "pull_request" && res.Delivery.State == "ACCEPTED" {
		if err := e.ReconcilePR(previewKey(repoID, pr)); err != nil {
			return res, err
		}
		e.Store.View(func(st *store.State, _ time.Time) error {
			if c := st.PRs[previewKey(repoID, pr)]; c != nil {
				res.RunID, res.Message = c.RunID, c.Status
			}
			return nil
		})
	}
	if res.Message == "" {
		res.Message = "recorded"
	}
	return res, nil
}

func isSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return strings.Trim(s, "0123456789abcdef") == ""
}

// ReconcilePR moves one pull request toward its recorded desired state:
// an open PR gets a run for its head and, once that run succeeds, a preview
// of its "site" artifact; a closed PR loses its preview.
func (e *Engine) ReconcilePR(key string) error {
	var pr store.PullRequest
	var run *store.Run
	var preview *store.Preview
	var repoName string
	if err := e.Store.View(func(st *store.State, _ time.Time) error {
		p, ok := st.PRs[key]
		if !ok {
			return errf(NotFound, "no pull request %s", key)
		}
		pr = *p
		repoName = st.Repos[p.RepoID].Name
		if p.RunID != "" {
			r := *st.Runs[p.RunID]
			run = &r
		}
		if pv := st.Previews[key]; pv != nil {
			c := *pv
			preview = &c
		}
		return nil
	}); err != nil {
		return err
	}
	set := func(runID, status string) {
		e.Store.Update(func(st *store.State, now time.Time) error {
			if p := st.PRs[key]; p != nil && p.Sequence == pr.Sequence {
				if runID != "" {
					p.RunID = runID
				}
				p.Status, p.UpdatedAt = status, now
			}
			return nil
		})
	}
	if pr.State == "closed" {
		if preview != nil && preview.Desired == "OPEN" {
			if _, err := e.ClosePreview(repoName, pr.PR, "webhook"); err != nil {
				set("", "close failed: "+err.Error())
				return err
			}
		}
		set("", "closed; preview removed")
		return nil
	}
	if pr.State != "open" {
		return nil
	}
	if run == nil {
		r, err := e.Submit(repoName, pr.Head, fmt.Sprintf("pr:%d:%s", pr.PR, pr.Head), "webhook")
		if err != nil {
			set("", "run not started: "+err.Error())
			return err
		}
		set(r.ID, "run "+r.ID+" queued for "+pr.Head[:12])
		return nil
	}
	switch {
	case run.State == store.RunSucceeded:
		if preview != nil && preview.Desired == "OPEN" && preview.State == "READY" && len(preview.Gens) > 0 && preview.Gens[len(preview.Gens)-1].RunID == run.ID {
			set("", "preview ready")
			return nil
		}
		if _, err := e.OpenPreview(repoName, pr.PR, run.ID, "site", "webhook"); err != nil {
			set("", "preview failed: "+err.Error())
			return err
		}
		set("", "preview ready")
	case terminalRun(run.State):
		set("", "checks "+strings.ToLower(run.State)+"; no preview")
	default:
		set("", "run "+run.ID+" "+strings.ToLower(run.State))
	}
	return nil
}

// ReconcileAll reconciles every pull request and sweeps expired previews.
func (e *Engine) ReconcileAll() error {
	var keys []string
	e.Store.View(func(st *store.State, _ time.Time) error {
		for k := range st.PRs {
			keys = append(keys, k)
		}
		return nil
	})
	var firstErr error
	for _, k := range keys {
		if err := e.ReconcilePR(k); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if _, err := e.SweepPreviews(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}
