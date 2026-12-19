// Package store keeps PipelineForge's authoritative state.
//
// The full plan uses PostgreSQL with row locks. This build keeps the same
// shape of short, all-or-nothing transactions in one JSON state file:
// every Update takes an exclusive lock file, loads the state, applies the
// change and atomically replaces the file (write temp, fsync, rename). A
// failed change writes nothing. Time comes from the store's clock, which
// plays the role of database time for leases and expiries.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// SchemaVersion of the state file.
const SchemaVersion = 2

// Run states.
const (
	RunQueued    = "QUEUED"
	RunRunning   = "RUNNING"
	RunSucceeded = "SUCCEEDED"
	RunFailed    = "FAILED"
	RunCanceled  = "CANCELED"
)

// Task states.
const (
	TaskBlocked   = "BLOCKED"
	TaskReady     = "READY"
	TaskLeased    = "LEASED"
	TaskRunning   = "RUNNING"
	TaskSucceeded = "SUCCEEDED"
	TaskFailed    = "FAILED"
	TaskCanceled  = "CANCELED"
	TaskLost      = "LOST"
	TaskRetryWait = "RETRY_WAIT"
	TaskSkipped   = "SKIPPED"
)

// Repo is a registered repository.
type Repo struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Path      string    `json:"path"`
	Status    string    `json:"status"` // disabled | enabled
	TrustedBy string    `json:"trusted_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Snapshot is an immutable copy of one commit.
type Snapshot struct {
	ID             string    `json:"id"`
	RepoID         string    `json:"repo_id"`
	Commit         string    `json:"commit"`
	Tree           string    `json:"tree"`
	CommitTime     int64     `json:"commit_time"`
	SourceDigest   string    `json:"source_digest"`
	PipelineDigest string    `json:"pipeline_digest"`
	Files          int       `json:"files"`
	Bytes          int64     `json:"bytes"`
	Dir            string    `json:"dir"` // relative to data dir
	CreatedAt      time.Time `json:"created_at"`
}

// Run is one execution of a compiled graph against a snapshot.
type Run struct {
	ID           string          `json:"id"`
	RepoID       string          `json:"repo_id"`
	SnapshotID   string          `json:"snapshot_id"`
	GraphHash    string          `json:"graph_hash"`
	Graph        json.RawMessage `json:"graph"`
	TriggerKey   string          `json:"trigger_key"`
	State        string          `json:"state"`
	Version      int             `json:"version"`
	RerunOf      string          `json:"rerun_of,omitempty"`
	Source       string          `json:"source,omitempty"` // manual | rerun | pull_request
	PR           int             `json:"pr,omitempty"`
	SubmittedBy  string          `json:"submitted_by,omitempty"`
	SBOM         string          `json:"sbom_digest,omitempty"`
	CancelReason string          `json:"cancel_reason,omitempty"`
	Canceled     bool            `json:"cancel_requested,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
	StartedAt    *time.Time      `json:"started_at,omitempty"`
	FinishedAt   *time.Time      `json:"finished_at,omitempty"`
}

// Task is one job of one run.
type Task struct {
	Key       string            `json:"key"` // runID/node
	RunID     string            `json:"run_id"`
	Node      string            `json:"node"`
	Index     int               `json:"index"` // position in topological order
	SpecHash  string            `json:"spec_hash"`
	Needs     []string          `json:"needs"`
	State     string            `json:"state"`
	Epoch     int               `json:"epoch"`
	Retries   int               `json:"retries"`
	ReadyAt   time.Time         `json:"ready_at"`
	Reason    string            `json:"reason,omitempty"`
	Attempt   string            `json:"active_attempt,omitempty"`
	Outputs   map[string]string `json:"outputs,omitempty"`   // name -> digest, current successful attempt only
	Resources string            `json:"resources,omitempty"` // resource class reserved while active
	Cached    bool              `json:"cached,omitempty"`    // outputs came from a verified cache entry
	Tests     *TestSummary      `json:"tests,omitempty"`     // normalized JUnit counts, when the job reports tests
	UpdatedAt time.Time         `json:"updated_at"`
}

// TestSummary is the normalized result of a JUnit report.
type TestSummary struct {
	Suites   int    `json:"suites"`
	Tests    int    `json:"tests"`
	Failures int    `json:"failures"`
	Errors   int    `json:"errors"`
	Skipped  int    `json:"skipped"`
	TimeMS   int64  `json:"time_ms"`
	Digest   string `json:"report_digest"`
}

// Attempt is one leased try at a task.
type Attempt struct {
	ID         string     `json:"id"`
	TaskKey    string     `json:"task_key"`
	RunID      string     `json:"run_id"`
	Node       string     `json:"node"`
	Epoch      int        `json:"epoch"`
	RunnerID   string     `json:"runner_id"`
	Nonce      string     `json:"nonce"`
	LeaseUntil time.Time  `json:"lease_until"`
	ClaimedAt  time.Time  `json:"claimed_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Outcome    string     `json:"outcome,omitempty"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	Detail     string     `json:"detail,omitempty"`
	LogFile    string     `json:"log_file,omitempty"`
	Cached     bool       `json:"cached,omitempty"`
	CacheKey   string     `json:"cache_key,omitempty"`
	Redactions int        `json:"redactions,omitempty"`
}

// Artifact is a verified, content-addressed blob.
type Artifact struct {
	Digest     string    `json:"digest"`
	Size       int64     `json:"size"`
	MediaType  string    `json:"media_type"`
	VerifiedAt time.Time `json:"verified_at"`
}

// PreviewGen is one provisioned generation of a preview.
type PreviewGen struct {
	Generation int        `json:"generation"`
	Digest     string     `json:"digest"`
	RunID      string     `json:"run_id"`
	Namespace  string     `json:"namespace"`
	UID        string     `json:"uid,omitempty"`
	State      string     `json:"state"` // PENDING | READY | RETIRED | FAILED | CLEANUP_BLOCKED
	CreatedAt  time.Time  `json:"created_at"`
	RetiredAt  *time.Time `json:"retired_at,omitempty"`
}

// Preview is the desired and observed state for one pull request.
type Preview struct {
	Key        string        `json:"key"` // repoID#pr
	RepoID     string        `json:"repo_id"`
	PR         int           `json:"pr"`
	Desired    string        `json:"desired"` // OPEN | CLOSED
	State      string        `json:"state"`   // PROVISIONING | READY | CLOSED | CLEANUP_BLOCKED
	Generation int           `json:"generation"`
	Route      string        `json:"route,omitempty"` // namespace currently routed
	ExpiresAt  time.Time     `json:"expires_at"`
	Gens       []*PreviewGen `json:"generations"`
	UpdatedAt  time.Time     `json:"updated_at"`
}

// Approval binds a reviewer to an exact candidate.
type Approval struct {
	Reviewer      string    `json:"reviewer"`
	CandidateHash string    `json:"candidate_hash"`
	At            time.Time `json:"at"`
	ExpiresAt     time.Time `json:"expires_at"`
}

// Release is a proposed promotion of a run's artifact to staging.
type Release struct {
	ID            string    `json:"id"`
	RunID         string    `json:"run_id"`
	RepoID        string    `json:"repo_id"`
	Artifact      string    `json:"artifact"`
	Digest        string    `json:"digest"`
	CandidateHash string    `json:"candidate_hash"`
	ProposedBy    string    `json:"proposed_by"`
	State         string    `json:"state"` // PROPOSED | APPROVED | DEPLOYED | SUPERSEDED | FAILED | INVALIDATED
	Approval      *Approval `json:"approval,omitempty"`
	FailReason    string    `json:"fail_reason,omitempty"`
	Gate          []string  `json:"gate,omitempty"` // release policy checks that passed
	Generation    int       `json:"staging_generation,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// Staging is the single controlled staging environment.
type Staging struct {
	Generation int             `json:"generation"`
	Digest     string          `json:"digest,omitempty"`
	ReleaseID  string          `json:"release_id,omitempty"`
	Previous   string          `json:"previous_digest,omitempty"`
	PrevRel    string          `json:"previous_release_id,omitempty"`
	Health     string          `json:"health,omitempty"` // HEALTHY | DEGRADED
	History    []StagingChange `json:"history,omitempty"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// StagingChange is one entry of staging's append-only history.
type StagingChange struct {
	Generation int       `json:"generation"`
	Digest     string    `json:"digest"`
	ReleaseID  string    `json:"release_id,omitempty"`
	Kind       string    `json:"kind"` // deploy | rollback | failed
	Actor      string    `json:"actor"`
	Detail     string    `json:"detail,omitempty"`
	At         time.Time `json:"at"`
}

// User is a local identity with a role and optional repository grants.
type User struct {
	Name      string    `json:"name"`
	Role      string    `json:"role"`            // admin | maintainer | reviewer | operator | viewer
	Repos     []string  `json:"repos,omitempty"` // repository IDs; empty means all repositories
	TokenHash string    `json:"token_hash,omitempty"`
	TokenID   string    `json:"token_id,omitempty"`
	Disabled  bool      `json:"disabled,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Delivery is one received webhook delivery.
type Delivery struct {
	ID       string    `json:"id"`
	Digest   string    `json:"digest"`
	Event    string    `json:"event"`
	Action   string    `json:"action"`
	RepoID   string    `json:"repo_id"`
	PR       int       `json:"pr"`
	Head     string    `json:"head"`
	Sequence int64     `json:"sequence"`
	State    string    `json:"state"` // ACCEPTED | STALE | QUARANTINED
	Reason   string    `json:"reason,omitempty"`
	Count    int       `json:"count"` // identical replays seen
	At       time.Time `json:"at"`
}

// PullRequest is the provider-authoritative desired state of one PR.
type PullRequest struct {
	Key       string    `json:"key"` // repoID#pr
	RepoID    string    `json:"repo_id"`
	PR        int       `json:"pr"`
	State     string    `json:"state"` // open | closed
	Head      string    `json:"head"`
	Sequence  int64     `json:"sequence"`
	RunID     string    `json:"run_id,omitempty"`
	Status    string    `json:"status"` // the reconciler's last verdict, in words
	UpdatedAt time.Time `json:"updated_at"`
}

// InfraReview binds a reviewer to the exact hash of a protected plan.
type InfraReview struct {
	PlanHash  string    `json:"plan_hash"`
	Module    string    `json:"module"`
	Context   string    `json:"context"`
	Reviewer  string    `json:"reviewer"`
	At        time.Time `json:"at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Event is an append-only audit and outbox record.
type Event struct {
	Seq    int64     `json:"seq"`
	At     time.Time `json:"at"`
	Actor  string    `json:"actor"`
	Type   string    `json:"type"`
	Entity string    `json:"entity"`
	Detail string    `json:"detail,omitempty"`
}

// State is the whole authoritative state.
type State struct {
	Schema    int                  `json:"schema"`
	Seq       int64                `json:"seq"`
	RepoTurn  string               `json:"repo_turn,omitempty"` // fair-queue cursor
	Repos     map[string]*Repo     `json:"repos"`
	Snapshots map[string]*Snapshot `json:"snapshots"`
	Runs      map[string]*Run      `json:"runs"`
	Tasks     map[string]*Task     `json:"tasks"`
	Attempts  map[string]*Attempt  `json:"attempts"`
	Artifacts map[string]*Artifact `json:"artifacts"`
	Previews  map[string]*Preview  `json:"previews"`
	Releases  map[string]*Release  `json:"releases"`
	Staging   *Staging             `json:"staging"`
	Events    []*Event             `json:"events"`

	Users      map[string]*User        `json:"users"`
	Deliveries map[string]*Delivery    `json:"deliveries"`
	PRs        map[string]*PullRequest `json:"pull_requests"`
	Infra      map[string]*InfraReview `json:"infra_reviews"`
	Counters   map[string]int64        `json:"counters"`
}

func (s *State) fill() {
	if s.Staging == nil {
		s.Staging = &Staging{}
	}
	for _, m := range []*map[string]*User{&s.Users} {
		if *m == nil {
			*m = map[string]*User{}
		}
	}
	if s.Deliveries == nil {
		s.Deliveries = map[string]*Delivery{}
	}
	if s.PRs == nil {
		s.PRs = map[string]*PullRequest{}
	}
	if s.Infra == nil {
		s.Infra = map[string]*InfraReview{}
	}
	if s.Counters == nil {
		s.Counters = map[string]int64{}
	}
}

// Count adds n to a named counter (metrics that must survive restarts).
func (s *State) Count(name string, n int64) { s.Counters[name] += n }

func newState() *State {
	return &State{
		Schema: SchemaVersion, Repos: map[string]*Repo{}, Snapshots: map[string]*Snapshot{},
		Runs: map[string]*Run{}, Tasks: map[string]*Task{}, Attempts: map[string]*Attempt{},
		Artifacts: map[string]*Artifact{}, Previews: map[string]*Preview{}, Releases: map[string]*Release{},
		Staging: &Staging{},
	}
}

func newFilledState() *State {
	st := newState()
	st.fill()
	return st
}

// NextID returns a new sequential ID with a prefix.
func (s *State) NextID(prefix string) string {
	s.Seq++
	return fmt.Sprintf("%s_%06d", prefix, s.Seq)
}

// Emit appends an event.
func (s *State) Emit(at time.Time, actor, typ, entity, detail string) {
	s.Seq++
	s.Events = append(s.Events, &Event{Seq: s.Seq, At: at, Actor: actor, Type: typ, Entity: entity, Detail: detail})
}

// Store is the state file plus its lock and clock.
type Store struct {
	Dir   string
	mu    sync.Mutex
	clock func() time.Time
	skew  time.Duration
}

// Open opens (or creates) a store in dir.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{Dir: dir, clock: time.Now}
	if _, err := os.Stat(s.statePath()); errors.Is(err, os.ErrNotExist) {
		// Create the first state under the lock, so two processes opening
		// a new data folder at once cannot overwrite each other's work.
		unlock, err := s.lock()
		if err != nil {
			return nil, err
		}
		defer unlock()
		if _, err := os.Stat(s.statePath()); errors.Is(err, os.ErrNotExist) {
			if err := s.write(newFilledState()); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}

// SetClock replaces the clock (tests).
func (s *Store) SetClock(f func() time.Time) { s.clock = f }

// Advance moves the store clock forward. The demo uses it to show lease
// expiry and backoff without waiting.
func (s *Store) Advance(d time.Duration) { s.mu.Lock(); s.skew += d; s.mu.Unlock() }

// Now is the authoritative time used for leases and expiries.
func (s *Store) Now() time.Time { return s.clock().Add(s.skew).UTC().Truncate(time.Millisecond) }

func (s *Store) statePath() string { return filepath.Join(s.Dir, "state.json") }
func (s *Store) lockPath() string  { return filepath.Join(s.Dir, "state.lock") }

// ErrBusy means another process held the lock too long.
var ErrBusy = errors.New("state is locked by another process")

func (s *Store) lock() (func(), error) {
	s.mu.Lock()
	deadline := time.Now().Add(10 * time.Second)
	for {
		f, err := os.OpenFile(s.lockPath(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintf(f, "%d %d\n", os.Getpid(), time.Now().UnixNano())
			f.Close()
			return func() { os.Remove(s.lockPath()); s.mu.Unlock() }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			s.mu.Unlock()
			return nil, err
		}
		// Break a lock left by a crashed process after 30 seconds.
		if st, err := os.Stat(s.lockPath()); err == nil && time.Since(st.ModTime()) > 30*time.Second {
			os.Remove(s.lockPath())
			continue
		}
		if time.Now().After(deadline) {
			s.mu.Unlock()
			return nil, ErrBusy
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (s *Store) read() (*State, error) {
	b, err := os.ReadFile(s.statePath())
	if err != nil {
		return nil, err
	}
	st := newState()
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("state file is damaged: %w", err)
	}
	switch st.Schema {
	case SchemaVersion:
	case 1:
		// Schema 1 (the first beta) only lacks the new collections. Keep a
		// copy of the old file before the first write in the new format.
		bak := filepath.Join(s.Dir, "state.v1.json.bak")
		if _, err := os.Stat(bak); errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(bak, b, 0o600); err != nil {
				return nil, fmt.Errorf("backing up schema 1 state: %w", err)
			}
		}
		st.Schema = SchemaVersion
	default:
		return nil, fmt.Errorf("state schema %d is not supported by this build (want %d)", st.Schema, SchemaVersion)
	}
	st.fill()
	return st, nil
}

func (s *Store) write(st *State) error {
	b, err := json.MarshalIndent(st, "", " ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.Dir, "state.json.tmp.*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	f.Close()
	return os.Rename(tmp, s.statePath())
}

// Update runs fn as one transaction. If fn returns an error nothing is written.
func (s *Store) Update(fn func(st *State, now time.Time) error) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	st, err := s.read()
	if err != nil {
		return err
	}
	if err := fn(st, s.Now()); err != nil {
		return err
	}
	return s.write(st)
}

// View runs fn against a consistent read of the state.
func (s *Store) View(fn func(st *State, now time.Time) error) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	st, err := s.read()
	unlock()
	if err != nil {
		return err
	}
	return fn(st, s.Now())
}
