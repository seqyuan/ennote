package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/require"
)

// setupFlowFixture seeds a Project + published file Hero (globalsource) for
// the orchestrator tests. Flow versions are in-memory (flowVersionFromDef);
// the freeze helper resolves the Hero from the file source + model catalog.
func setupFlowFixture(t *testing.T) (*sql.DB, *store.AgentFlowRunRepo, string, string, string) {
	t.Helper()
	db := store.SetupDB(t)
	ctx := context.Background()
	projects := newFileProjects(t)
	project, _, err := projects.CreateWithWorkspace(ctx,
		domain.CreateProjectInput{Name: "Flows", HostPath: t.TempDir()})
	require.NoError(t, err)
	stack := newFileConfigStack(t)
	model, err := stack.Models.CreateModel(ctx, fileconfig.CreateModelInput{
		ProviderID: "provider", ModelName: "flow-model", ContextWindow: 32000, MaxOutputTokens: 2048,
		SupportsToolUse: true, SupportsThinking: true,
		ThinkingDialect:          domain.ThinkingDialectOpenAIReasoningEffort,
		SupportedThinkingEfforts: []domain.ThinkingEffort{domain.ThinkingDefault, domain.ThinkingLow, domain.ThinkingMedium},
	})
	require.NoError(t, err)
	sources := stack.Sources
	document := &heroesource.Document{
		SchemaVersion: 1, Handle: "flow-worker", Name: "Flow Worker",
		Description: "Flow task worker", Positioning: "Executes one task in a flow.",
		Icon: "bot", Color: "neutral",
		Model:  heroesource.ModelBinding{Ref: model.ID, ThinkingEffort: domain.ThinkingDefault, Fallbacks: []string{}},
		Skills: []heroesource.SkillBinding{}, Authority: heroesource.AuthorityReadOnly,
		PermissionCeiling: domain.PermissionDiscuss, AllowedTools: []string{"read", "grep"},
		// A Graph/flow task child always runs with task_only context, so a
		// fixture Hero that only allows another mode would be frozen here and
		// rejected by the production freeze (see freezeFlowForTest).
		Context: heroesource.ContextPolicy{DefaultMode: domain.HeroContextTask,
			AllowedModes: []domain.HeroContextMode{domain.HeroContextTask}, OwnExecutionContinuity: domain.HeroContinuityNone},
		Delegation: heroesource.DelegationPolicy{Admission: domain.DelegationAutoWithinBudget,
			AllowedCallerKinds: []string{"host"}, AllowedStrategies: []string{"single", "parallel"},
			MaxInvocationsPerParentRun: 16, MaxConcurrentInstances: 16,
			BudgetCeiling: heroesource.DelegationBudgetCeiling{MaxModelCalls: 4, MaxToolCalls: 8,
				MaxTotalTokens: 200000, MaxOutputTokens: 4000, MaxCostUSDMicros: 100000, MaxWallTimeMS: 1_800_000}},
		OutputContract: "text-v1", MaxLoopIterations: 8, Prompt: "Execute one task in a flow.",
	}
	_, _, err = sources.CreateHero(document)
	require.NoError(t, err)
	_, err = sources.PublishHeroRevision(document.Handle)
	require.NoError(t, err)
	testFlowSources, testFlowModels = sources, stack.ModelRepo
	return db,
		&store.AgentFlowRunRepo{DB: db, SkillCatalog: map[string]string{"go-dev": "skill-go-dev"}},
		project.ID, model.ID, "flow-worker@v000001"
}

// flowVersionFromDef builds an in-memory immutable flow version. The
// orchestrator never reads it after freeze: CreateFlowRun stores the full
// definition JSON and the config digest in the Session database, and
// OrchestratorStore.GetVersion resolves from the frozen row.
func flowVersionFromDef(def *domain.FlowDefinition) *domain.AgentFlowVersion {
	digest, err := agentflow.ConfigDigest(def)
	if err != nil {
		panic(err)
	}
	encoded, err := json.Marshal(def)
	if err != nil {
		panic(err)
	}
	return &domain.AgentFlowVersion{
		ID: def.ID + "@v000001", ProfileID: def.ID, Version: 1,
		ConfigDigest: digest, DefinitionJSON: encoded,
	}
}

func flowYAML(id string, extra string) string {
	return `schemaVersion: 1
id: ` + id + `
description: test flow
inputs:
  target: {type: path, required: true}
outputs:
  report: {type: string}
budget:
  max_total_tokens: 200000
tasks:
  producer:
    hero: flow-worker@1
    skills: [go-dev]
    goal: "Implement {inputs.target}"
    budget: {tokens: 50000}
  reviewer:
    hero: flow-worker@1
    goal: "Review {task.producer.output.changed_files}"
    depends: [producer]
  accept:
    terminal: {status: success, output: report}
    output: report
    depends: [reviewer]
` + extra
}

// freezeFlowForTest freezes a flow definition into per-task node snapshots,
// mirroring the removed store.FreezeFlowDefinition (SQL flow freeze). It
// resolves fixture-published heroes via the snapshot hero tables and carries
// the full HeroDefinitionJSON so child materialization freezes HeroMeta. The
// fixture snapshot is test-only; production freezes via graphrun.Service.
func freezeFlowForTest(t *testing.T, db *sql.DB, flowRuns *store.AgentFlowRunRepo,
	projectID, flowID string, def *domain.FlowDefinition,
	inputsJSON json.RawMessage) ([]store.FlowNodeFreeze, []string, error) {
	t.Helper()
	_ = projectID
	_ = flowID
	_ = inputsJSON
	var diagnostics []string
	add := func(format string, args ...any) {
		diagnostics = append(diagnostics, fmt.Sprintf(format, args...))
	}
	order, err := agentflow.TopologicalOrder(def.Tasks)
	if err != nil {
		return nil, nil, err
	}
	indexOf := make(map[string]int, len(order))
	for i, name := range order {
		indexOf[name] = i
	}
	freeze := make([]store.FlowNodeFreeze, 0, len(order))
	for _, name := range order {
		task := def.Tasks[name]
		node := store.FlowNodeFreeze{TaskIndex: indexOf[name], Handle: name,
			GoalDigest: agentflow.TaskGoalDigest(task.Goal)}
		// Freeze the acceptance clause exactly like the production freeze does:
		// the fold path reads the node column, never the version.
		acceptanceJSON := json.RawMessage(`[]`)
		if len(task.Acceptance) > 0 {
			encoded, err := json.Marshal(task.Acceptance)
			if err != nil {
				return nil, nil, err
			}
			acceptanceJSON = encoded
		}
		node.AcceptanceJSON = acceptanceJSON
		if task.Terminal != nil || task.Type == domain.FlowTaskCheck {
			// Terminal/check gates complete the flow; they freeze no Hero binding.
			node.BudgetJSON = json.RawMessage(`{}`)
			freeze = append(freeze, node)
			continue
		}
		if task.Type != domain.FlowTaskHero {
			add("task %q has unsupported type %q", name, task.Type)
			continue
		}
		versionID, definitionJSON, err := resolveFlowHeroForTest(t, db, task.Hero)
		if err != nil {
			add("task %q: %v", name, err)
			continue
		}
		var heroDef domain.HeroDefinition
		if err := json.Unmarshal(definitionJSON, &heroDef); err != nil {
			add("task %q: decode Hero definition: %v", name, err)
			continue
		}
		// The gate is the one production uses, with the facts graphrun freeze
		// passes: a Run start validates a single task, so the delegation limits
		// see one invocation (or fan_out.min) rather than a flow total. A
		// fixture Hero therefore cannot pass here and fail the real freeze.
		var taskBudgetTokens int64
		if task.Budget != nil && task.Budget.Tokens > 0 {
			taskBudgetTokens = task.Budget.Tokens
		}
		fanOutInstances := 0
		if task.FanOut != nil {
			fanOutInstances = task.FanOut.Min
		}
		taskInvocations := int64(1)
		if fanOutInstances > 1 {
			taskInvocations = int64(fanOutInstances)
		}
		if admission := agentflow.HeroAdmissibilityDiagnostics(agentflow.HeroGraphAdmission{
			Hero:                    &heroDef,
			HeroRef:                 task.Hero,
			TaskBudgetTokens:        taskBudgetTokens,
			SameHeroTaskInvocations: taskInvocations,
			FanOutInstances:         fanOutInstances,
			CallerKind:              "host",
			Strategy:                string(domain.DelegationStrategySingle),
		}); len(admission) > 0 {
			add("task %q: %s: %s", name, admission[0].Code, admission[0].Message)
			continue
		}
		// The test fixture has no on-disk Skill catalog, so frozen refs are
		// unpinned (empty digest): this is the legacy compatibility shape.
		frozenSkills := make(domain.FrozenSkillRefs, 0, len(task.Skills))
		for _, skillName := range task.Skills {
			id, ok := flowRuns.SkillCatalog[skillName]
			if !ok {
				add("task %q: skill %q is not in the catalog", name, skillName)
				continue
			}
			frozenSkills = append(frozenSkills, domain.FrozenSkillRef{ID: id})
		}
		ceiling := heroDef.DelegationPolicy.BudgetCeiling
		if taskBudgetTokens > 0 {
			ceiling.MaxTotalTokens = taskBudgetTokens
		}
		budgetJSON, _ := json.Marshal(domain.BudgetCeilingJSON{
			MaxModelCalls: ceiling.MaxModelCalls, MaxToolCalls: ceiling.MaxToolCalls,
			MaxTotalTokens: ceiling.MaxTotalTokens, MaxOutputTokens: ceiling.MaxOutputTokens,
			MaxCostMicros: ceiling.MaxCostUSDMicros, MaxWallTimeMS: ceiling.MaxWallTimeMS,
		})
		heroDefJSON, _ := json.Marshal(heroDef)
		node.HeroVersionID = versionID
		node.Skills = frozenSkills
		node.BudgetJSON = budgetJSON
		node.ReadOnly = testHeroDefinitionIsReadOnly(heroDef)
		node.Writes = append([]string(nil), task.Writes...)
		node.HeroDefinitionJSON = heroDefJSON
		freeze = append(freeze, node)
	}
	if len(diagnostics) > 0 {
		return nil, diagnostics, fmt.Errorf("flow freeze failed: %s", diagnostics[0])
	}
	return freeze, nil, nil
}

// testFlowSources/testFlowModels carry the file Hero source + model catalog
// for the current flow freeze (set by the flow fixtures; tests run serially).
var testFlowSources *globalsource.Store
var testFlowModels *store.ModelRepo

// resolveFlowHeroForTest resolves a file Hero reference (handle@version) to
// its published file revision id + resolved definition JSON (V2).
func resolveFlowHeroForTest(t *testing.T, _ *sql.DB, heroRef string) (string, json.RawMessage, error) {
	t.Helper()
	handle, _, _ := strings.Cut(strings.TrimSpace(heroRef), "@")
	handle = strings.TrimSpace(handle)
	if handle == "" {
		return "", nil, fmt.Errorf("hero reference %q has an empty handle", heroRef)
	}
	if testFlowSources == nil || testFlowModels == nil {
		return "", nil, fmt.Errorf("flow Hero source is unavailable")
	}
	document, revision, err := testFlowSources.ReadHeroRevision(handle, "v000001")
	if err != nil {
		return "", nil, fmt.Errorf("hero %q is not published: %w", handle, err)
	}
	definition, diagnostics := (&store.HeroDiscovery{Models: testFlowModels}).ResolveDocument(context.Background(), document)
	if definition == nil {
		if len(diagnostics) > 0 {
			return "", nil, fmt.Errorf("resolve hero %q: %s", handle, diagnostics[0].Message)
		}
		return "", nil, fmt.Errorf("resolve hero %q", handle)
	}
	encoded, err := json.Marshal(definition)
	if err != nil {
		return "", nil, err
	}
	return handle + "@" + revision.ID(), encoded, nil
}

// testHeroDefinitionIsReadOnly defers to the shared domain classifier so the
// fixture-published heroes cannot disagree with production scheduling.
func testHeroDefinitionIsReadOnly(heroDef domain.HeroDefinition) bool {
	return domain.HeroDefinitionIsReadOnly(heroDef)
}
