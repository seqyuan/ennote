package api

import (
	"net/http"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func heroArchiveServer(t *testing.T) (http.Handler, string) {
	t.Helper()
	server := &Server{Token: "test-token", GlobalSources: &globalsource.Store{HomeDir: t.TempDir()}}
	handler := server.Handler()
	document, err := heroesource.Parse([]byte(globalHeroFixture))
	require.NoError(t, err)
	response := request(t, handler, http.MethodPost, "/v1/global-heroes", map[string]any{"document": document}, true)
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	return handler, "researcher"
}

func listHeroIDs(t *testing.T, handler http.Handler, path string) []string {
	t.Helper()
	response := request(t, handler, http.MethodGet, path, nil, true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var summaries []globalHeroSummary
	decodeData(t, response, &summaries)
	ids := make([]string, 0, len(summaries))
	for _, summary := range summaries {
		ids = append(ids, summary.ID)
	}
	return ids
}

func TestArchiveRestoreAndDeleteLeaveExactlyOneCatalogRow(t *testing.T) {
	handler, id := heroArchiveServer(t)

	require.Equal(t, []string{id}, listHeroIDs(t, handler, "/v1/global-heroes"))

	response := request(t, handler, http.MethodPost, "/v1/global-heroes/"+id+"/archive", nil, true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	// Gone from the catalog the composer reads, present in the archive.
	assert.Empty(t, listHeroIDs(t, handler, "/v1/global-heroes"))
	assert.Equal(t, []string{id}, listHeroIDs(t, handler, "/v1/global-heroes?archived=1"))
	// An archived Hero cannot be read by handle: that is what makes it
	// unavailable to a new Run.
	response = request(t, handler, http.MethodGet, "/v1/global-heroes/"+id, nil, true)
	assert.Equal(t, http.StatusNotFound, response.Code)

	response = request(t, handler, http.MethodPost, "/v1/global-heroes/"+id+"/restore", nil, true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Equal(t, []string{id}, listHeroIDs(t, handler, "/v1/global-heroes"))
	assert.Empty(t, listHeroIDs(t, handler, "/v1/global-heroes?archived=1"))

	// Permanent deletion only from the archive: an active Hero is refused, and
	// the refusal names the state it is in.
	response = request(t, handler, http.MethodDelete, "/v1/global-heroes/"+id, nil, true)
	require.Equal(t, http.StatusConflict, response.Code)
	assert.Contains(t, response.Body.String(), "hero_not_archived")
	assert.Equal(t, []string{id}, listHeroIDs(t, handler, "/v1/global-heroes"))

	response = request(t, handler, http.MethodPost, "/v1/global-heroes/"+id+"/archive", nil, true)
	require.Equal(t, http.StatusOK, response.Code)
	response = request(t, handler, http.MethodDelete, "/v1/global-heroes/"+id, nil, true)
	require.Equal(t, http.StatusNoContent, response.Code)
	assert.Empty(t, listHeroIDs(t, handler, "/v1/global-heroes?archived=1"))
}

func TestArchiveReportsAMissingHeroAsNotFound(t *testing.T) {
	handler, _ := heroArchiveServer(t)

	response := request(t, handler, http.MethodPost, "/v1/global-heroes/absent/archive", nil, true)
	assert.Equal(t, http.StatusNotFound, response.Code)
	assert.Contains(t, response.Body.String(), "hero_not_found")

	response = request(t, handler, http.MethodPost, "/v1/global-heroes/absent/restore", nil, true)
	assert.Equal(t, http.StatusNotFound, response.Code)
}
