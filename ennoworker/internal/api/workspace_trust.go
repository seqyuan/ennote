package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
)

// errTrustStoreUnwired fails the grant closed when the server was constructed
// without a TrustStore, the same discipline createProject applies to RuntimeHome.
var errTrustStoreUnwired = errors.New("workspace trust store is not configured")

// workspaceTrust is the answer to a trust grant: the pinned config digest the
// operator can read back and compare against the file they approved.
type workspaceTrust struct {
	WorkspaceID          string    `json:"workspaceId"`
	CanonicalRoot        string    `json:"canonicalRoot"`
	ApprovedConfigDigest string    `json:"approvedConfigDigest"`
	TrustedAt            time.Time `json:"trustedAt"`
}

// trustProjectWorkspace re-grants trust for a project workspace, pinning the
// current .ennote/config.json content. This is the only production entry to
// TrustStore.Trust: the run-time guard fails closed when the config drifts from
// the pinned digest, and without this route the only recovery was hand-editing
// trusted-workspaces.json and recomputing the canonical-JSON sha256 by hand.
// A legacy record (no pinned digest) is re-pinned the same way, so an upgraded
// workspace recovers through the same action.
func (s *Server) trustProjectWorkspace(w http.ResponseWriter, r *http.Request) {
	record, _, ok := s.workspaceForProject(w, r)
	if !ok {
		return
	}
	if s.Trust == nil {
		writeInternal(w, r, errTrustStoreUnwired)
		return
	}
	canonicalRoot, err := workspace.CanonicalWorkspaceRoot(record.HostPath)
	if err != nil {
		writeError(w, r, http.StatusConflict, "workspace_unavailable", err.Error(), true)
		return
	}
	if err := s.Trust.Trust(record.ID, canonicalRoot); err != nil {
		writeError(w, r, http.StatusConflict, "workspace_config_invalid", err.Error(), false)
		return
	}
	pinned, err := s.Trust.Record(record.ID, canonicalRoot)
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	answer := workspaceTrust{WorkspaceID: record.ID, CanonicalRoot: canonicalRoot}
	if pinned != nil {
		answer.ApprovedConfigDigest = pinned.ApprovedConfigDigest
		answer.TrustedAt = pinned.TrustedAt
	}
	writeData(w, http.StatusOK, answer)
}
