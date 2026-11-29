package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The runtime I/O dir lives under ENNOTE_HOME; a workspace root that contains
// or equals it would bind the bootstrap token and hook/policy config into the
// sandbox. These tests pin the overlap check as a security boundary in both
// sandbox modes, including the empty-runtimeDir fail-closed shape.
func TestManagerRejectsRuntimeOverlapInEveryMode(t *testing.T) {
	for _, mode := range []SandboxMode{SandboxNone, SandboxBubblewrap} {
		t.Run(string(mode), func(t *testing.T) {
			home := t.TempDir()
			ennoteHome := filepath.Join(home, ".ennote")
			ioDir := filepath.Join(ennoteHome, "runtime", "runs", "run1", "io")
			require.NoError(t, os.MkdirAll(ioDir, 0o700))

			_, err := NewManager(home, ioDir, "", mode)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "runtime I/O overlap")

			_, err = NewManager(ennoteHome, ioDir, "", mode)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "runtime I/O overlap")

			_, err = NewManagerWithSkills(home, ioDir, "", mode)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "runtime I/O overlap")
		})
	}
}

func TestManagerAllowsNonOverlappingRuntime(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, "code", "myproj")
	ioDir := filepath.Join(home, ".ennote", "runtime", "runs", "run1", "io")
	require.NoError(t, os.MkdirAll(project, 0o755))
	require.NoError(t, os.MkdirAll(ioDir, 0o700))

	manager, err := NewManager(project, ioDir, "", SandboxNone)
	require.NoError(t, err)
	assert.NotNil(t, manager)
}

func TestManagerRejectsEmptyRuntimeDir(t *testing.T) {
	for _, root := range []string{t.TempDir(), filepath.Join(t.TempDir(), ".ennote")} {
		require.NoError(t, os.MkdirAll(root, 0o755))
		_, err := NewManager(root, "", "", SandboxNone)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "runtime I/O dir is required")
	}
}
