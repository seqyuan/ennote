package projection_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projection"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// coordination.db is authoritative, not a projection: Rebuild must leave it
// untouched. A rebuild that wiped it would lose human decisions and ownership
// that exist nowhere else.
func TestRebuildLeavesCoordinationLedgerIntact(t *testing.T) {
	stores, projects, sessions, projectID := setupProjection(t)
	ctx := context.Background()
	db, err := store.OpenCoordination(filepath.Join(t.TempDir(), "coordination.db"))
	require.NoError(t, err)
	defer db.Close()
	repo := store.NewCoordinationRepo(db)
	c := domain.Commitment{
		ID: "c1", ProjectID: projectID, SessionID: "s1", Title: "keep me",
		Acceptance: "intact", State: domain.CommitmentAccepted, CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.CreateCommitment(ctx, c))

	rebuilder := &projection.Rebuilder{Stores: stores, Projects: projects, Sessions: sessions}
	require.NoError(t, rebuilder.Rebuild(ctx))

	got, err := repo.GetCommitment(ctx, "c1")
	require.NoError(t, err)
	assert.Equal(t, domain.CommitmentAccepted, got.State)
	assert.Equal(t, "keep me", got.Title)
}
