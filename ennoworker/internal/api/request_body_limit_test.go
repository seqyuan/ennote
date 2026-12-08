package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every JSON body is read through one helper, under one limit, and an oversized
// body is a 413 — not the 400 that says the client's JSON was malformed. Ten
// handlers used to read r.Body directly, with no limit at all: a large body was
// buffered whole before anything looked at its size.
func TestDecodeJSONBodyLimit(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Pad string `json:"pad"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		writeData(w, http.StatusOK, len(body.Pad))
	})
	serve := func(t *testing.T, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/v1/anything", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}

	oversized := serve(t, `{"pad":"`+strings.Repeat("x", maxJSONBodyBytes)+`"}`)
	assert.Equal(t, http.StatusRequestEntityTooLarge, oversized.Code)
	assert.Contains(t, oversized.Body.String(), "payload_too_large",
		"an oversized body must not be reported as malformed JSON")

	withinLimit := serve(t, `{"pad":"`+strings.Repeat("x", 1024)+`"}`)
	assert.Equal(t, http.StatusOK, withinLimit.Code, withinLimit.Body.String())

	trailing := serve(t, `{"pad":"a"}{"pad":"b"}`)
	assert.Equal(t, http.StatusBadRequest, trailing.Code)
	assert.Contains(t, trailing.Body.String(), "one JSON value")

	unknown := serve(t, `{"pad":"a","surprise":1}`)
	assert.Equal(t, http.StatusBadRequest, unknown.Code, "a body the contract does not describe is refused")
}

// The guard is structural rather than per-route: a new handler that reads r.Body
// itself would silently reintroduce the unbounded path, and no single route test
// would notice.
func TestHandlersReadBodiesThroughTheHelper(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	var offenders []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		content, err := os.ReadFile(filepath.Clean(name))
		require.NoError(t, err)
		if !strings.Contains(string(content), "json.NewDecoder(r.Body)") {
			continue
		}
		if name != "server.go" {
			offenders = append(offenders, name)
		}
	}
	assert.Empty(t, offenders, "handlers must call decodeJSON; the only decoder belongs in server.go")
}
