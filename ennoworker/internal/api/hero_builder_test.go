package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/herobuilder"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func heroBuilderServer(t *testing.T, response string) http.Handler {
	t.Helper()
	server := &Server{
		Token:         "test-token",
		GlobalSources: &globalsource.Store{HomeDir: t.TempDir()},
	}
	server.HeroBuilder = &herobuilder.Service{
		Sources: server.GlobalSources,
		Completer: herobuilder.CompleteFunc(func(context.Context, string, string, string) (string, error) {
			return response, nil
		}),
	}
	return server.Handler()
}

func TestHeroBuilderUnavailableWithoutService(t *testing.T) {
	server := &Server{Token: "test-token", GlobalSources: &globalsource.Store{HomeDir: t.TempDir()}}
	handler := server.Handler()

	response := request(t, handler, http.MethodPost, "/v1/global-heroes/builder/threads", nil, true)
	assert.Equal(t, http.StatusServiceUnavailable, response.Code)
	assert.Contains(t, response.Body.String(), "hero_builder_unavailable")
}

func TestHeroBuilderThreadLifecycleAndErrors(t *testing.T) {
	handler := heroBuilderServer(t, `{"message":"What should it review?"}`)

	created := request(t, handler, http.MethodPost, "/v1/global-heroes/builder/threads", nil, true)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var thread herobuilder.Thread
	decodeData(t, created, &thread)
	require.NotEmpty(t, thread.ID)

	// Unknown thread is 404 on read and send.
	missing := request(t, handler, http.MethodGet, "/v1/global-heroes/builder/threads/00000000-0000-0000-0000-000000000000", nil, true)
	assert.Equal(t, http.StatusNotFound, missing.Code)
	assert.Contains(t, missing.Body.String(), "hero_builder_thread_not_found")

	// A message-only reply yields no proposal but advances the conversation.
	sent := request(t, handler, http.MethodPost, "/v1/global-heroes/builder/threads/"+thread.ID+"/messages",
		map[string]any{"modelProfileId": "model-1", "instruction": "make a hero"}, true)
	require.Equal(t, http.StatusCreated, sent.Code, sent.Body.String())
	var after herobuilder.Thread
	decodeData(t, sent, &after)
	assert.Nil(t, after.Proposal)
	assert.Len(t, after.Messages, 2)

	// Delete is idempotent.
	first := request(t, handler, http.MethodDelete, "/v1/global-heroes/builder/threads/"+thread.ID, nil, true)
	assert.Equal(t, http.StatusNoContent, first.Code)
	second := request(t, handler, http.MethodDelete, "/v1/global-heroes/builder/threads/"+thread.ID, nil, true)
	assert.Equal(t, http.StatusNoContent, second.Code)
	gone := request(t, handler, http.MethodGet, "/v1/global-heroes/builder/threads/"+thread.ID, nil, true)
	assert.Equal(t, http.StatusNotFound, gone.Code)
}

func TestHeroBuilderSendInvalidModelOutputIs422(t *testing.T) {
	handler := heroBuilderServer(t, "not json")
	created := request(t, handler, http.MethodPost, "/v1/global-heroes/builder/threads", nil, true)
	require.Equal(t, http.StatusCreated, created.Code)
	var thread herobuilder.Thread
	decodeData(t, created, &thread)

	sent := request(t, handler, http.MethodPost, "/v1/global-heroes/builder/threads/"+thread.ID+"/messages",
		map[string]any{"modelProfileId": "model-1", "instruction": "make a hero"}, true)
	assert.Equal(t, http.StatusUnprocessableEntity, sent.Code)
	assert.Contains(t, sent.Body.String(), "hero_builder_failed")
}
