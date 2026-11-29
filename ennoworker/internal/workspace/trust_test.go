package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTrustStoreBasicOperations(t *testing.T) {
	dir := t.TempDir()
	store, err := NewTrustStore(dir)
	require.NoError(t, err)

	// Initially not trusted.
	trusted, err := store.IsTrusted("ws-1", "/data/project-a")
	require.NoError(t, err)
	assert.False(t, trusted)

	// Trust.
	require.NoError(t, store.Trust("ws-1", "/data/project-a"))
	trusted, err = store.IsTrusted("ws-1", "/data/project-a")
	require.NoError(t, err)
	assert.True(t, trusted)

	// Root mismatch -> not trusted.
	trusted, err = store.IsTrusted("ws-1", "/data/project-b")
	require.NoError(t, err)
	assert.False(t, trusted)

	// ID mismatch -> not trusted.
	trusted, err = store.IsTrusted("ws-2", "/data/project-a")
	require.NoError(t, err)
	assert.False(t, trusted)
}

func TestTrustStoreRevoke(t *testing.T) {
	dir := t.TempDir()
	store, err := NewTrustStore(dir)
	require.NoError(t, err)

	require.NoError(t, store.Trust("ws-1", "/data/a"))
	require.NoError(t, store.Trust("ws-2", "/data/b"))

	list, err := store.List()
	require.NoError(t, err)
	assert.Len(t, list, 2)

	require.NoError(t, store.Revoke("ws-1"))
	list, err = store.List()
	require.NoError(t, err)
	assert.Len(t, list, 1)
	assert.Equal(t, "ws-2", list[0].WorkspaceID)

	trusted, err := store.IsTrusted("ws-1", "/data/a")
	require.NoError(t, err)
	assert.False(t, trusted)
}

func TestTrustStoreUpdateCanonicalRoot(t *testing.T) {
	dir := t.TempDir()
	store, err := NewTrustStore(dir)
	require.NoError(t, err)

	require.NoError(t, store.Trust("ws-1", "/data/old"))
	require.NoError(t, store.Trust("ws-1", "/data/new"))

	// Old root is no longer trusted.
	trusted, err := store.IsTrusted("ws-1", "/data/old")
	require.NoError(t, err)
	assert.False(t, trusted)

	// New root is trusted.
	trusted, err = store.IsTrusted("ws-1", "/data/new")
	require.NoError(t, err)
	assert.True(t, trusted)

	// Only one record exists.
	list, err := store.List()
	require.NoError(t, err)
	assert.Len(t, list, 1)
}

func TestTrustStorePersistence(t *testing.T) {
	dir := t.TempDir()
	store, err := NewTrustStore(dir)
	require.NoError(t, err)
	require.NoError(t, store.Trust("ws-1", "/data/a"))

	// Reopen and verify.
	store2, err := NewTrustStore(dir)
	require.NoError(t, err)
	trusted, err := store2.IsTrusted("ws-1", "/data/a")
	require.NoError(t, err)
	assert.True(t, trusted)
}

func writeTrustWorkspaceConfig(t *testing.T, root, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".ennote"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".ennote", "config.json"), []byte(content), 0o600))
}

// TestTrustPinsWorkspaceConfigDigest pins the H2 fix: Trust() records the
// digest of the config present at grant time, and Record exposes it.
func TestTrustPinsWorkspaceConfigDigest(t *testing.T) {
	root := t.TempDir()
	writeTrustWorkspaceConfig(t, root, `{"toolPolicyHooks":[{"kind":"deny","code":"block_rm"}]}`)

	store, err := NewTrustStore(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, store.Trust("ws-1", root))

	record, err := store.Record("ws-1", root)
	require.NoError(t, err)
	require.NotNil(t, record)
	expected, err := WorkspaceConfigDigest(root)
	require.NoError(t, err)
	assert.NotEmpty(t, expected)
	assert.Equal(t, expected, record.ApprovedConfigDigest)

	// Reformatting the same JSON does not change the digest; changing content does.
	writeTrustWorkspaceConfig(t, root, "{\n  \"toolPolicyHooks\": [ { \"code\": \"block_rm\", \"kind\": \"deny\" } ]\n}")
	reformatted, err := WorkspaceConfigDigest(root)
	require.NoError(t, err)
	assert.Equal(t, expected, reformatted)

	writeTrustWorkspaceConfig(t, root, `{"toolPolicyHooks":[{"kind":"deny","code":"other"}]}`)
	changed, err := WorkspaceConfigDigest(root)
	require.NoError(t, err)
	assert.NotEqual(t, expected, changed)

	// Re-granting trust re-pins to the new content.
	require.NoError(t, store.Trust("ws-1", root))
	record, err = store.Record("ws-1", root)
	require.NoError(t, err)
	assert.Equal(t, changed, record.ApprovedConfigDigest)
}

// TestTrustWithoutConfigPinsEmptyDigest covers the no-config grant: digest ""
// means only "no config" is approved.
func TestTrustWithoutConfigPinsEmptyDigest(t *testing.T) {
	root := t.TempDir()
	store, err := NewTrustStore(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, store.Trust("ws-1", root))

	record, err := store.Record("ws-1", root)
	require.NoError(t, err)
	require.NotNil(t, record)
	assert.Empty(t, record.ApprovedConfigDigest)

	digest, err := WorkspaceConfigDigest(root)
	require.NoError(t, err)
	assert.Empty(t, digest)

	// A config appearing after the grant changes the digest.
	writeTrustWorkspaceConfig(t, root, `{}`)
	digest, err = WorkspaceConfigDigest(root)
	require.NoError(t, err)
	assert.NotEmpty(t, digest)

	// Unknown pair returns nil, not an error.
	record, err = store.Record("ws-2", root)
	require.NoError(t, err)
	assert.Nil(t, record)
}

// TestWorkspaceConfigDigestMalformedFails pins fail-loud on unreadable config:
// a malformed file must never silently digest as absent.
func TestWorkspaceConfigDigestMalformedFails(t *testing.T) {
	root := t.TempDir()
	writeTrustWorkspaceConfig(t, root, `{not json`)
	_, err := WorkspaceConfigDigest(root)
	require.Error(t, err)

	store, err := NewTrustStore(t.TempDir())
	require.NoError(t, err)
	require.Error(t, store.Trust("ws-1", root))
	trusted, err := store.IsTrusted("ws-1", root)
	require.NoError(t, err)
	assert.False(t, trusted)
}
