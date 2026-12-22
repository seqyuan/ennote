package projection_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRebuildSkipsAnUnchangedSession(t *testing.T) {
	stores, projects, sessions, projectID := setupProjection(t)
	ctx := context.Background()
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: projectID, Title: "Stable"})
	require.NoError(t, err)
	db, err := sessions.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	messageID, runID, callID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	_, err = db.Exec(`INSERT INTO messages(id,session_id,role,status,created_at) VALUES(?,?,'user','complete',?)`, messageID, session.ID, now)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO agent_runs(id,session_id,run_kind,base_message_id,status,created_at)
		VALUES(?,?,'context_compaction',?,'completed',?)`, runID, session.ID, messageID, now)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO model_calls(id,run_id,seq,provider_profile_id,model_profile_id,actual_model,
		uncached_input_tokens,output_tokens,cache_read_tokens,reasoning_tokens,started_at)
		VALUES(?,?,1,'p','p/m','m',100,20,5,2,?)`, callID, runID, now)
	require.NoError(t, err)

	rebuilder := &projection.Rebuilder{Stores: stores, Projects: projects, Sessions: sessions}
	require.NoError(t, rebuilder.Rebuild(ctx))
	var input int64
	require.NoError(t, stores.Usage.QueryRow(`SELECT input_tokens FROM usage_aggregates WHERE session_id=?`, session.ID).Scan(&input))
	require.Equal(t, int64(105), input)

	// Poison the projection. With no source change the next Rebuild must SKIP the
	// session, leaving the poison in place -- proof it did not rescan/re-derive.
	_, err = stores.Usage.Exec(`UPDATE usage_aggregates SET input_tokens=999 WHERE session_id=?`, session.ID)
	require.NoError(t, err)
	require.NoError(t, rebuilder.Rebuild(ctx))
	require.NoError(t, stores.Usage.QueryRow(`SELECT input_tokens FROM usage_aggregates WHERE session_id=?`, session.ID).Scan(&input))
	assert.Equal(t, int64(999), input, "an unchanged session must be skipped, not re-derived")

	// A real source change bumps the counter; the next Rebuild re-derives and the
	// poison is replaced by the correct sum (replace, not additive).
	_, err = db.Exec(`INSERT INTO model_calls(id,run_id,seq,iteration,provider_profile_id,model_profile_id,actual_model,
		uncached_input_tokens,output_tokens,cache_read_tokens,reasoning_tokens,started_at)
		VALUES(?,?,2,1,'p','p/m','m',10,0,0,0,?)`, uuid.NewString(), runID, now)
	require.NoError(t, err)
	require.NoError(t, rebuilder.Rebuild(ctx))
	require.NoError(t, stores.Usage.QueryRow(`SELECT input_tokens FROM usage_aggregates WHERE session_id=?`, session.ID).Scan(&input))
	assert.Equal(t, int64(115), input, "a changed session is re-derived by replacement")
}

func TestRebuildCatchesInPlaceAttentionUpdate(t *testing.T) {
	stores, projects, sessions, projectID := setupProjection(t)
	ctx := context.Background()
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: projectID, Title: "Attention"})
	require.NoError(t, err)
	db, err := sessions.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	attentionID := uuid.NewString()
	_, err = db.Exec(`INSERT INTO attention_items
		(id,project_id,session_id,source_kind,source_id,source_generation,kind,requires_action,status,display_json,created_at)
		VALUES(?,?,?,'tool_approval',?,0,'approval_required',1,'pending','{}',?)`,
		attentionID, projectID, session.ID, uuid.NewString(), now)
	require.NoError(t, err)

	rebuilder := &projection.Rebuilder{Stores: stores, Projects: projects, Sessions: sessions}
	require.NoError(t, rebuilder.Rebuild(ctx))
	var status string
	require.NoError(t, stores.Catalog.QueryRow(`SELECT status FROM attention_summaries WHERE attention_id=?`, attentionID).Scan(&status))
	require.Equal(t, "pending", status)

	// In-place UPDATE: rowid unchanged, no updated_at column. A rowid watermark
	// would miss this; the trigger counter must not.
	_, err = db.Exec(`UPDATE attention_items SET status='resolved',resolved_at=? WHERE id=?`, now, attentionID)
	require.NoError(t, err)
	require.NoError(t, rebuilder.Rebuild(ctx))
	require.NoError(t, stores.Catalog.QueryRow(`SELECT status FROM attention_summaries WHERE attention_id=?`, attentionID).Scan(&status))
	assert.Equal(t, "resolved", status)
}

func TestRebuildCatchesModelUsageBackfill(t *testing.T) {
	stores, projects, sessions, projectID := setupProjection(t)
	ctx := context.Background()
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: projectID, Title: "Usage"})
	require.NoError(t, err)
	db, err := sessions.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	messageID, runID, callID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	_, err = db.Exec(`INSERT INTO messages(id,session_id,role,status,created_at) VALUES(?,?,'user','complete',?)`, messageID, session.ID, now)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO agent_runs(id,session_id,run_kind,base_message_id,status,created_at)
		VALUES(?,?,'context_compaction',?,'running',?)`, runID, session.ID, messageID, now)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO model_calls(id,run_id,seq,provider_profile_id,model_profile_id,actual_model,status,started_at)
		VALUES(?,?,1,'p','p/m','m','started',?)`, callID, runID, now)
	require.NoError(t, err)

	rebuilder := &projection.Rebuilder{Stores: stores, Projects: projects, Sessions: sessions}
	require.NoError(t, rebuilder.Rebuild(ctx))
	var input int64
	require.NoError(t, stores.Usage.QueryRow(`SELECT input_tokens FROM usage_aggregates WHERE session_id=?`, session.ID).Scan(&input))
	require.Equal(t, int64(0), input)

	// Tokens arrive in a later UPDATE that sets no timestamp; the counter catches it.
	_, err = db.Exec(`UPDATE model_calls SET uncached_input_tokens=100,cache_read_tokens=5,output_tokens=20 WHERE id=?`, callID)
	require.NoError(t, err)
	require.NoError(t, rebuilder.Rebuild(ctx))
	require.NoError(t, stores.Usage.QueryRow(`SELECT input_tokens,output_tokens FROM usage_aggregates WHERE session_id=?`, session.ID).Scan(&input, new(int64)))
	assert.Equal(t, int64(105), input)
}

func TestRebuildDropsADeletedArtifactOwner(t *testing.T) {
	stores, projects, sessions, projectID := setupProjection(t)
	ctx := context.Background()
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: projectID, Title: "Artifacts"})
	require.NoError(t, err)
	db, err := sessions.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	artifactID := uuid.NewString()
	_, err = db.Exec(`INSERT INTO artifacts(id,project_id,session_id,name,storage_path,created_at)
		VALUES(?,?,?,?,?,?)`, artifactID, projectID, session.ID, "out.txt", "/tmp/out.txt", now)
	require.NoError(t, err)

	rebuilder := &projection.Rebuilder{Stores: stores, Projects: projects, Sessions: sessions}
	require.NoError(t, rebuilder.Rebuild(ctx))
	var count int
	require.NoError(t, stores.Catalog.QueryRow(`SELECT COUNT(*) FROM owner_index WHERE resource_kind='artifact' AND resource_id=?`, artifactID).Scan(&count))
	require.Equal(t, 1, count)

	// A mid-table DELETE does not move MAX(rowid); the trigger counter catches it.
	_, err = db.Exec(`DELETE FROM artifacts WHERE id=?`, artifactID)
	require.NoError(t, err)
	require.NoError(t, rebuilder.Rebuild(ctx))
	require.NoError(t, stores.Catalog.QueryRow(`SELECT COUNT(*) FROM owner_index WHERE resource_kind='artifact' AND resource_id=?`, artifactID).Scan(&count))
	assert.Equal(t, 0, count)
}

// The trigger set must equal the projection source tables (rebuild.go ownerTables
// plus model_calls). A missed table means its mutations never bump the counter and
// its session is wrongly skipped.
func TestProjectionTriggersCoverEverySourceTable(t *testing.T) {
	_, _, sessions, projectID := setupProjection(t)
	ctx := context.Background()
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: projectID, Title: "Triggers"})
	require.NoError(t, err)
	db, err := sessions.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='trigger' AND name LIKE 'projection_rev_%'`)
	require.NoError(t, err)
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		got[name] = true
	}
	require.NoError(t, rows.Err())
	tables := []string{
		"agent_runs", "messages", "context_compactions", "tool_approval_requests", "standing_approvals",
		"delegation_groups", "delegation_items", "delegation_handles", "delegation_approval_requests",
		"attention_items", "artifacts", "run_agent_flow", "mcp_requests", "model_calls",
	}
	for _, table := range tables {
		for _, suffix := range []string{"ins", "upd", "del"} {
			assert.True(t, got["projection_rev_"+table+"_"+suffix], "missing trigger for %s %s", table, suffix)
		}
	}
	assert.Len(t, got, len(tables)*3, "no stray projection triggers beyond the source tables")
}
