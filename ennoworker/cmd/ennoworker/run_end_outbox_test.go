package main

import (
	"context"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/hooks"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The RunEnd outbox row is how a configured webhook learns a Run ended, so it has
// to be written even when the Run's own context is already cancelled — which is
// exactly the case of a cancelled or timed-out Run. The write used a detached
// transaction but handed the cancelled context to the insert, so it failed
// silently and the hook never fired.
func TestRunEndOutboxSurvivesCancelledRunContext(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/outbox.db")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, hooks.InitOutbox(context.Background(), db))

	executor := &agentExecutor{db: db, outboxStore: &hooks.OutboxStore{DB: db}}
	run := &domain.AgentRun{ID: "run-end-outbox"}
	session := &domain.Session{ID: "session-end-outbox"}
	workspace := &domain.ProjectWorkspace{ID: "workspace-end-outbox", HostPath: t.TempDir()}
	effective := domain.EffectiveRunConfig{
		HookConfig: domain.EffectiveHookConfig{ResolvedHookSet: []byte(`{"hooks":[{"id":"notify"}]}`)},
	}

	runCtx, cancel := context.WithCancel(context.Background())
	cancel()
	executor.queueRunEndObserver(runCtx, run, session, workspace, effective, runCtx.Err(), 3)

	var payload, status string
	require.NoError(t, db.QueryRow(
		`SELECT payload_json, status FROM hook_event_outbox WHERE delivery_id=?`, "runend_"+run.ID).Scan(&payload, &status),
		"a cancelled Run must still enqueue its RunEnd hook")
	assert.Equal(t, string(hooks.OutboxStatusPending), status)
	assert.Contains(t, payload, `"status":"failed"`)
}
