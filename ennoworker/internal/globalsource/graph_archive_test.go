package globalsource

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func graphArchiveTestStore(t *testing.T) (Store, string) {
	t.Helper()
	store := Store{HomeDir: t.TempDir()}
	definition, _, err := store.CreateGraphDefinition("qc-review", "QC Review")
	require.NoError(t, err)
	require.NotNil(t, definition)
	_, err = store.PublishGraphRevision("qc-review")
	require.NoError(t, err)
	return store, "qc-review"
}

func TestArchiveGraphMovesWholeObjectOutOfTheActiveCatalog(t *testing.T) {
	store, id := graphArchiveTestStore(t)

	require.NoError(t, store.ArchiveGraph(id))

	// The catalog no longer offers it, and it cannot be read by id either:
	// resolution addresses agents/graphs/<id> directly and an archived Graph is
	// not there.
	active, err := store.ListGraphs()
	require.NoError(t, err)
	assert.Empty(t, active)
	_, _, err = store.ReadGraphDefinition(id)
	require.Error(t, err)

	// Its revisions moved with it, so restoring is a move rather than a rebuild.
	archived, err := store.ListArchivedGraphs()
	require.NoError(t, err)
	require.Len(t, archived, 1)
	assert.Equal(t, id, archived[0].ID)
	assert.Equal(t, "QC Review", archived[0].Name)
	_, statErr := os.Stat(filepath.Join(store.GraphArchiveDir(), id, "revisions"))
	require.NoError(t, statErr)

	_, statErr = os.Stat(filepath.Join(store.GraphsDir(), id))
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestRestoreGraphPutsTheObjectBack(t *testing.T) {
	store, id := graphArchiveTestStore(t)
	require.NoError(t, store.ArchiveGraph(id))

	require.NoError(t, store.RestoreGraph(id))

	active, err := store.ListGraphs()
	require.NoError(t, err)
	require.Len(t, active, 1)
	assert.Equal(t, id, active[0].ID)
	definition, _, err := store.ReadGraphDefinition(id)
	require.NoError(t, err)
	assert.Equal(t, "QC Review", definition.Name)

	archived, err := store.ListArchivedGraphs()
	require.NoError(t, err)
	assert.Empty(t, archived)
}

// An id that came back into use while its old object sat in the archive must not
// be overwritten by a restore: both objects are the author's work.
func TestRestoreGraphRefusesToOverwriteAnActiveGraph(t *testing.T) {
	store, id := graphArchiveTestStore(t)
	require.NoError(t, store.ArchiveGraph(id))
	_, _, err := store.CreateGraphDefinition(id, "QC Review Again")
	require.NoError(t, err)

	err = store.RestoreGraph(id)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")

	_, _, readErr := store.ReadGraphDefinition(id)
	require.NoError(t, readErr)
	archived, listErr := store.ListArchivedGraphs()
	require.NoError(t, listErr)
	assert.Len(t, archived, 1)
}

func TestArchiveGraphRefusesAnAlreadyArchivedOrMissingGraph(t *testing.T) {
	store, id := graphArchiveTestStore(t)

	require.Error(t, store.ArchiveGraph("no-such-graph"))

	require.NoError(t, store.ArchiveGraph(id))
	// Archiving twice is not a no-op: the caller asked to change a state that is
	// already the state on disk.
	require.Error(t, store.ArchiveGraph(id))
}

// Permanent deletion goes through the archive, so a mis-click cannot destroy a
// Graph that is still in use.
func TestDeleteArchivedGraphOnlyTouchesTheArchive(t *testing.T) {
	store, id := graphArchiveTestStore(t)

	require.Error(t, store.DeleteArchivedGraph(id))
	_, _, err := store.ReadGraphDefinition(id)
	require.NoError(t, err, "an active Graph must survive a refused permanent delete")

	require.NoError(t, store.ArchiveGraph(id))
	require.NoError(t, store.DeleteArchivedGraph(id))

	archived, listErr := store.ListArchivedGraphs()
	require.NoError(t, listErr)
	assert.Empty(t, archived)
	_, statErr := os.Stat(filepath.Join(store.GraphArchiveDir(), id))
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestArchiveGraphRejectsAnIDThePatternNeverAllowed(t *testing.T) {
	store, _ := graphArchiveTestStore(t)

	require.Error(t, store.ArchiveGraph("../escape"))
	require.Error(t, store.RestoreGraph(".archive"))
	require.Error(t, store.DeleteArchivedGraph("Bad Id"))
}
