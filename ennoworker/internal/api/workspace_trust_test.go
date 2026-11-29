package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// trustFixture wires a trust store onto the write fixture and returns the
// workspace's canonical root so a test can place a config and read its digest.
func trustFixture(t *testing.T) (*Server, http.Handler, string, string) {
	t.Helper()
	server, handler, projectID := writeFixture(t)
	store, err := workspace.NewTrustStore(t.TempDir())
	require.NoError(t, err)
	server.Trust = store
	record, err := server.Projects.FindWorkspaceByProjectID(t.Context(), projectID)
	require.NoError(t, err)
	require.NotNil(t, record)
	root, err := workspace.CanonicalWorkspaceRoot(record.HostPath)
	require.NoError(t, err)
	return server, handler, projectID, root
}

func writeWorkspaceConfig(t *testing.T, root, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".ennote"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".ennote", "config.json"), []byte(body), 0o644))
}

func trustAnswer(t *testing.T, handler http.Handler, projectID string) workspaceTrust {
	t.Helper()
	rec := request(t, handler, http.MethodPost, "/v1/projects/"+projectID+"/workspace/trust", nil, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var answer workspaceTrust
	decodeData(t, rec, &answer)
	return answer
}

func TestTrustProjectWorkspacePinsAndRePinsCurrentConfig(t *testing.T) {
	_, handler, projectID, root := trustFixture(t)
	writeWorkspaceConfig(t, root, `{"hooks":[]}`)

	first := trustAnswer(t, handler, projectID)
	want, err := workspace.WorkspaceConfigDigest(root)
	require.NoError(t, err)
	assert.Equal(t, want, first.ApprovedConfigDigest)
	assert.NotEmpty(t, first.TrustedAt)

	// Editing the config and re-approving pins the new content: this is the
	// recovery path the run-time drift guard points at.
	writeWorkspaceConfig(t, root, `{"hooks":[{"event":"stop"}]}`)
	second := trustAnswer(t, handler, projectID)
	wantAgain, err := workspace.WorkspaceConfigDigest(root)
	require.NoError(t, err)
	assert.Equal(t, wantAgain, second.ApprovedConfigDigest)
	assert.NotEqual(t, first.ApprovedConfigDigest, second.ApprovedConfigDigest)
}

func TestTrustProjectWorkspaceFailsClosedWithoutTrustStore(t *testing.T) {
	server, handler, projectID := writeFixture(t)
	server.Trust = nil
	rec := request(t, handler, http.MethodPost, "/v1/projects/"+projectID+"/workspace/trust", nil, true)
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "internal_error")
}

func TestTrustProjectWorkspaceRefusesMalformedConfig(t *testing.T) {
	_, handler, projectID, root := trustFixture(t)
	writeWorkspaceConfig(t, root, `{not json`)
	rec := request(t, handler, http.MethodPost, "/v1/projects/"+projectID+"/workspace/trust", nil, true)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "workspace_config_invalid")
}

func TestTrustProjectWorkspaceRePinsLegacyRecord(t *testing.T) {
	server, handler, projectID, root := trustFixture(t)
	record, err := server.Projects.FindWorkspaceByProjectID(t.Context(), projectID)
	require.NoError(t, err)
	writeWorkspaceConfig(t, root, `{"hooks":[]}`)

	// A pre-pinning grant: the record exists but approves no config digest.
	legacy := []workspace.TrustRecord{{WorkspaceID: record.ID, CanonicalRoot: root}}
	encoded, err := json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(server.Trust.Path(), encoded, 0o600))

	answer := trustAnswer(t, handler, projectID)
	want, err := workspace.WorkspaceConfigDigest(root)
	require.NoError(t, err)
	assert.Equal(t, want, answer.ApprovedConfigDigest)
}
