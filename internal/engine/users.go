package engine

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"pipelineforge/internal/store"
)

// Roles, from most to least powerful.
var Roles = []string{"admin", "maintainer", "reviewer", "operator", "viewer"}

// Action is something a user can be allowed to do.
type Action string

// Actions checked by the API and CLI.
const (
	ActView           Action = "view"
	ActRunSubmit      Action = "run.submit"
	ActRunCancel      Action = "run.cancel"
	ActPreviewManage  Action = "preview.manage"
	ActReleasePropose Action = "release.propose"
	ActReleaseApprove Action = "release.approve"
	ActReleaseDeploy  Action = "release.deploy"
	ActRepoManage     Action = "repo.manage"
	ActUserManage     Action = "user.manage"
	ActAdmin          Action = "admin.operate" // backup, gc, metrics detail
)

// permissions maps each action to the roles allowed to take it. Reviewers
// can approve but not deploy; operators can deploy and roll back an
// approved release but never approve one; viewers only read.
var permissions = map[Action][]string{
	ActView:           {"admin", "maintainer", "reviewer", "operator", "viewer"},
	ActRunSubmit:      {"admin", "maintainer"},
	ActRunCancel:      {"admin", "maintainer", "operator"},
	ActPreviewManage:  {"admin", "maintainer"},
	ActReleasePropose: {"admin", "maintainer"},
	ActReleaseApprove: {"admin", "reviewer"},
	ActReleaseDeploy:  {"admin", "operator"},
	ActRepoManage:     {"admin"},
	ActUserManage:     {"admin"},
	ActAdmin:          {"admin", "operator"},
}

// Permissions returns a copy of the role matrix for docs and the UI.
func Permissions() map[string][]string {
	out := map[string][]string{}
	for a, r := range permissions {
		out[string(a)] = append([]string{}, r...)
	}
	return out
}

// Principal is an authenticated caller.
type Principal struct {
	Name  string   `json:"name"`
	Role  string   `json:"role"`
	Repos []string `json:"repos,omitempty"`
	Via   string   `json:"via"` // token | bootstrap | local
}

// LocalOperator is the identity of someone with the data directory on
// disk (the CLI). Filesystem access to the data directory already implies
// full control, so it acts as an administrator.
var LocalOperator = &Principal{Name: "local-operator", Role: "admin", Via: "local"}

// Can reports whether p may take action a, optionally on repoID.
func (p *Principal) Can(a Action, repoID string) bool {
	if p == nil {
		return false
	}
	ok := false
	for _, r := range permissions[a] {
		if r == p.Role {
			ok = true
		}
	}
	if !ok {
		return false
	}
	if repoID == "" || len(p.Repos) == 0 {
		return true
	}
	for _, r := range p.Repos {
		if r == repoID {
			return true
		}
	}
	return false
}

// Authorize returns a Denied error when p may not take a.
func (e *Engine) Authorize(p *Principal, a Action, repoID string) error {
	if p.Can(a, repoID) {
		return nil
	}
	name := "anonymous"
	if p != nil {
		name = p.Name + " (" + p.Role + ")"
	}
	e.audit(name, "auth.denied", string(a), repoID)
	return errf(Denied, "%s may not %s", name, a)
}

func tokenHash(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return "sha256:" + hex.EncodeToString(h[:])
}

// AddUser creates a user with no token.
func (e *Engine) AddUser(name, role string, repos []string, actor string) (*store.User, error) {
	if !slug(name) {
		return nil, errf(Invalid, "user name %q must be a lowercase slug", name)
	}
	if _, ok := permissionsRole(role); !ok {
		return nil, errf(Invalid, "role must be one of %s", strings.Join(Roles, ", "))
	}
	var out *store.User
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		if _, ok := st.Users[name]; ok {
			return errf(Conflict, "user %s already exists", name)
		}
		var ids []string
		for _, ref := range repos {
			r := findRepo(st, ref)
			if r == nil {
				return errf(NotFound, "no repository %q", ref)
			}
			ids = append(ids, r.ID)
		}
		sort.Strings(ids)
		u := &store.User{Name: name, Role: role, Repos: ids, CreatedAt: now}
		st.Users[name] = u
		st.Emit(now, actor, "user.added", name, role)
		out = u
		return nil
	})
	return out, err
}

func permissionsRole(role string) (string, bool) {
	for _, r := range Roles {
		if r == role {
			return r, true
		}
	}
	return "", false
}

// IssueToken replaces a user's API token. Only its hash is stored; the
// token is shown once.
func (e *Engine) IssueToken(name, actor string) (string, error) {
	b := make([]byte, 20)
	rand.Read(b)
	tok := "pft_" + hex.EncodeToString(b)
	err := e.Store.Update(func(st *store.State, now time.Time) error {
		u, ok := st.Users[name]
		if !ok {
			return errf(NotFound, "no user %q", name)
		}
		if u.Disabled {
			return errf(Denied, "user %s is disabled", name)
		}
		u.TokenHash, u.TokenID = tokenHash(tok), tok[:12]
		st.Emit(now, actor, "user.token_issued", name, u.TokenID+"...")
		return nil
	})
	if err != nil {
		return "", err
	}
	return tok, nil
}

// DisableUser revokes a user's access at once.
func (e *Engine) DisableUser(name, actor string) error {
	return e.Store.Update(func(st *store.State, now time.Time) error {
		u, ok := st.Users[name]
		if !ok {
			return errf(NotFound, "no user %q", name)
		}
		u.Disabled, u.TokenHash = true, ""
		st.Emit(now, actor, "user.disabled", name, "")
		return nil
	})
}

// Authenticate maps a bearer token to a principal.
func (e *Engine) Authenticate(tok string) *Principal {
	if !strings.HasPrefix(tok, "pft_") {
		return nil
	}
	want := tokenHash(tok)
	var p *Principal
	e.Store.View(func(st *store.State, _ time.Time) error {
		for _, u := range st.Users {
			if !u.Disabled && u.TokenHash != "" && subtle.ConstantTimeCompare([]byte(u.TokenHash), []byte(want)) == 1 {
				p = &Principal{Name: u.Name, Role: u.Role, Repos: u.Repos, Via: "token"}
			}
		}
		return nil
	})
	return p
}
