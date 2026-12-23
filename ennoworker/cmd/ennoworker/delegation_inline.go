package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/agent"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
)

// The temporary (inline) Hero: the Host authors a prompt for one task and the
// Worker synthesizes the frozen HeroDefinition, deriving every permission fact
// from the parent Run's frozen config. The Host can never grant a child more
// than it holds itself: tools are intersected with the parent's effective tool
// set, the permission ceiling IS the parent's mode, write authority appears
// only when the parent itself may write, and the budget is a fixed ceiling.
// The inline Hero is never published, never @-addressable, never reusable, and
// cannot delegate further (the depth-one gate already refuses depth-1 parents).
const inlinePromptMaxBytes = 4096

// inlineBudgetCeiling caps every inline task regardless of what the Host asks
// for; the task budget must fit inside it (validateDelegationBudget).
var inlineBudgetCeiling = domain.DelegationBudgetCeiling{
	MaxModelCalls: 6, MaxToolCalls: 16, MaxTotalTokens: 60000,
	MaxOutputTokens: 8000, MaxCostUSDMicros: 400000, MaxWallTimeMS: 300000,
}

// validateInlineSpec enforces the shape rules the schema cannot express alone.
func validateInlineSpec(spec domain.TaskSpec) error {
	if spec.Inline == nil {
		return nil
	}
	prompt := spec.Inline.Prompt
	if len(strings.TrimSpace(prompt)) == 0 || len(prompt) > inlinePromptMaxBytes {
		return fmt.Errorf("task %q inline.prompt must contain 1 to %d bytes", spec.Name, inlinePromptMaxBytes)
	}
	return nil
}

// parentMayWrite reports whether the parent Run's frozen policy allows file
// mutation at all: discuss is always read-only; ask/auto may write (ask still
// approves each tool call). The write tool must also survive the parent's tool
// policy, otherwise the authority would describe a capability nobody has.
func parentMayWrite(parent *domain.EffectiveRunConfig) bool {
	var config domain.ToolPolicyConfig
	if err := json.Unmarshal(parent.ToolPolicy.Config, &config); err != nil {
		return false
	}
	if config.Mode == string(domain.PermissionDiscuss) {
		return false
	}
	return agent.AllowsTool(parent.ToolPolicy.Config, "write")
}

// synthesizeInlineSnapshot builds the frozen Hero identity for one inline task.
// The object id embeds the parent Run and the task name so invocation and
// concurrency counting (which groups by the object-id prefix of the version
// ref) treats every inline task as its own object.
func synthesizeInlineSnapshot(ctx context.Context, models *store.ModelRepo, parent *domain.EffectiveRunConfig,
	parentRunID string, spec domain.TaskSpec) (*store.DelegationHeroSnapshot, error) {
	if err := validateInlineSpec(spec); err != nil {
		return nil, err
	}
	inline := spec.Inline
	modelID := parent.ModelProfileID
	if inline.Model != "" {
		if models == nil {
			return nil, fmt.Errorf("task %q inline.model needs a model catalog", spec.Name)
		}
		resolved, err := models.ResolvePortableRef(ctx, inline.Model)
		if err != nil {
			return nil, fmt.Errorf("task %q inline.model: %w", spec.Name, err)
		}
		modelID = resolved.ID
	}
	requested := inline.AllowedTools
	if len(requested) == 0 {
		requested = domain.InlineDefaultTools
	}
	tools := make([]string, 0, len(requested))
	for _, tool := range requested {
		tool = strings.TrimSpace(tool)
		if tool == "" {
			continue
		}
		if agent.AllowsTool(parent.ToolPolicy.Config, tool) {
			tools = append(tools, tool)
		}
	}
	if len(tools) == 0 {
		return nil, fmt.Errorf("task %q inline.allowedTools has no tool the parent Run may use", spec.Name)
	}
	authority := domain.HeroAuthorityReadOnly
	if inline.Write && parentMayWrite(parent) {
		authority = domain.HeroAuthorityWriteWorkspace
	}
	var policyConfig domain.ToolPolicyConfig
	if err := json.Unmarshal(parent.ToolPolicy.Config, &policyConfig); err != nil {
		return nil, fmt.Errorf("task %q: parent tool policy is unreadable: %w", spec.Name, err)
	}
	definition := domain.HeroDefinition{
		SchemaVersion: 1,
		HeroPrompt:    inline.Prompt,
		ModelBinding: domain.HeroModelBinding{
			ModelProfileID: modelID, ThinkingEffort: parent.ThinkingEffort, FallbackModelProfileIDs: []string{},
		},
		Skills:            domain.HeroSkills{Entries: []domain.HeroSkillEntry{}},
		Authority:         authority,
		PermissionCeiling: domain.PermissionMode(policyConfig.Mode),
		AllowedTools:      tools,
		ContextPolicy: domain.HeroContextPolicy{
			DefaultMode: domain.HeroContextTask, AllowedModes: []domain.HeroContextMode{domain.HeroContextTask},
		},
		DelegationPolicy: domain.HeroDelegationPolicy{
			Admission: domain.DelegationAutoWithinBudget, AllowedCallerKinds: []string{"host"},
			AllowedStrategies:          []string{"single", "parallel"},
			MaxInvocationsPerParentRun: 1, MaxConcurrentInstances: 1,
			BudgetCeiling: inlineBudgetCeiling,
		},
		OutputContract: "text-v1", MaxLoopIterations: 8,
	}
	objectID := "inline:" + parentRunID + ":" + spec.Name
	versionID := objectID + "@1"
	definitionJSON, err := json.Marshal(definition)
	if err != nil {
		return nil, fmt.Errorf("encode inline hero %q: %w", spec.Name, err)
	}
	meta, err := store.NewDelegationHeroMeta(versionID, definitionJSON)
	if err != nil {
		return nil, fmt.Errorf("freeze inline hero %q: %w", spec.Name, err)
	}
	meta.Handle = spec.Name
	meta.DisplayName = spec.Name
	return &store.DelegationHeroSnapshot{
		HeroID: spec.Name, VersionID: versionID,
		// Inline Heroes are not catalog objects; the scope field is informational
		// and the inline: object-id prefix keeps them out of global control checks.
		Scope: domain.HeroScopeGlobal, Definition: definition,
		DelegationEnabled: true, DelegationEpoch: 0,
	}, nil
}
