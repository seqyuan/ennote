package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/seqyuan/ennote/ennoworker/internal/artifacts"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// The image upload is the only Project-level write whose row and bytes live in a
// Session database, so the Session arrives as a query parameter and the request
// scope — not the handler — binds the database.
//
// These tests exist because the contract sample alone could not catch the bug
// they cover: it rebound Artifacts to a test database by hand, so a zero-value
// artifacts.Service could reach the handler in production unnoticed and panic on
// its nil database. Everything below therefore runs through the production shape
// — a zero-value Service, wired by cmd/ennoworker — and through Handler().

// testUploadPNG is a 1x1 PNG: the smallest body that still classifies as an
// image, so sizeBytes/width/height stay constant in assertions.
const testUploadPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

type uploadFixture struct {
	server  *Server
	handler http.Handler
	project domain.Project
	session string
}

// newUploadFixture builds the Server the way the Worker process does: Artifacts
// carries no database and no root, and every Session-owned write is bound per
// request by withSessionDB.
func newUploadFixture(t *testing.T) uploadFixture {
	t.Helper()
	server, handler := setupServer(t, &fakeController{})
	server.Artifacts = &artifacts.Service{}
	projects, err := server.Projects.List(context.Background())
	require.NoError(t, err)
	require.Len(t, projects, 1, "fixture is expected to start with exactly one Project")
	sessions, err := server.SessionStores.AllSessionIDs()
	require.NoError(t, err)
	require.Len(t, sessions, 1, "fixture is expected to start with exactly one Session")
	return uploadFixture{server: server, handler: handler, project: projects[0], session: sessions[0]}
}

func (f uploadFixture) upload(t *testing.T, projectID, query string) *httptest.ResponseRecorder {
	t.Helper()
	png, err := base64.StdEncoding.DecodeString(testUploadPNG)
	require.NoError(t, err)
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "upload.png")
	require.NoError(t, err)
	_, err = part.Write(png)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	request := httptest.NewRequest(http.MethodPost, "/v1/projects/"+projectID+"/attachments/images"+query, &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Authorization", "Bearer test-token")
	recorder := httptest.NewRecorder()
	f.handler.ServeHTTP(recorder, request)
	return recorder
}

func TestUploadImageBindsSessionFromQuery(t *testing.T) {
	fixture := newUploadFixture(t)

	recorder := fixture.upload(t, fixture.project.ID, "?sessionId="+fixture.session)
	require.Equal(t, http.StatusCreated, recorder.Code, recorder.Body.String())

	var artifact domain.Artifact
	decodeData(t, recorder, &artifact)
	require.Equal(t, fixture.session, artifact.SessionID)
	require.Equal(t, fixture.project.ID, artifact.ProjectID)
	require.Equal(t, domain.ArtifactKindImage, artifact.Kind)
	require.Equal(t, "image/png", artifact.MIMEType)

	// The row landed in the Session's own database, not in whatever the process
	// started with.
	db, err := fixture.server.SessionStores.OpenSession(context.Background(), fixture.session)
	require.NoError(t, err)
	var rows int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM artifacts WHERE id=? AND session_id=?`, artifact.ID, fixture.session).Scan(&rows))
	require.Equal(t, 1, rows)

	// ...and so did the bytes, under the root withSessionDB derived from the same
	// Session id.
	sessionPath, err := fixture.server.SessionStores.SessionPath(fixture.session)
	require.NoError(t, err)
	entries, err := os.ReadDir(filepath.Join(sessionPath, "artifacts"))
	require.NoError(t, err)
	require.NotEmpty(t, entries)
}

func TestUploadImageRequiresSessionScope(t *testing.T) {
	fixture := newUploadFixture(t)

	recorder := fixture.upload(t, fixture.project.ID, "")
	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())

	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &envelope))
	// Fail closed, and name what is missing: without the parameter the wrapper
	// has no database to bind, so the handler must never run.
	require.Equal(t, "session_scope_required", envelope.Error.Code)
}

func TestUploadImageRejectsUnknownSession(t *testing.T) {
	fixture := newUploadFixture(t)

	recorder := fixture.upload(t, fixture.project.ID, "?sessionId=00000000-0000-0000-0000-0000000000ff")
	require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
}

func TestUploadImageRejectsSessionFromAnotherProject(t *testing.T) {
	fixture := newUploadFixture(t)
	ctx := context.Background()
	other, _, err := fixture.server.Projects.CreateWithWorkspace(ctx, domain.CreateProjectInput{
		Name: "other", HostPath: hostWorkspace(t, fixture.server, "other-workspace"),
	})
	require.NoError(t, err)
	foreign, err := fixture.server.SessionStores.Create(ctx, domain.CreateSessionInput{ProjectID: other.ID, Title: "foreign"})
	require.NoError(t, err)

	// The query parameter is client input: pointing it at a Session of another
	// Project must not let the write cross the Project boundary.
	recorder := fixture.upload(t, fixture.project.ID, "?sessionId="+foreign.ID)
	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())

	db, err := fixture.server.SessionStores.OpenSession(ctx, foreign.ID)
	require.NoError(t, err)
	var rows int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM artifacts`).Scan(&rows))
	require.Zero(t, rows)
}
