package fileconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// ApplyToolPolicyPatch applies a whole-row patch to a ToolPolicyConfig
// (design 一 Stage 2a). op.Set is the COMPLETE replacement ToolPolicyConfig —
// whole-row replacement, never a field-level merge (D6). The replacement may
// only TIGHTEN the base policy: a trusted workspace's config file is writable
// by the agent itself, so a patch that could loosen the policy would let the
// agent disable its own approval gate. The returned source records which layer
// won for audit; it defaults to "project".
func ApplyToolPolicyPatch(op PatchOp, base domain.ToolPolicyConfig) (domain.ToolPolicyConfig, string, error) {
	if op.ID == "" {
		return domain.ToolPolicyConfig{}, "", fmt.Errorf("policy patch id is required")
	}
	if len(op.Set) == 0 {
		return domain.ToolPolicyConfig{}, "", fmt.Errorf("policy patch set is required (whole-row replacement)")
	}
	if !json.Valid(op.Set) {
		return domain.ToolPolicyConfig{}, "", fmt.Errorf("policy patch %q is not valid JSON", op.ID)
	}
	var replacement domain.ToolPolicyConfig
	if err := json.Unmarshal(op.Set, &replacement); err != nil {
		return domain.ToolPolicyConfig{}, "", fmt.Errorf("decode policy patch %q: %w", op.ID, err)
	}
	if err := tightenOnly(base, replacement); err != nil {
		return domain.ToolPolicyConfig{}, "", fmt.Errorf("policy patch %q would loosen the base policy: %w", op.ID, err)
	}
	source := op.Source
	if source == "" {
		source = "project"
	}
	return replacement, source, nil
}

// tightenOnly rejects any replacement that is more permissive than base.
// Each field's zero value means something different (see agent/policy.go), so
// there is no single subset rule:
//   - allowedTools / allowedExecutables: empty = allow ALL, so clearing a
//     non-empty list loosens; narrowing an empty list to an explicit one tightens.
//   - allowedWriteRoots: empty = deny ALL, so plain path-containment subset is
//     correct in both directions. Containment is by path, not string membership:
//     /workspace -> /workspace/sub is a legal tightening.
//   - maxTimeoutSeconds: 0 = unlimited, so 0 may only stay 0 or become positive.
//   - maxInlineToolResultBytes: 0 = spill disabled; the two states are not
//     ordered by permissiveness, so any change is refused.
func tightenOnly(base, patch domain.ToolPolicyConfig) error {
	if patch.Mode != base.Mode {
		return fmt.Errorf("mode may not be changed by a patch (base %q, patch %q)", base.Mode, patch.Mode)
	}
	if err := narrowAllowlist(base.AllowedTools, patch.AllowedTools); err != nil {
		return fmt.Errorf("allowedTools: %w", err)
	}
	if err := narrowAllowlist(base.AllowedExecutables, patch.AllowedExecutables); err != nil {
		return fmt.Errorf("allowedExecutables: %w", err)
	}
	if err := narrowWriteRoots(base.AllowedWriteRoots, patch.AllowedWriteRoots); err != nil {
		return fmt.Errorf("allowedWriteRoots: %w", err)
	}
	for executable, subcommands := range base.DeniedSubcommands {
		for _, sub := range subcommands {
			if !containsString(patch.DeniedSubcommands[executable], sub) {
				return fmt.Errorf("deniedSubcommands: removing %q from %q is not allowed", sub, executable)
			}
		}
	}
	if patch.AllowPipes && !base.AllowPipes {
		return fmt.Errorf("allowPipes may only be turned off")
	}
	if patch.AllowCommandSubstitution && !base.AllowCommandSubstitution {
		return fmt.Errorf("allowCommandSubstitution may only be turned off")
	}
	if base.MaxTimeoutSeconds > 0 && (patch.MaxTimeoutSeconds <= 0 || patch.MaxTimeoutSeconds > base.MaxTimeoutSeconds) {
		return fmt.Errorf("maxTimeoutSeconds may only be lowered to a positive value (base %d, patch %d)", base.MaxTimeoutSeconds, patch.MaxTimeoutSeconds)
	}
	if patch.MaxInlineToolResultBytes != base.MaxInlineToolResultBytes {
		return fmt.Errorf("maxInlineToolResultBytes may not be changed by a patch")
	}
	for _, pattern := range base.RedactPatterns {
		if !containsString(patch.RedactPatterns, pattern) {
			return fmt.Errorf("redactPatterns: removing %q is not allowed", pattern)
		}
	}
	return nil
}

// narrowAllowlist governs lists whose empty value means "allow everything".
func narrowAllowlist(base, patch []string) error {
	if len(base) == 0 {
		return nil // empty -> empty (unchanged) or empty -> explicit (tightening)
	}
	if len(patch) == 0 {
		return fmt.Errorf("clearing a non-empty list would allow everything")
	}
	for _, value := range patch {
		if !containsString(base, value) {
			return fmt.Errorf("%q is not in the base list", value)
		}
	}
	return nil
}

// narrowWriteRoots governs lists whose empty value means "deny everything".
// Every patch root must sit inside some base root.
func narrowWriteRoots(base, patch []string) error {
	for _, root := range patch {
		candidate := filepath.Clean(root)
		covered := false
		for _, baseRoot := range base {
			baseRoot = filepath.Clean(baseRoot)
			if candidate == baseRoot || strings.HasPrefix(candidate, baseRoot+string(filepath.Separator)) {
				covered = true
				break
			}
		}
		if !covered {
			return fmt.Errorf("%q is not inside any base write root", root)
		}
	}
	return nil
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

// LoadWorkspaceToolPolicyPatch reads the `toolPolicyPatch` section from a
// trusted workspace's <canonicalRoot>/.ennote/config.json, or returns nil when
// the file or the section is absent. The caller owns the trust gate: this
// function MUST only be called after the workspace has been verified trusted.
func LoadWorkspaceToolPolicyPatch(canonicalRoot string) (*PatchOp, error) {
	path := filepath.Join(canonicalRoot, ".ennote", "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read workspace tool policy patch %s: %w", path, err)
	}
	var doc struct {
		ToolPolicyPatch json.RawMessage `json:"toolPolicyPatch,omitempty"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse workspace tool policy patch %s: %w", path, err)
	}
	if len(doc.ToolPolicyPatch) == 0 {
		return nil, nil
	}
	var op PatchOp
	if err := json.Unmarshal(doc.ToolPolicyPatch, &op); err != nil {
		return nil, fmt.Errorf("decode workspace tool policy patch: %w", err)
	}
	return &op, nil
}
