package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/agent"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
	"github.com/seqyuan/ennote/ennoworker/internal/hooks"
	"github.com/seqyuan/ennote/ennoworker/internal/projectcontext"
	"github.com/seqyuan/ennote/ennoworker/internal/skills"
	"github.com/seqyuan/ennote/ennoworker/internal/systemprompt"
	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
)

// heroPreloadSegments returns the frozen preload Skills of a Hero as inlined
// prompt segments. Preload Skills are data injected at execution time and do
// not require filesystem access, so they remain available even when the read
// tool is not in the Hero allowlist.
//
// Each segment names the exact frozen Hero version that carried the preload
// binding, so the composition record shows which Hero version put which Skill
// body into the prompt.
//
// A preload Skill frozen with a content digest is pinned: the on-disk Skill must
// still hash to exactly that digest, otherwise the Run fails closed. Legacy
// snapshots without FrozenSkills keep their historical behavior: the current
// on-disk body is used and a missing Skill is skipped defensively.
func (e *agentExecutor) heroPreloadSegments(hero *domain.FrozenHeroExecution) ([]systemprompt.Segment, error) {
	if hero == nil {
		return nil, nil
	}
	var preloads []string
	for _, entry := range hero.Skills.Entries {
		if entry.Mode == domain.HeroSkillPreload {
			preloads = append(preloads, strings.TrimSpace(entry.SkillID))
		}
	}
	if len(preloads) == 0 {
		return nil, nil
	}
	loaded := make(map[string]*skills.LoadedSkill)
	for _, skill := range skills.Discover(e.skillsDir, e.builtinDir) {
		loaded[skill.Manifest.ID] = skill
	}
	source := fmt.Sprintf("hero:%s@%d", hero.Handle, hero.Version)
	segments := make([]systemprompt.Segment, 0, len(preloads))
	for _, id := range preloads {
		skill, ok := loaded[id]
		digest, _ := hero.FrozenSkills.Digest(id)
		if digest == "" {
			// Unpinned legacy preload: Publish validation already guaranteed the
			// Skill existed, so skip defensively if the on-disk catalog changed.
			if !ok {
				continue
			}
			segments = append(segments, systemprompt.SkillSegment(id, skill.PromptText, source))
			continue
		}
		if !ok {
			return nil, domain.NewCodedError(domain.ErrorSkillNotFound,
				fmt.Errorf("hero preload skill %q for hero %s@%d is unavailable: the Hero revision pinned "+
					"its content (%s) but the current Skill catalog no longer contains it. Restore the Skill or publish "+
					"a new Hero revision", id, hero.Handle, hero.Version, digest))
		}
		if digest != skill.ContentHash {
			return nil, domain.NewCodedError(domain.ErrorSkillNotFound,
				fmt.Errorf("hero preload skill %q for hero %s@%d does not match its frozen content digest "+
					"(frozen %s, on-disk %s): the Skill changed after this Hero revision was published, so the Run "+
					"refuses to execute unpinned content. Restore the frozen Skill content or publish a new Hero revision",
					id, hero.Handle, hero.Version, digest, skill.ContentHash))
		}
		segments = append(segments, systemprompt.SkillSegment(id, skill.PromptText, source))
	}
	return segments, nil
}

// heroPreloadPrompt is the composed text of heroPreloadSegments.
func (e *agentExecutor) heroPreloadPrompt(hero *domain.FrozenHeroExecution) (string, error) {
	segments, err := e.heroPreloadSegments(hero)
	if err != nil {
		return "", err
	}
	prompt, _ := systemprompt.Compose(segments)
	return prompt, nil
}

// taskPreloadSegments renders explicit task Skills as an additive overlay. Hero
// preload Skills are rendered separately and are de-duplicated here; explicit
// task Skills must still exist in the current catalog so a removed or invalid
// frozen binding fails loudly rather than silently weakening the task.
//
// A ref that was frozen with a content digest is pinned: the on-disk Skill must
// still hash to exactly that digest, otherwise the Run fails closed instead of
// silently executing different Skill content than the published Flow froze.
// An unpinned ref (empty digest) only exists for references written before
// content pinning, or for model-authored delegate_tasks Skill lists; those keep
// their historical behavior.
func (e *agentExecutor) taskPreloadSegments(hero *domain.FrozenHeroExecution, frozen domain.FrozenSkillRefs,
	source string) ([]systemprompt.Segment, error) {
	if len(frozen) == 0 {
		return nil, nil
	}
	loaded := make(map[string]*skills.LoadedSkill)
	for _, skill := range skills.Discover(e.skillsDir, e.builtinDir) {
		loaded[skill.Manifest.ID] = skill
	}
	heroPreloads := make(map[string]struct{})
	if hero != nil {
		for _, entry := range hero.Skills.Entries {
			if entry.Mode == domain.HeroSkillPreload {
				heroPreloads[strings.TrimSpace(entry.SkillID)] = struct{}{}
			}
		}
	}
	seen := make(map[string]struct{}, len(frozen))
	segments := make([]systemprompt.Segment, 0, len(frozen))
	for _, ref := range frozen {
		id := strings.TrimSpace(ref.ID)
		skill, ok := loaded[id]
		if !ok {
			return nil, domain.NewCodedError(domain.ErrorSkillNotFound,
				fmt.Errorf("task skill %q for %s is unavailable", id, source))
		}
		// Verify the pinned content before any de-duplication: even when the
		// Hero already preloads this Skill, the task froze a specific body and
		// a changed catalog must not slip through another path.
		if ref.Digest != "" && ref.Digest != skill.ContentHash {
			return nil, domain.NewCodedError(domain.ErrorSkillNotFound,
				fmt.Errorf("task skill %q for %s does not match its frozen content digest "+
					"(frozen %s, on-disk %s): the Skill changed after this flow task was frozen, so the Run "+
					"refuses to execute unpinned content. Restore the frozen Skill content or publish a new flow revision",
					id, source, ref.Digest, skill.ContentHash))
		}
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		seen[id] = struct{}{}
		if _, inherited := heroPreloads[id]; inherited {
			continue
		}
		segments = append(segments, systemprompt.SkillSegment(id, skill.PromptText, source))
	}
	return segments, nil
}

// taskPreloadPrompt is the composed text of taskPreloadSegments.
func (e *agentExecutor) taskPreloadPrompt(hero *domain.FrozenHeroExecution, frozen domain.FrozenSkillRefs) (string, error) {
	segments, err := e.taskPreloadSegments(hero, frozen, "task")
	if err != nil {
		return "", err
	}
	prompt, _ := systemprompt.Compose(segments)
	return prompt, nil
}

// buildTrustedSkillVars returns the trusted template variables for Skill
// prompt rendering based on the current sandbox mode and snapshot path.
func buildTrustedSkillVars(mode workspace.SandboxMode, snapPath string) map[string]string {
	vars := map[string]string{
		"skill_dir": snapPath,
	}
	switch mode {
	case workspace.SandboxBubblewrap:
		vars["workspace"] = "/workspace"
	case workspace.SandboxNone:
		vars["workspace"] = "."
	}
	return vars
}

func (e *agentExecutor) resolveAndFreezeHooks(ctx context.Context, run *domain.AgentRun, wSpace *domain.ProjectWorkspace, effective *domain.EffectiveRunConfig, canonicalRoot string, trusted bool, trustedAt time.Time) error {
	// Load configuration layers.
	globalLayer, err := hooks.LoadGlobalHookLayer(e.homeDir)
	if err != nil {
		return err
	}
	envLayer, err := hooks.LoadEnvHookLayer(e.homeDir)
	if err != nil {
		return err
	}

	// Workspace hooks only when trusted.
	var wsLayer *hooks.HookLayer
	if trusted {
		wsLayer, err = hooks.LoadWorkspaceHookLayer(canonicalRoot)
		if err != nil {
			return err
		}
	}

	// Resolve the merged hook set.
	resolved, err := hooks.ResolveHookSet(globalLayer, envLayer, wsLayer)
	if err != nil {
		return err
	}

	// Compute frozen hook config.
	digest, _ := resolved.Digest()
	encoded, err := json.Marshal(resolved)
	if err != nil {
		return fmt.Errorf("encode resolved hooks: %w", err)
	}

	effective.HookConfig = domain.EffectiveHookConfig{
		ResolvedHookSet: encoded,
		HookSetDigest:   fmt.Sprintf("%x", digest),
		WorkspaceID:     wSpace.ID,
		WorkspaceRoot:   canonicalRoot,
		TrustedAt:       trustedAt,
	}

	// Freeze workspace security snapshot (independent of hooks)
	effective.WorkspaceSecurity = &domain.WorkspaceSecuritySnapshot{
		WorkspaceID:   wSpace.ID,
		CanonicalRoot: canonicalRoot,
		Trusted:       trusted,
		TrustedAt:     trustedAt,
	}

	// Persist the updated effective config with hooks frozen.
	updatedConfig, err := json.Marshal(effective)
	if err != nil {
		return fmt.Errorf("encode effective config with hooks: %w", err)
	}
	_, err = e.db.ExecContext(ctx, `UPDATE agent_runs SET effective_config_json = ? WHERE id = ?`,
		string(updatedConfig), run.ID)
	if err != nil {
		return fmt.Errorf("freeze hooks in effective config: %w", err)
	}
	run.EffectiveConfig = updatedConfig

	return nil
}

// applyWorkspaceToolPolicy applies a trusted workspace's toolPolicyPatch and
// toolPolicyHooks to the effective config for a FRESH run only (design 一
// Stage 2a/2b). Resume (run.BaseMessageID already set) and untrusted workspaces
// are no-ops: the already-frozen config must not be re-derived from files (G5).
// verifyWorkspaceConfigPinned fails closed when the workspace config differs
// from what was approved at trust-grant time. The trust record lives outside
// the workspace, but the config it authorizes lives inside the writable root,
// so a trusted workspace could otherwise rewrite its own hooks/policy patch
// after approval. A record without a pinned digest (pre-pinning grant, or no
// config at grant time) approves no config: any config present now is refused.
func (e *agentExecutor) verifyWorkspaceConfigPinned(workspaceID, canonicalRoot string) error {
	current, err := workspace.WorkspaceConfigDigest(canonicalRoot)
	if err != nil {
		return domain.NewCodedError(domain.ErrorWorkspaceConfigChanged, err)
	}
	record, err := e.trustStore.Record(workspaceID, canonicalRoot)
	if err != nil {
		return fmt.Errorf("read trust record: %w", err)
	}
	approved := ""
	if record != nil {
		approved = record.ApprovedConfigDigest
	}
	if approved != current {
		return domain.NewCodedError(domain.ErrorWorkspaceConfigChanged,
			fmt.Errorf("workspace config changed since trust was granted (current digest %s); re-approve the workspace in the Files panel to run its hooks and tool policy patch", current))
	}
	return nil
}

func (e *agentExecutor) applyWorkspaceToolPolicy(ctx context.Context, run *domain.AgentRun, effective *domain.EffectiveRunConfig, canonicalRoot string, trusted bool) error {
	if !trusted || run.BaseMessageID != "" {
		return nil
	}
	patch, err := fileconfig.LoadWorkspaceToolPolicyPatch(canonicalRoot)
	if err != nil {
		return fmt.Errorf("tool policy patch: %w", err)
	}
	if patch != nil {
		if patch.ID != effective.ToolPolicy.ID {
			return domain.NewCodedError(domain.ErrorToolPolicyFailed,
				fmt.Errorf("tool policy patch id %q does not match effective profile %q", patch.ID, effective.ToolPolicy.ID))
		}
		var baseConfig domain.ToolPolicyConfig
		if decodeErr := json.Unmarshal(effective.ToolPolicy.Config, &baseConfig); decodeErr != nil {
			return domain.NewCodedError(domain.ErrorToolPolicyFailed,
				fmt.Errorf("decode effective tool policy config: %w", decodeErr))
		}
		patchedConfig, source, applyErr := fileconfig.ApplyToolPolicyPatch(*patch, baseConfig)
		if applyErr != nil {
			return domain.NewCodedError(domain.ErrorToolPolicyFailed, applyErr)
		}
		encoded, encodeErr := json.Marshal(patchedConfig)
		if encodeErr != nil {
			return domain.NewCodedError(domain.ErrorToolPolicyFailed, encodeErr)
		}
		effective.ToolPolicy.Config = encoded
		slog.Debug("tool policy patch applied", "run", run.ID, "source", source, "policyID", effective.ToolPolicy.ID)
	}
	projectHooks, hooksErr := agent.LoadWorkspaceToolPolicyHooks(canonicalRoot)
	if hooksErr != nil {
		return fmt.Errorf("tool policy hooks: %w", hooksErr)
	}
	for _, hook := range projectHooks {
		if _, compileErr := agent.CompileProjectHook(hook); compileErr != nil {
			return domain.NewCodedError(domain.ErrorToolPolicyFailed, compileErr)
		}
	}
	effective.ToolPolicyHooks = projectHooks
	return nil
}

func (e *agentExecutor) loadProjectContext(canonicalRoot string, trusted bool) (*projectcontext.Context, error) {
	sec := projectcontext.SecurityContext{
		WorkspaceID:   "", // not needed for context loading
		CanonicalRoot: canonicalRoot,
		Trusted:       trusted,
	}
	return projectcontext.Load(sec, e.homeDir)
}

func (e *agentExecutor) loadProjectWorkspace(ctx context.Context, sessionID string) (*domain.ProjectWorkspace, error) {
	// V2: workspaces resolve from the file-native project store; the legacy
	// global project_workspaces SQL table was removed.
	if e.projects == nil {
		return nil, fmt.Errorf("file-backed project store is required to resolve a workspace")
	}
	session, err := e.sessionDB.FindByID(ctx, sessionID)
	if err != nil || session == nil {
		return nil, fmt.Errorf("session not found: %w", err)
	}
	workspaceRecord, err := e.projects.FindWorkspaceByProjectID(ctx, session.ProjectID)
	if err != nil || workspaceRecord == nil {
		return nil, fmt.Errorf("workspace not found for project %s: %w", session.ProjectID, err)
	}
	return workspaceRecord, nil
}
