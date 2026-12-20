package globalsource

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func archiveTestStore(t *testing.T) (Store, string) {
	t.Helper()
	store := Store{HomeDir: t.TempDir()}
	document, _, err := store.CreateHero(writerTestHero("report-writer"))
	require.NoError(t, err)
	require.NotNil(t, document)
	_, err = store.PublishHeroRevision("report-writer")
	require.NoError(t, err)
	return store, "report-writer"
}

func TestArchiveHeroMovesWholeObjectOutOfTheActiveCatalog(t *testing.T) {
	store, handle := archiveTestStore(t)

	require.NoError(t, store.ArchiveHero(handle))

	// The list the composer reads no longer offers it, and it cannot be read by
	// handle either: resolution addresses agents/heroes/<handle> directly and an
	// archived Hero is not there.
	active, err := store.ListHeroes()
	require.NoError(t, err)
	assert.Empty(t, active)
	_, _, err = store.ReadHero(handle)
	require.Error(t, err)

	// Its revisions moved with it, so restoring is a move rather than a rebuild.
	archived, err := store.ListArchivedHeroes()
	require.NoError(t, err)
	require.Len(t, archived, 1)
	assert.Equal(t, handle, archived[0].ID)
	assert.Equal(t, "Pack Hero", archived[0].Name)
	_, statErr := os.Stat(filepath.Join(store.HeroArchiveDir(), handle, "revisions"))
	require.NoError(t, statErr)

	// hero.md is in the archive, not duplicated in the active catalog.
	_, statErr = os.Stat(filepath.Join(store.HeroesDir(), handle))
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}

// Resolution is what a Run start reads: an archived Hero must fail there, not
// just disappear from the list.
func TestArchivedHeroCannotBeResolved(t *testing.T) {
	store, handle := archiveTestStore(t)
	_, err := store.ResolveHero(handle)
	require.NoError(t, err, "a published active Hero resolves")

	require.NoError(t, store.ArchiveHero(handle))
	_, err = store.ResolveHero(handle)
	require.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, store.RestoreHero(handle))
	resolved, err := store.ResolveHero(handle)
	require.NoError(t, err)
	assert.Equal(t, handle, resolved.Document.Handle)
}

func TestRestoreHeroPutsTheObjectBack(t *testing.T) {
	store, handle := archiveTestStore(t)
	require.NoError(t, store.ArchiveHero(handle))

	require.NoError(t, store.RestoreHero(handle))

	active, err := store.ListHeroes()
	require.NoError(t, err)
	require.Len(t, active, 1)
	assert.Equal(t, handle, active[0].ID)
	document, _, err := store.ReadHero(handle)
	require.NoError(t, err)
	assert.Equal(t, "Pack Hero", document.Name)

	archived, err := store.ListArchivedHeroes()
	require.NoError(t, err)
	assert.Empty(t, archived)
}

// A handle that came back into use while its old object sat in the archive must
// not be overwritten by a restore: both objects are the author's work.
func TestRestoreHeroRefusesToOverwriteAnActiveHero(t *testing.T) {
	store, handle := archiveTestStore(t)
	require.NoError(t, store.ArchiveHero(handle))
	_, _, err := store.CreateHero(writerTestHero(handle))
	require.NoError(t, err)

	err = store.RestoreHero(handle)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")

	// Both survive: the active one is still readable and the archived one is
	// still in the archive.
	_, _, readErr := store.ReadHero(handle)
	require.NoError(t, readErr)
	archived, listErr := store.ListArchivedHeroes()
	require.NoError(t, listErr)
	assert.Len(t, archived, 1)
}

func TestArchiveHeroRefusesAnAlreadyArchivedOrMissingHero(t *testing.T) {
	store, handle := archiveTestStore(t)

	require.Error(t, store.ArchiveHero("no-such-hero"))

	require.NoError(t, store.ArchiveHero(handle))
	// Archiving twice is not a no-op: the caller asked to change a state that is
	// already the state on disk, and saying so beats reporting success twice.
	require.Error(t, store.ArchiveHero(handle))
}

// Permanent deletion goes through the archive, so a mis-click cannot destroy a
// Hero that is still in use.
func TestDeleteArchivedHeroOnlyTouchesTheArchive(t *testing.T) {
	store, handle := archiveTestStore(t)

	require.Error(t, store.DeleteArchivedHero(handle))
	_, _, err := store.ReadHero(handle)
	require.NoError(t, err, "an active Hero must survive a refused permanent delete")

	require.NoError(t, store.ArchiveHero(handle))
	require.NoError(t, store.DeleteArchivedHero(handle))

	archived, listErr := store.ListArchivedHeroes()
	require.NoError(t, listErr)
	assert.Empty(t, archived)
	_, statErr := os.Stat(filepath.Join(store.HeroArchiveDir(), handle))
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestArchiveRejectsAnIDThePatternNeverAllowed(t *testing.T) {
	store, _ := archiveTestStore(t)

	require.Error(t, store.ArchiveHero("../escape"))
	require.Error(t, store.RestoreHero(".archive"))
	require.Error(t, store.DeleteArchivedHero("Bad Handle"))
}
