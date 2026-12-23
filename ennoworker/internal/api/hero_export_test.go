package api

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type heroRevisionSourceResponse struct {
	Handle     string `json:"handle"`
	RevisionID string `json:"revisionId"`
	Digest     string `json:"digest"`
	Filename   string `json:"filename"`
	Source     string `json:"source"`
}

func publishFixtureHero(t *testing.T, server *Server, handler http.Handler) {
	t.Helper()
	createHero(t, handler, heroDocument(t))
	response := request(t, handler, http.MethodPost, "/v1/global-heroes/researcher/publish", nil, true)
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
}

func TestExportHeroRevisionSourceServesStoredBytes(t *testing.T) {
	server, handler := heroServer(t)
	publishFixtureHero(t, server, handler)

	response := request(t, handler, http.MethodGet, "/v1/global-heroes/researcher/versions/v000001/source", nil, true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var data heroRevisionSourceResponse
	decodeData(t, response, &data)
	assert.Equal(t, "researcher", data.Handle)
	assert.Equal(t, "v000001", data.RevisionID)
	assert.Equal(t, "hero.md", data.Filename)

	// The export is the STORED bytes, verbatim — not a re-encoding.
	stored, err := os.ReadFile(filepath.Join(server.GlobalSources.HeroesDir(), "researcher", "revisions", "v000001", "hero.md"))
	require.NoError(t, err)
	assert.Equal(t, string(stored), data.Source)

	// Re-verification is Parse -> SourceDigest (the digest covers the
	// normalized document, not the raw file bytes).
	document, err := heroesource.Parse([]byte(data.Source))
	require.NoError(t, err)
	digest, err := heroesource.SourceDigest(document)
	require.NoError(t, err)
	assert.Equal(t, data.Digest, digest)
}

func TestExportHeroRevisionSourceUnknownRevisionIs404(t *testing.T) {
	server, handler := heroServer(t)
	publishFixtureHero(t, server, handler)

	response := request(t, handler, http.MethodGet, "/v1/global-heroes/researcher/versions/v000099/source", nil, true)
	assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())

	response = request(t, handler, http.MethodGet, "/v1/global-heroes/no-such-hero/versions/v000001/source", nil, true)
	assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
}

func TestExportHeroRevisionSourceTamperedRevisionFailsIntegrity(t *testing.T) {
	server, handler := heroServer(t)
	publishFixtureHero(t, server, handler)

	// Tamper with the stored bytes: the prompt body changes, so the parsed
	// document no longer digests to the recorded revision digest.
	path := filepath.Join(server.GlobalSources.HeroesDir(), "researcher", "revisions", "v000001", "hero.md")
	stored, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append(stored, []byte("tampered\n")...), 0o600))

	response := request(t, handler, http.MethodGet, "/v1/global-heroes/researcher/versions/v000001/source", nil, true)
	assert.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), "hero_export_failed")
}
