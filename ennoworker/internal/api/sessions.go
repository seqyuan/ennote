package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
)

// registerSessionRoutes mounts the session CRUD, message paging, branch, and
// recovery surface. Streaming (events), artifacts, turns, invocations, and
// compactions stay registered in routes() with their handlers elsewhere.
func (s *Server) registerSessionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/projects/{projectID}/sessions", s.listSessions)
	mux.HandleFunc("POST /v1/projects/{projectID}/sessions", s.createSession)
	mux.HandleFunc("GET /v1/sessions/{sessionID}", s.getSession)
	mux.HandleFunc("GET /v1/sessions/{sessionID}/context-usage", s.getSessionContextUsage)
	mux.HandleFunc("GET /v1/sessions/{sessionID}/stats", s.getSessionStats)
	mux.HandleFunc("GET /v1/sessions/{sessionID}/turn-metrics", s.getSessionTurnMetrics)
	mux.HandleFunc("PATCH /v1/sessions/{sessionID}", s.updateSession)
	mux.HandleFunc("POST /v1/sessions/{sessionID}/archive", s.archiveSession)
	mux.HandleFunc("POST /v1/sessions/{sessionID}/restore", s.restoreSession)
	mux.HandleFunc("GET /v1/sessions/{sessionID}/messages", s.listSessionMessages)
	mux.HandleFunc("GET /v1/sessions/{sessionID}/branches", s.listSessionBranches)
	mux.HandleFunc("POST /v1/sessions/{sessionID}/branches", s.createSessionBranch)
	mux.HandleFunc("POST /v1/sessions/{sessionID}/branches/{branchID}/activate", s.activateSessionBranch)
	mux.HandleFunc("GET /v1/sessions/{sessionID}/recovery", s.getSessionRecovery)
}

func (s *Server) drainSessionProjection(ctx context.Context, sessionID string) {
	if s.Projection == nil || sessionID == "" {
		return
	}
	if _, err := s.Projection.DrainSession(ctx, sessionID, 100); err != nil {
		slog.Warn("Session projection failed", "session_id", sessionID, "error", err)
	}
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if status == "" {
		status = store.SessionStatusActive
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	sessions, err := s.Sessions.SearchByProject(r.Context(), r.PathValue("projectID"), status, query)
	if err != nil {
		if errors.Is(err, store.ErrSessionSearchInvalid) {
			writeError(w, r, http.StatusBadRequest, "invalid_session_search", err.Error(), false)
			return
		}
		writeInternal(w, r, err)
		return
	}
	writeData(w, http.StatusOK, sessions)
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Title                     string  `json:"title"`
		DefaultModelProfileID     *string `json:"defaultModelProfileId"`
		CompactionPolicyProfileID *string `json:"compactionPolicyProfileId"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	session, err := s.Sessions.Create(r.Context(), domain.CreateSessionInput{
		ProjectID: r.PathValue("projectID"), Title: input.Title,
		DefaultModelProfileID:     input.DefaultModelProfileID,
		CompactionPolicyProfileID: input.CompactionPolicyProfileID,
	})
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_session", err.Error(), false)
		return
	}
	if s.Projection != nil {
		if _, err := s.Projection.DrainSession(r.Context(), session.ID, 100); err != nil {
			slog.Warn("Session projection failed", "session_id", session.ID, "error", err)
		}
	}
	writeData(w, http.StatusCreated, session)
}

func (s *Server) updateSession(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Title                     *string         `json:"title"`
		DefaultModelProfileID     json.RawMessage `json:"defaultModelProfileId"`
		CompactionPolicyProfileID json.RawMessage `json:"compactionPolicyProfileId"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	if input.Title == nil && len(input.DefaultModelProfileID) == 0 && len(input.CompactionPolicyProfileID) == 0 {
		writeError(w, r, http.StatusBadRequest, "invalid_session", "a session update is required", false)
		return
	}
	var session *domain.Session
	var err error
	if input.Title != nil {
		session, err = s.Sessions.UpdateTitle(r.Context(), r.PathValue("sessionID"), *input.Title)
	}
	if err == nil && len(input.DefaultModelProfileID) > 0 {
		modelID, decodeErr := nullableString(input.DefaultModelProfileID)
		if decodeErr != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_session", "defaultModelProfileId must be a string or null", false)
			return
		}
		session, err = s.Sessions.UpdateDefaultModel(r.Context(), r.PathValue("sessionID"), modelID)
	}
	if err == nil && len(input.CompactionPolicyProfileID) > 0 {
		policyID, decodeErr := nullableString(input.CompactionPolicyProfileID)
		if decodeErr != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_session", "compactionPolicyProfileId must be a string or null", false)
			return
		}
		session, err = s.Sessions.UpdateCompactionPolicy(r.Context(), r.PathValue("sessionID"), policyID)
	}
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_session", err.Error(), false)
		return
	}
	s.drainSessionProjection(r.Context(), session.ID)
	writeData(w, http.StatusOK, session)
}

func (s *Server) archiveSession(w http.ResponseWriter, r *http.Request) {
	session, err := s.Sessions.Archive(r.Context(), r.PathValue("sessionID"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.drainSessionProjection(r.Context(), session.ID)
	writeData(w, http.StatusOK, session)
}

func (s *Server) restoreSession(w http.ResponseWriter, r *http.Request) {
	session, err := s.Sessions.Restore(r.Context(), r.PathValue("sessionID"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.drainSessionProjection(r.Context(), session.ID)
	writeData(w, http.StatusOK, session)
}

func (s *Server) getSessionContextUsage(w http.ResponseWriter, r *http.Request) {
	if s.SessionStores == nil {
		writeData(w, http.StatusOK, nil)
		return
	}
	usage, err := s.SessionStores.ContextUsage(r.Context(), r.PathValue("sessionID"))
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	writeData(w, http.StatusOK, usage)
}

func (s *Server) getSessionStats(w http.ResponseWriter, r *http.Request) {
	if s.SessionStores == nil {
		writeData(w, http.StatusOK, nil)
		return
	}
	stats, err := s.SessionStores.Stats(r.Context(), r.PathValue("sessionID"))
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	writeData(w, http.StatusOK, stats)
}

func (s *Server) getSessionTurnMetrics(w http.ResponseWriter, r *http.Request) {
	if s.SessionStores == nil {
		writeData(w, http.StatusOK, []domain.TurnMetric{})
		return
	}
	metrics, err := s.SessionStores.TurnMetrics(r.Context(), r.PathValue("sessionID"))
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	if metrics == nil {
		metrics = []domain.TurnMetric{}
	}
	writeData(w, http.StatusOK, metrics)
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	session, err := s.Sessions.FindByID(r.Context(), r.PathValue("sessionID"))
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	if session == nil {
		writeError(w, r, http.StatusNotFound, "session_not_found", "session not found", false)
		return
	}
	writeData(w, http.StatusOK, session)
}

func (s *Server) listSessionMessages(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("sessionID")
	session, err := s.Sessions.FindByID(r.Context(), sessionID)
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	if session == nil {
		writeError(w, r, http.StatusNotFound, "session_not_found", "session not found", false)
		return
	}

	limit := 50
	if rawLimit := r.URL.Query().Get("limit"); rawLimit != "" {
		parsed, parseErr := strconv.Atoi(rawLimit)
		if parseErr != nil || parsed < 1 || parsed > 100 {
			writeError(w, r, http.StatusBadRequest, "invalid_message_limit", "limit must be between 1 and 100", false)
			return
		}
		limit = parsed
	}

	beforeMessageID := ""
	if rawCursor := r.URL.Query().Get("before"); rawCursor != "" {
		cursor, decodeErr := decodeMessageCursor(rawCursor)
		if decodeErr != nil || cursor.SessionID != sessionID {
			writeError(w, r, http.StatusBadRequest, "invalid_message_cursor", "message cursor is invalid for this session", false)
			return
		}
		beforeMessageID = cursor.MessageID
	}

	leafID := ""
	if session.ActiveLeafMessageID != nil {
		leafID = *session.ActiveLeafMessageID
	}
	page, err := s.Messages.Page(r.Context(), sessionID, leafID, beforeMessageID, limit)
	if err != nil {
		if errors.Is(err, store.ErrMessageCursorInvalid) {
			writeError(w, r, http.StatusBadRequest, "invalid_message_cursor", "message cursor is not on the active session branch", false)
			return
		}
		writeInternal(w, r, err)
		return
	}

	nextCursor := ""
	if page.HasMore {
		nextCursor, err = encodeMessageCursor(sessionID, page.NextBeforeMessageID)
		if err != nil {
			writeInternal(w, r, err)
			return
		}
	}
	writeData(w, http.StatusOK, struct {
		Messages            []domain.Message `json:"messages"`
		NextCursor          string           `json:"nextCursor,omitempty"`
		HasMore             bool             `json:"hasMore"`
		ActiveLeafMessageID string           `json:"activeLeafMessageId,omitempty"`
	}{page.Messages, nextCursor, page.HasMore, leafID})
}

func (s *Server) listSessionBranches(w http.ResponseWriter, r *http.Request) {
	branches, err := s.Branches.List(r.Context(), r.PathValue("sessionID"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	writeData(w, http.StatusOK, branches)
}

func (s *Server) createSessionBranch(w http.ResponseWriter, r *http.Request) {
	var input struct {
		FromMessageID string `json:"fromMessageId"`
		Label         string `json:"label"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	navigation, err := s.Branches.Create(r.Context(), r.PathValue("sessionID"), input.FromMessageID, input.Label)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	writeData(w, http.StatusCreated, navigation)
}

func (s *Server) activateSessionBranch(w http.ResponseWriter, r *http.Request) {
	navigation, err := s.Branches.Activate(r.Context(), r.PathValue("sessionID"), r.PathValue("branchID"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	writeData(w, http.StatusOK, navigation)
}

func (s *Server) getSessionRecovery(w http.ResponseWriter, r *http.Request) {
	recovery, err := s.Runs.FindRecoveryBySession(r.Context(), r.PathValue("sessionID"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	writeData(w, http.StatusOK, recovery)
}

type messageCursor struct {
	Version   int    `json:"v"`
	SessionID string `json:"sessionId"`
	MessageID string `json:"messageId"`
}

func encodeMessageCursor(sessionID, messageID string) (string, error) {
	if sessionID == "" || messageID == "" {
		return "", fmt.Errorf("message cursor identifiers are required")
	}
	encoded, err := json.Marshal(messageCursor{Version: 1, SessionID: sessionID, MessageID: messageID})
	if err != nil {
		return "", fmt.Errorf("encode message cursor: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func decodeMessageCursor(value string) (messageCursor, error) {
	var cursor messageCursor
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return cursor, fmt.Errorf("decode message cursor: %w", err)
	}
	decoder := json.NewDecoder(strings.NewReader(string(decoded)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cursor); err != nil {
		return cursor, fmt.Errorf("parse message cursor: %w", err)
	}
	if cursor.Version != 1 || cursor.SessionID == "" || cursor.MessageID == "" {
		return cursor, fmt.Errorf("unsupported or incomplete message cursor")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return cursor, fmt.Errorf("message cursor must contain one JSON value")
	}
	return cursor, nil
}

func nullableString(raw json.RawMessage) (*string, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	return &value, nil
}
