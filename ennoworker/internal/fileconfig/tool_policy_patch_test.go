package fileconfig

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

func TestApplyToolPolicyPatchWholeRowReplacement(t *testing.T) {
	// A patch replaces the whole config with a DIFFERENT field set — no merge.
	// Narrowing an empty (allow-all) list to an explicit one is a tightening.
	patched, source, err := ApplyToolPolicyPatch(PatchOp{
		ID:     "policy-profile-1",
		Source: "project",
		Set:    json.RawMessage(`{"mode":"auto","allowedTools":["read","write","custom"]}`),
	}, domain.ToolPolicyConfig{Mode: "auto"})
	require.NoError(t, err)
	assert.Equal(t, "project", source)
	assert.Equal(t, []string{"read", "write", "custom"}, patched.AllowedTools)
	assert.Equal(t, "auto", patched.Mode)
	// Fields absent from the patch are zero — the previous layer's values are
	// never carried over.
	assert.Empty(t, patched.RedactPatterns)
	assert.Empty(t, patched.AllowedExecutables)
}

func TestApplyToolPolicyPatchDefaultsSource(t *testing.T) {
	patched, source, err := ApplyToolPolicyPatch(PatchOp{
		ID:  "policy-profile-1",
		Set: json.RawMessage(`{"mode":"ask"}`),
	}, domain.ToolPolicyConfig{Mode: "ask"})
	require.NoError(t, err)
	assert.Equal(t, "project", source)
	assert.Equal(t, "ask", patched.Mode)
}

func TestApplyToolPolicyPatchRejectsInvalid(t *testing.T) {
	_, _, err := ApplyToolPolicyPatch(PatchOp{ID: "", Set: json.RawMessage(`{}`)}, domain.ToolPolicyConfig{})
	assert.Error(t, err)

	_, _, err = ApplyToolPolicyPatch(PatchOp{ID: "p1", Set: nil}, domain.ToolPolicyConfig{})
	assert.Error(t, err)

	_, _, err = ApplyToolPolicyPatch(PatchOp{ID: "p1", Set: json.RawMessage(`{invalid`)}, domain.ToolPolicyConfig{})
	assert.Error(t, err)
}

// The workspace config file is writable by the agent itself, so a patch may
// only tighten. Each field's zero value means something different; these cases
// pin the per-field direction, including the two shapes a naive subset rule
// gets backwards (empty base + explicit list, non-empty base + cleared list).
func TestApplyToolPolicyPatchTightenOnly(t *testing.T) {
	cases := []struct {
		name    string
		base    domain.ToolPolicyConfig
		patch   string
		allowed bool
	}{
		{
			name:    "mode change to allow_existing_behavior refused",
			base:    domain.ToolPolicyConfig{Mode: "auto"},
			patch:   `{"mode":"allow_existing_behavior"}`,
			allowed: false,
		},
		{
			name:    "mode change even toward stricter refused",
			base:    domain.ToolPolicyConfig{Mode: "auto"},
			patch:   `{"mode":"discuss"}`,
			allowed: false,
		},
		{
			name:    "empty base allowlist narrowed to explicit list allowed",
			base:    domain.ToolPolicyConfig{Mode: "auto"},
			patch:   `{"mode":"auto","allowedTools":["read","ls"]}`,
			allowed: true,
		},
		{
			name:    "non-empty allowlist cleared to empty refused",
			base:    domain.ToolPolicyConfig{Mode: "ask", AllowedTools: []string{"read", "ls"}},
			patch:   `{"mode":"ask","allowedTools":[]}`,
			allowed: false,
		},
		{
			name:    "allowlist superset refused",
			base:    domain.ToolPolicyConfig{Mode: "ask", AllowedTools: []string{"read"}},
			patch:   `{"mode":"ask","allowedTools":["read","write"]}`,
			allowed: false,
		},
		{
			name:    "allowlist subset allowed",
			base:    domain.ToolPolicyConfig{Mode: "ask", AllowedTools: []string{"read", "ls"}},
			patch:   `{"mode":"ask","allowedTools":["read"]}`,
			allowed: true,
		},
		{
			name:    "executables cleared refused",
			base:    domain.ToolPolicyConfig{Mode: "ask", AllowedExecutables: []string{"git", "ls"}},
			patch:   `{"mode":"ask"}`,
			allowed: false,
		},
		{
			name:    "executables narrowed from empty allowed",
			base:    domain.ToolPolicyConfig{Mode: "auto"},
			patch:   `{"mode":"auto","allowedExecutables":["git"]}`,
			allowed: true,
		},
		{
			name:    "write root narrowed to subdirectory allowed",
			base:    domain.ToolPolicyConfig{Mode: "auto", AllowedWriteRoots: []string{"/workspace"}},
			patch:   `{"mode":"auto","allowedWriteRoots":["/workspace/sub"]}`,
			allowed: true,
		},
		{
			name:    "write root outside base refused",
			base:    domain.ToolPolicyConfig{Mode: "auto", AllowedWriteRoots: []string{"/workspace"}},
			patch:   `{"mode":"auto","allowedWriteRoots":["/etc"]}`,
			allowed: false,
		},
		{
			name:    "write roots added to empty base refused",
			base:    domain.ToolPolicyConfig{Mode: "auto"},
			patch:   `{"mode":"auto","allowedWriteRoots":["/workspace"]}`,
			allowed: false,
		},
		{
			name:    "write roots cleared allowed (deny all)",
			base:    domain.ToolPolicyConfig{Mode: "auto", AllowedWriteRoots: []string{"/workspace"}},
			patch:   `{"mode":"auto"}`,
			allowed: true,
		},
		{
			name:    "denied subcommand removed refused",
			base:    domain.ToolPolicyConfig{Mode: "auto", DeniedSubcommands: map[string][]string{"git": {"push"}}},
			patch:   `{"mode":"auto","deniedSubcommands":{"git":[]}}`,
			allowed: false,
		},
		{
			name:    "denied subcommand key dropped refused",
			base:    domain.ToolPolicyConfig{Mode: "auto", DeniedSubcommands: map[string][]string{"git": {"push"}}},
			patch:   `{"mode":"auto"}`,
			allowed: false,
		},
		{
			name:    "denied subcommands added allowed",
			base:    domain.ToolPolicyConfig{Mode: "auto", DeniedSubcommands: map[string][]string{"git": {"push"}}},
			patch:   `{"mode":"auto","deniedSubcommands":{"git":["push","clean"],"npm":["publish"]}}`,
			allowed: true,
		},
		{
			name:    "pipes turned on refused",
			base:    domain.ToolPolicyConfig{Mode: "auto"},
			patch:   `{"mode":"auto","allowPipes":true}`,
			allowed: false,
		},
		{
			name:    "pipes turned off allowed",
			base:    domain.ToolPolicyConfig{Mode: "auto", AllowPipes: true},
			patch:   `{"mode":"auto"}`,
			allowed: true,
		},
		{
			name:    "command substitution turned on refused",
			base:    domain.ToolPolicyConfig{Mode: "auto"},
			patch:   `{"mode":"auto","allowCommandSubstitution":true}`,
			allowed: false,
		},
		{
			name:    "timeout raised refused",
			base:    domain.ToolPolicyConfig{Mode: "auto", MaxTimeoutSeconds: 300},
			patch:   `{"mode":"auto","maxTimeoutSeconds":600}`,
			allowed: false,
		},
		{
			name:    "timeout removed to unlimited refused",
			base:    domain.ToolPolicyConfig{Mode: "auto", MaxTimeoutSeconds: 300},
			patch:   `{"mode":"auto"}`,
			allowed: false,
		},
		{
			name:    "timeout lowered allowed",
			base:    domain.ToolPolicyConfig{Mode: "auto", MaxTimeoutSeconds: 300},
			patch:   `{"mode":"auto","maxTimeoutSeconds":60}`,
			allowed: true,
		},
		{
			name:    "timeout set from unlimited allowed",
			base:    domain.ToolPolicyConfig{Mode: "auto"},
			patch:   `{"mode":"auto","maxTimeoutSeconds":60}`,
			allowed: true,
		},
		{
			name:    "spill bytes changed refused",
			base:    domain.ToolPolicyConfig{Mode: "auto", MaxInlineToolResultBytes: 4096},
			patch:   `{"mode":"auto","maxInlineToolResultBytes":0}`,
			allowed: false,
		},
		{
			name:    "redact pattern removed refused",
			base:    domain.ToolPolicyConfig{Mode: "auto", RedactPatterns: []string{"token"}},
			patch:   `{"mode":"auto"}`,
			allowed: false,
		},
		{
			name:    "redact patterns added allowed",
			base:    domain.ToolPolicyConfig{Mode: "auto", RedactPatterns: []string{"token"}},
			patch:   `{"mode":"auto","redactPatterns":["token","secret"]}`,
			allowed: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ApplyToolPolicyPatch(PatchOp{ID: "p1", Set: json.RawMessage(tc.patch)}, tc.base)
			if tc.allowed {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, "would loosen")
			}
		})
	}
}
