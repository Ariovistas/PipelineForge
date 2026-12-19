// Package api serves PipelineForge's HTTP API (v1) and the operator web
// workspace.
//
// By default it binds to loopback only. Every /v1 route needs a bearer
// token: either the one-time bootstrap token printed at start-up (an
// administrator) or a per-user token issued with `pfctl user token`.
// Routes check the caller's role and, for repository actions, its
// repository grants. Errors are RFC 9457 problem objects. Webhooks are the
// one exception to bearer auth: they are authenticated by an HMAC over the
// raw body.
package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"time"

	"pipelineforge/internal/engine"
	"pipelineforge/internal/store"
)

//go:embed all:ui
var ui embed.FS

// Server is the HTTP handler set.
type Server struct {
	E     *engine.Engine
	Token string // bootstrap administrator token
}

// New returns a server with a fresh random bootstrap token.
func New(e *engine.Engine) *Server {
	b := make([]byte, 16)
	rand.Read(b)
	return &Server{E: e, Token: "pfb_" + hex.EncodeToString(b)}
}

// Options configure Serve.
type Options struct {
	Addr        string
	AllowRemote bool          // bind a non-loopback address (containers); keep behind a proxy
	Token       string        // fixed bootstrap token; random when empty
	Worker      bool          // run the scheduler, workers and reconcilers in-process
	Tick        time.Duration // reconcile interval for the in-process loop
	Out         io.Writer
}

// ListenAndServe serves on a loopback address until ctx ends.
func ListenAndServe(ctx context.Context, e *engine.Engine, addr string, out io.Writer) error {
	return Serve(ctx, e, Options{Addr: addr, Out: out})
}

// Serve runs the server (and optionally the in-process worker loop).
func Serve(ctx context.Context, e *engine.Engine, o Options) error {
	host, _, err := net.SplitHostPort(o.Addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); !o.AllowRemote && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("refusing to listen on %s: the API binds to loopback unless --allow-remote is given", o.Addr)
	}
	s := New(e)
	if o.Token != "" {
		if len(o.Token) < 24 {
			return errors.New("a fixed bootstrap token must be at least 24 characters")
		}
		s.Token = o.Token
	}
	ln, err := net.Listen("tcp", o.Addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second}
	if o.Out == nil {
		o.Out = io.Discard
	}
	fmt.Fprintf(o.Out, "PipelineForge API and operator workspace on http://%s\nOpen: http://%s/#token=%s\n", ln.Addr(), ln.Addr(), s.Token)
	if o.Worker {
		fmt.Fprintln(o.Out, "In-process scheduler, worker and reconcilers: on")
		go Loop(ctx, e, o.Tick, o.Out)
	}
	fmt.Fprintln(o.Out, "(Ctrl+C to stop)")
	go func() { <-ctx.Done(); srv.Close() }()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Loop reaps leases, runs ready work, reconciles pull requests and sweeps
// expired previews until ctx ends.
func Loop(ctx context.Context, e *engine.Engine, tick time.Duration, out io.Writer) {
	if tick <= 0 {
		tick = time.Second
	}
	w := &engine.Worker{E: e, RunnerID: "runner-serve-1", Out: out}
	for ctx.Err() == nil {
		if err := w.RunUntilIdle(ctx); err != nil && ctx.Err() == nil {
			fmt.Fprintf(out, "worker: %v\n", err)
		}
		if err := e.ReconcileAll(); err != nil && ctx.Err() == nil {
			fmt.Fprintf(out, "reconcile: %v\n", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(tick):
		}
	}
}

type handler func(w http.ResponseWriter, r *http.Request, p *engine.Principal) error

// Handler returns the routed handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(ui, "ui")
	mux.Handle("GET /", s.headers(spa(sub)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, map[string]string{"status": "ok"}) })
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.Handle("POST /v1/webhooks", s.headers(http.HandlerFunc(s.webhook)))

	v := func(pattern string, a engine.Action, h handler) { mux.Handle(pattern, s.auth(a, h)) }
	v("GET /metrics", engine.ActView, s.metrics)
	v("GET /v1/me", engine.ActView, s.me)
	v("GET /v1/overview", engine.ActView, s.overview)
	v("GET /v1/repos", engine.ActView, s.repos)
	v("GET /v1/runs", engine.ActView, s.listRuns)
	v("POST /v1/runs", engine.ActRunSubmit, s.submit)
	v("GET /v1/runs/{id}", engine.ActView, s.runDetail)
	v("POST /v1/runs/{id}/cancel", engine.ActRunCancel, s.cancel)
	v("POST /v1/runs/{id}/rerun", engine.ActRunSubmit, s.rerun)
	v("GET /v1/runs/{id}/sbom", engine.ActView, s.sbom)
	v("GET /v1/evidence/{id}", engine.ActView, s.evidence)
	v("GET /v1/attempts/{id}/logs", engine.ActView, s.logs)
	v("GET /v1/attempts/{id}/log-records", engine.ActView, s.logRecords)
	v("GET /v1/attempts/{id}/log-stream", engine.ActView, s.logStream)
	v("POST /v1/pipelines/validate", engine.ActView, s.validate)
	v("GET /v1/previews", engine.ActView, s.previews)
	v("POST /v1/previews/{repo}/{pr}/close", engine.ActPreviewManage, s.closePreview)
	v("GET /v1/pull-requests", engine.ActView, s.pullRequests)
	v("GET /v1/deliveries", engine.ActView, s.deliveries)
	v("GET /v1/releases", engine.ActView, s.releases)
	v("POST /v1/releases", engine.ActReleasePropose, s.propose)
	v("POST /v1/releases/{id}/approve", engine.ActReleaseApprove, s.approve)
	v("POST /v1/releases/{id}/deploy", engine.ActReleaseDeploy, s.deploy)
	v("GET /v1/staging", engine.ActView, s.staging)
	v("POST /v1/staging/rollback", engine.ActReleaseDeploy, s.rollback)
	v("GET /v1/events", engine.ActView, s.events)
	v("GET /v1/admin/roles", engine.ActView, s.roles)
	v("GET /v1/admin/users", engine.ActUserManage, s.users)
	v("POST /v1/admin/users", engine.ActUserManage, s.addUser)
	v("POST /v1/admin/users/{name}/token", engine.ActUserManage, s.issueToken)
	v("POST /v1/admin/users/{name}/disable", engine.ActUserManage, s.disableUser)
	v("GET /v1/admin/cache", engine.ActAdmin, s.cacheStats)
	v("GET /v1/admin/gc-plan", engine.ActAdmin, s.gcPlan)
	v("GET /previews/{repo}/{pr}/", engine.ActView, s.previewFiles)
	v("GET /staging/", engine.ActView, s.stagingFiles)
	return mux
}

// spa serves the built workspace; unknown paths fall back to index.html.
func spa(sub fs.FS) http.Handler {
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p != "" {
			if f, err := sub.Open(p); err == nil {
				f.Close()
				if strings.HasPrefix(p, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, r)
				return
			}
			if strings.HasPrefix(p, "v1/") || strings.Contains(p, ".") {
				http.NotFound(w, r)
				return
			}
		}
		b, err := fs.ReadFile(sub, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(b)
	})
}

func (s *Server) headers(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-src 'self'; frame-ancestors 'self'")
		h.ServeHTTP(w, r)
	})
}

// principal maps the request's credentials to a caller, or nil.
func (s *Server) principal(r *http.Request) *engine.Principal {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if tok == "" && r.Method == http.MethodGet {
		// EventSource and preview frames cannot send headers.
		tok = r.URL.Query().Get("token")
	}
	if tok == "" {
		return nil
	}
	if s.Token != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.Token)) == 1 {
		return &engine.Principal{Name: "bootstrap-admin", Role: "admin", Via: "bootstrap"}
	}
	if s.E == nil {
		return nil
	}
	return s.E.Authenticate(tok)
}

func (s *Server) auth(a engine.Action, f handler) http.Handler {
	return s.headers(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := s.principal(r)
		if p == nil {
			problem(w, r, http.StatusUnauthorized, "unauthenticated", "a valid bearer token is required")
			return
		}
		if !p.Can(a, "") {
			s.E.Authorize(p, a, "") // audits the denial
			problem(w, r, http.StatusForbidden, "denied", fmt.Sprintf("%s (%s) may not %s", p.Name, p.Role, a))
			return
		}
		if r.Method != http.MethodGet {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		}
		if err := f(w, r, p); err != nil {
			fail(w, r, err)
		}
	}))
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	status, code := http.StatusInternalServerError, "internal"
	switch engine.KindOf(err) {
	case engine.Invalid:
		status, code = http.StatusBadRequest, "invalid"
	case engine.NotFound:
		status, code = http.StatusNotFound, "not_found"
	case engine.Denied:
		status, code = http.StatusForbidden, "denied"
	case engine.Conflict:
		status, code = http.StatusConflict, "version_conflict"
	case engine.Quota:
		status, code = http.StatusTooManyRequests, "quota"
	case engine.Unavailable:
		status, code = http.StatusServiceUnavailable, "dependency_unavailable"
	case engine.Verify:
		status, code = http.StatusUnprocessableEntity, "verification_failed"
	}
	if errors.Is(err, store.ErrBusy) {
		status, code = http.StatusServiceUnavailable, "dependency_unavailable"
	}
	problem(w, r, status, code, err.Error())
}

func problem(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	b := make([]byte, 6)
	rand.Read(b)
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{
		"type": "about:blank", "title": http.StatusText(status), "status": status, "code": code,
		"detail": detail, "instance": r.URL.Path, "correlation_id": hex.EncodeToString(b),
	})
}

func writeJSON(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(v)
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return &engine.Error{Kind: engine.Invalid, Msg: "request body is not valid JSON for this route: " + err.Error()}
	}
	return nil
}

func invalid(format string, a ...any) error {
	return &engine.Error{Kind: engine.Invalid, Msg: fmt.Sprintf(format, a...)}
}
