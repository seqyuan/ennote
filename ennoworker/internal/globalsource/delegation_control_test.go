package globalsource

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func controlTestStore(t *testing.T) (Store, string) {
	t.Helper()
	store := Store{HomeDir: t.TempDir()}
	document, _, err := store.CreateHero(writerTestHero("switch-hero"))
	require.NoError(t, err)
	require.NotNil(t, document)
	_, err = store.PublishHeroRevision("switch-hero")
	require.NoError(t, err)
	return store, "switch-hero"
}

func TestHeroDelegationControlDefaultsToEnabledEpochZero(t *testing.T) {
	store, handle := controlTestStore(t)
	control, err := store.HeroDelegationControl(handle)
	require.NoError(t, err)
	assert.True(t, control.Enabled)
	assert.Equal(t, 0, control.Epoch)
	// No file is written by a read.
	_, err = os.Stat(store.heroDelegationControlPath())
	assert.True(t, os.IsNotExist(err))
}

func TestSetHeroDelegationControlEpochIncrementsOnlyOnFlip(t *testing.T) {
	store, handle := controlTestStore(t)

	control, err := store.SetHeroDelegationControl(handle, false)
	require.NoError(t, err)
	assert.False(t, control.Enabled)
	assert.Equal(t, 1, control.Epoch)
	assert.NotEmpty(t, control.UpdatedAt)

	// Writing the same value is idempotent: no epoch bump, no invalidation of
	// snapshots frozen against epoch 1.
	control, err = store.SetHeroDelegationControl(handle, false)
	require.NoError(t, err)
	assert.Equal(t, 1, control.Epoch)

	control, err = store.SetHeroDelegationControl(handle, true)
	require.NoError(t, err)
	assert.True(t, control.Enabled)
	assert.Equal(t, 2, control.Epoch)

	control, err = store.SetHeroDelegationControl(handle, true)
	require.NoError(t, err)
	assert.Equal(t, 2, control.Epoch)

	// The read path agrees with the returned state.
	read, err := store.HeroDelegationControl(handle)
	require.NoError(t, err)
	assert.Equal(t, control, read)
}

func TestSetHeroDelegationControlRejectsUnknownAndArchivedHeroes(t *testing.T) {
	store, handle := controlTestStore(t)

	_, err := store.SetHeroDelegationControl("no-such-hero", false)
	assert.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, store.ArchiveHero(handle))
	_, err = store.SetHeroDelegationControl(handle, false)
	assert.ErrorIs(t, err, os.ErrNotExist)

	_, err = store.HeroDelegationControl("Bad Handle!")
	assert.Error(t, err)
}

func TestHeroDelegationControlConcurrentWritesSerialize(t *testing.T) {
	store, handle := controlTestStore(t)
	const writers = 8
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(enabled bool) {
			defer wg.Done()
			_, err := store.SetHeroDelegationControl(handle, enabled)
			assert.NoError(t, err)
		}(i%2 == 0)
	}
	wg.Wait()
	// Every writer flipped from the previous state or wrote the same value;
	// the file must be intact and the epoch must equal the number of actual
	// flips observed by the read path.
	control, err := store.HeroDelegationControl(handle)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, control.Epoch, 1)
	assert.LessOrEqual(t, control.Epoch, writers)
}

func TestHeroDelegationControlCorruptFileFailsClosed(t *testing.T) {
	store, handle := controlTestStore(t)
	require.NoError(t, os.MkdirAll(store.HeroDelegationControlDir(), 0o755))
	require.NoError(t, os.WriteFile(store.heroDelegationControlPath(), []byte("{not json"), 0o600))
	_, err := store.HeroDelegationControl(handle)
	assert.Error(t, err)
	_, err = store.SetHeroDelegationControl(handle, false)
	assert.Error(t, err)
}

func TestControlDirectoryStaysOutOfTheCatalog(t *testing.T) {
	store, handle := controlTestStore(t)
	_, err := store.SetHeroDelegationControl(handle, false)
	require.NoError(t, err)
	entries, err := store.ListHeroes()
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, handle, entries[0].ID)
	// objectIDPattern rejects the leading dot, the same exclusion .archive uses.
	assert.False(t, objectIDPattern.MatchString(heroControlDirName))
	assert.DirExists(t, filepath.Join(store.HeroesDir(), heroControlDirName))
}
