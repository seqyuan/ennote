package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/store"
)

type requestOwner struct {
	kind string
	id   string
}

// ErrSessionScopeRequired reports a Session-owned route whose Session is not
// addressable: the request cannot be scoped, so it must not reach a handler that
// writes through a Session database.
var ErrSessionScopeRequired = errors.New("session scope is required")

func (s *Server) scopeForRequest(r *http.Request) (*Server, error) {
	owner, err := ownerFromRequest(r)
	if err != nil {
		return nil, err
	}
	if owner == nil {
		return s, nil
	}
	var (
		db        *sql.DB
		sessionID string
	)
	if owner.kind == "session" {
		sessionID = owner.id
		db, err = s.SessionStores.OpenSession(r.Context(), owner.id)
	} else {
		db, sessionID, err = s.SessionStores.OpenByResource(r.Context(), owner.kind, owner.id)
	}
	if err != nil {
		if owner.kind == "session" {
			// An invalid or missing Session id is a client error (404), not an
			// internal failure. Owner routing must fail closed for unknown ids.
			return nil, fmt.Errorf("%w: session %s", store.ErrSessionNotFound, owner.id)
		}
		return nil, err
	}
	return s.withSessionDB(db, sessionID), nil
}

// ownerFromRequest resolves the Session, or the Session-owned resource, that a
// request must run against. The path names it for every route but one: the
// project-level attachment upload, whose Session travels as a query parameter.
//
// That asymmetry is deliberate. This wrapper is the single place that binds a
// Session database, and it runs before the handler, so it cannot read a
// multipart body to find out which Session the body names — consuming the body
// here would leave the handler nothing to parse. A missing parameter is
// therefore a client error, never an unscoped fallthrough: the fallthrough would
// hand the upload the process-wide Artifacts Service, whose database is nil.
func ownerFromRequest(r *http.Request) (*requestOwner, error) {
	if owner := ownerFromPath(r.URL.Path); owner != nil {
		return owner, nil
	}
	if !isProjectAttachmentPath(r.URL.Path) {
		return nil, nil
	}
	sessionID := strings.TrimSpace(r.URL.Query().Get("sessionId"))
	if sessionID == "" {
		return nil, fmt.Errorf("%w: %s requires a sessionId query parameter", ErrSessionScopeRequired, r.URL.Path)
	}
	return &requestOwner{kind: "session", id: sessionID}, nil
}

// isProjectAttachmentPath matches Project-level paths whose rows live in a
// Session's database: /v1/projects/{projectID}/attachments/…
func isProjectAttachmentPath(path string) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	return len(parts) >= 4 && parts[0] == "v1" && parts[1] == "projects" && parts[3] == "attachments"
}

func ownerFromPath(path string) *requestOwner {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 3 || parts[0] != "v1" {
		return nil
	}
	kinds := map[string]string{
		"sessions": "session", "runs": "run", "delegations": "delegation_group",
		"delegation-handles": "delegation_handle", "delegation-items": "delegation_item",
		"delegation-approvals": "delegation_approval", "approval-requests": "approval",
		"compactions": "compaction", "attention": "attention",
	}
	if kind := kinds[parts[1]]; kind != "" {
		return &requestOwner{kind: kind, id: parts[2]}
	}
	if len(parts) >= 6 && parts[1] == "projects" && parts[3] == "agent-flows" && parts[4] == "runs" {
		return &requestOwner{kind: "flow_run", id: parts[5]}
	}
	return nil
}

func (s *Server) withSessionDB(db *sql.DB, sessionID string) *Server {
	clone := *s
	clone.DB = db
	// Keep both the scoped DB and the manager: session-level writes (rename,
	// archive/restore) must still invalidate the manager's per-project list
	// cache, which lives on SessionStores, not on the scoped database.
	clone.Sessions = &store.SessionRepo{DB: db, Files: s.SessionStores}
	if s.Branches != nil {
		value := *s.Branches
		value.DB = db
		clone.Branches = &value
	}
	if s.Messages != nil {
		value := *s.Messages
		value.DB = db
		clone.Messages = &value
	}
	if s.Compactions != nil {
		value := *s.Compactions
		value.DB = db
		clone.Compactions = &value
	}
	if s.Approvals != nil {
		value := *s.Approvals
		value.DB = db
		clone.Approvals = &value
	}
	if s.StandingApprovals != nil {
		value := *s.StandingApprovals
		value.DB = db
		clone.StandingApprovals = &value
	}
	if s.Delegations != nil {
		value := *s.Delegations
		value.DB = db
		clone.Delegations = &value
	}
	if s.DelegationApprovals != nil {
		value := *s.DelegationApprovals
		value.DB = db
		clone.DelegationApprovals = &value
	}
	if s.Attention != nil {
		value := *s.Attention
		value.DB = db
		clone.Attention = &value
	}
	if s.Runs != nil {
		value := *s.Runs
		value.DB = db
		clone.Runs = &value
	}
	if s.Queue != nil {
		value := *s.Queue
		value.DB = db
		clone.Queue = &value
	}
	if s.Events != nil {
		value := *s.Events
		value.DB = db
		clone.Events = &value
	}
	if s.Artifacts != nil {
		root := s.Artifacts.Root
		if s.SessionStores != nil && sessionID != "" {
			if path, err := s.SessionStores.SessionPath(sessionID); err == nil {
				root = filepath.Join(path, "artifacts")
			}
		}
		clone.Artifacts = s.Artifacts.ForScope(db, root)
	}
	if s.MCP != nil {
		mcp := *s.MCP
		if s.MCP.Runs != nil {
			value := *s.MCP.Runs
			value.DB = db
			mcp.Runs = &value
		}
		clone.MCP = &mcp
	}
	return &clone
}
