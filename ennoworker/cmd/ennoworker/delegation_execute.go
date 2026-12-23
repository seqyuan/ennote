package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/agent"
	"github.com/seqyuan/ennote/ennoworker/internal/capability"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/skills"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/seqyuan/ennote/ennoworker/internal/systemprompt"
	"github.com/seqyuan/ennote/ennoworker/internal/tools"
	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
)

// executeDelegatedChild runs a private delegated_agent child: it resolves the
// frozen Hero version from the delegation item, builds a task_only context from
// the assignment, restricts tools to the Hero allowlist plus submit_result, and
// requires the terminal contract to end the Run.
func (e *agentExecutor) executeDelegatedChild(ctx context.Context, run *domain.AgentRun) (domain.RunOutput, error) {
	budget := e.delegationRepo()
	remainingWall, err := budget.BeginBudget(ctx, run.ID)
	if err != nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorDelegationBudgetExceeded, err)
	}
	if remainingWall > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, remainingWall)
		defer cancel()
	}
	resolved, err := e.runs.ResolveAndFreezeConfig(ctx, run)
	if err != nil {
		return domain.RunOutput{}, err
	}
	if resolved.Effective.Hero == nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorInvocationTargetInvalid,
			errors.New("child Run has no frozen Hero execution"))
	}
	assignment, err := (&store.DelegationRepo{DB: e.db}).AssignmentForChild(ctx, run.ID)
	if err != nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorInvocationTargetInvalid,
			fmt.Errorf("load child assignment: %w", err))
	}
	// A child that suspended for approval resumes from its frozen checkpoint, the
	// same way a public Run does. Rebuilding from the continuation seed instead
	// would replay tool calls the child already executed, and would let it run a
	// fresh batch that the user never approved.
	frozen, err := e.loadFrozenResume(ctx, run.ID)
	if err != nil {
		return domain.RunOutput{}, err
	}
	var resumeState *agent.ResumeState
	var approvalResolution *agent.ApprovalResolution
	if frozen != nil {
		resumeState, approvalResolution = frozen.State, frozen.Resolution
	}

	session, err := e.sessionDB.FindByID(ctx, run.SessionID)
	if err != nil || session == nil {
		return domain.RunOutput{}, fmt.Errorf("load session: %w", err)
	}
	wSpace, err := e.loadProjectWorkspace(ctx, run.SessionID)
	if err != nil {
		return domain.RunOutput{}, fmt.Errorf("load project: %w", err)
	}
	canonicalRoot, err := workspace.CanonicalWorkspaceRoot(wSpace.HostPath)
	if err != nil {
		return domain.RunOutput{}, fmt.Errorf("canonical workspace root: %w", err)
	}
	// A flow writer task may carry an isolated linked-worktree assignment frozen
	// on its delegation item. The canonical root above still anchors trust and
	// digests (the parent froze them); only the execution root swaps.
	managerRoot, worktreeMount, err := childWorktreeRoot(ctx, e.db, e.sandbox, run.ID, canonicalRoot)
	if err != nil {
		return domain.RunOutput{}, err
	}

	provider, err := e.resolveProvider(resolved)
	if err != nil {
		return domain.RunOutput{}, err
	}
	router := &agent.SnapshotModelRouter{Factory: e.resolveRuntimeProvider}

	wDir := filepath.Join(e.homeDir, "runtime", "runs", run.ID)
	ioDir := filepath.Join(wDir, "io")
	if err := os.MkdirAll(ioDir, 0o700); err != nil {
		return domain.RunOutput{}, fmt.Errorf("create runtime io dir: %w", err)
	}
	// A delegated child gets the same public skill surface a direct @hero run
	// gets: a read-only /skills snapshot plus the catalog block, gated on the
	// frozen Hero allowing read. A resumed child mounts the catalog it froze.
	var childSnapDir, childCatalogPrompt string
	var childCatalogState domain.SkillCatalogState
	var childCatalogDigest string
	if frozen != nil {
		childSnapDir, err = e.childResumeSkillDir(run, domain.SkillCatalogState(frozen.State.SkillCatalogState), frozen.State.SkillCatalogDigest)
		if err != nil {
			return domain.RunOutput{}, err
		}
		childCatalogState = domain.SkillCatalogState(frozen.State.SkillCatalogState)
		childCatalogDigest = frozen.State.SkillCatalogDigest
	} else {
		childTaskSkills, childTaskSkillsErr := e.delegationRepo().TaskFrozenSkillsForChildRun(ctx, run.ID)
		if childTaskSkillsErr != nil {
			return domain.RunOutput{}, fmt.Errorf("load child task skills: %w", childTaskSkillsErr)
		}
		childTrusted := false
		if e.trustStore != nil {
			childTrusted, _ = e.trustStore.IsTrusted(wSpace.ID, canonicalRoot)
		}
		childSnapDir, childCatalogPrompt, childCatalogState, childCatalogDigest = e.childSkillCatalog(ctx, run, resolved.Effective.Hero,
			canonicalRoot, childTrusted, childTaskSkills)
	}
	// A delegated child runs in the same workspace as its parent: the trust
	// decision was already made and frozen when the parent resolved its config,
	// so there is nothing to branch on here. An isolated writer swaps only the
	// execution root to its worktree; the trust anchor stays canonical.
	var wManager *workspace.Manager
	if childSnapDir != "" {
		wManager, err = workspace.NewManagerWithSkills(managerRoot, ioDir, childSnapDir, workspace.SandboxMode(e.sandbox))
	} else {
		wManager, err = workspace.NewManager(managerRoot, ioDir, "", workspace.SandboxMode(e.sandbox))
	}
	if err != nil {
		return domain.RunOutput{}, fmt.Errorf("create workspace: %w", err)
	}
	wManager.Worktree = worktreeMount
	wManager.ProtectHome(e.homeDir)
	artifactSink := &tools.ArtifactSink{Service: e.artifacts, ProjectID: session.ProjectID,
		SessionID: run.SessionID, RunID: run.ID}
	toolReg, err := tools.NewDefaultRegistry(wManager, artifactSink)
	if err != nil {
		return domain.RunOutput{}, fmt.Errorf("create tools: %w", err)
	}
	if err := e.registerCreateSkill(toolReg); err != nil {
		return domain.RunOutput{}, err
	}
	todoStore := domain.NewTodoStore()
	if _, err := toolReg.Register(&tools.TodoTool{Store: todoStore}); err != nil {
		return domain.RunOutput{}, fmt.Errorf("register todo tool: %w", err)
	}
	toolReg.Restrict(resolved.Effective.Hero.AllowedTools)
	if _, err := toolReg.Register(&tools.SubmitResultTool{}); err != nil {
		return domain.RunOutput{}, fmt.Errorf("register submit_result: %w", err)
	}

	// Freeze MCP tools for the child: only the exact intersection with the
	// Hero's frozen allowlist is exposed. A Hero that does not list MCP tool
	// names (the default) receives none — fail closed.
	childMCPSet, mcpErr := e.freezeMCPIntoRegistry(ctx, run, session, toolReg, resolved.Effective.Hero.AllowedTools)
	if mcpErr != nil {
		return domain.RunOutput{}, mcpErr
	}
	if childMCPSet != nil {
		defer childMCPSet.Close()
	}

	// A private child's prompt is the platform Hero envelope, the frozen Hero
	// definition, the public skill catalog (when read is allowed), the Hero's
	// preload Skill bodies, and the explicit task Skill bodies frozen on its
	// delegation item. Preloads are inlined data on purpose: a Skill the child
	// cannot read from the mount is still a Skill it must be able to follow.
	//
	// A resumed child keeps the prompt its checkpoint already carries. Recomposing
	// it would be wasted work, and re-freezing it would fail closed whenever the
	// Hero or a project file changed while the child waited for approval — which
	// is exactly what freezing is supposed to prevent, not to trip over.
	var systemPrompt string
	var systemPromptSections []domain.PromptSection
	if frozen != nil {
		systemPrompt = frozen.State.SystemPrompt
		if composition, loadErr := e.runs.LoadRunPromptComposition(ctx, run.ID); loadErr == nil {
			systemPromptSections = composition.Sections
		}
	} else {
		taskSkills, taskSkillsErr := e.delegationRepo().TaskFrozenSkillsForChildRun(ctx, run.ID)
		if taskSkillsErr != nil {
			return domain.RunOutput{}, fmt.Errorf("load child task skills for prompt: %w", taskSkillsErr)
		}
		childSegments, childSegmentsErr := e.delegatedChildSegments(resolved.Effective.Hero,
			resolved.SystemPrompt.AgentPrompt, taskSkills, fmt.Sprintf("task:%s", run.ID), childCatalogPrompt)
		if childSegmentsErr != nil {
			return domain.RunOutput{}, childSegmentsErr
		}
		systemPrompt, systemPromptSections = systemprompt.Compose(childSegments)
		// Record which catalog the child saw: materialized (with the snapshot
		// digest) when read is allowed, disabled otherwise — auditable like a
		// direct run.
		if freezeErr := e.runs.FreezeSystemPromptComposition(ctx, run.ID, store.PromptCompositionInput{
			Prompt: systemPrompt, Sections: systemPromptSections,
			SkillCatalogState: childCatalogState, SkillCatalogDigest: childCatalogDigest,
		}); freezeErr != nil {
			return domain.RunOutput{}, fmt.Errorf("freeze prompt composition: %w", freezeErr)
		}
	}
	// task_only context: the frozen assignment is the only history, except for
	// continuation children, which replay the exact source attempt's private
	// transcript plus one explicit user instruction.
	delegationRepo := &store.DelegationRepo{DB: e.db}
	seed, seedErr := delegationRepo.ContinuationSeedForChild(ctx, run.ID)
	if seedErr != nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorTranscriptCorrupt,
			fmt.Errorf("load continuation seed: %w", seedErr))
	}
	var chatHistory []domain.ChatMessage
	if seed != nil {
		chatHistory = append(chatHistory, seed.Transcript...)
		chatHistory = append(chatHistory, domain.ChatMessage{
			Role: domain.RoleUser,
			Content: []domain.ContentBlock{{
				Kind: domain.ContentText,
				Text: "Continue the previous work. Additional instruction: " + seed.Instruction,
			}},
		})
	} else {
		chatHistory = []domain.ChatMessage{{
			Role: domain.RoleUser,
			Content: []domain.ContentBlock{{
				Kind: domain.ContentText,
				Text: "Task assignment: " + string(assignment),
			}},
		}}
	}

	// BuiltinToolPolicy observes the FINAL child tool set: todo registered,
	// Hero Restrict applied, then submit_result registered.
	tp, policyErr := agent.NewBuiltinToolPolicy(resolved.Effective.ToolPolicy, toolReg)
	if policyErr != nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorToolPolicyFailed, policyErr)
	}
	policyChain, chainErr := agent.BuildRunPolicyChain(resolved.Effective.ToolPolicy, nil, nil)
	if chainErr != nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorToolPolicyFailed, chainErr)
	}
	frozenChain, freezeErr := policyChain.Freeze()
	if freezeErr != nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorToolPolicyFailed, freezeErr)
	}
	// Stage 0 capability shell for the delegated child. childMCPSet keeps its
	// existing close site; Stage 1 folds it into the snapshot disposer.
	capSnapshot := capability.New(run.ID, run.ExecutionDepth, toolReg, frozenChain)
	defer capSnapshot.Dispose()
	loop := &agent.Loop{
		Provider: provider, ModelRouter: router, TurnPlanner: agent.ContextTurnPlanner{},
		VisionResolver:    &agent.BuiltinVisionResolver{Loader: e.artifacts},
		ImageDescriptions: &store.ImageDescriptionRepo{DB: e.db},
		Tools:             toolReg, ToolPolicy: tp, ToolPolicySnapshot: resolved.Effective.ToolPolicy,
		PolicyChain:           frozenChain,
		StandingScopeResolver: toolReg, StandingApprovals: e.standingApprovals,
		WorkspaceID: wSpace.ID, SessionID: session.ID, Events: e.writer, Hub: e.hub, Recorder: e.calls,
		QueuedInputs: &queueAdapter{repo: &store.QueueRepo{DB: e.db}},
		SteeringMode: domain.QueueOneAtATime, FollowUpMode: domain.QueueOneAtATime,
		MaxIterations: resolved.Effective.MaxIterations,
		ContextTokens: resolved.Effective.ContextTokens,
		MaxOutput:     resolved.Effective.MaxOutputTokens,
		ToolExecution: resolved.Effective.ToolExecution,
		TodoStore:     todoStore,
		Reminders: agent.NewReminderRegistry(
			&agent.TodoReminderProvider{Store: todoStore},
			&agent.BudgetReminderProvider{},
		),
		SubmitResultGate: &agent.SubmitResultGate{}, BudgetController: budget,
	}
	if e.hub != nil {
		loop.LivePublisher = e.livePublisherFor(run)
	}

	result, runErr := loop.Run(ctx, agent.RunInput{
		RunID: run.ID, Model: resolved.Effective.APIModel,
		ProviderProfileID: resolved.Effective.ProviderProfileID,
		ModelProfileID:    resolved.Effective.ModelProfileID,
		RequestedConfig:   run.RequestedConfig, EffectiveConfig: run.EffectiveConfig,
		InitialRuntime: resolved.Effective.InitialRuntime, Routing: resolved.Effective.Routing,
		VisionPolicy: resolved.Effective.VisionPolicy, ThinkingEffort: resolved.Effective.ThinkingEffort,
		SystemPrompt: systemPrompt, History: chatHistory,
		Resume: resumeState, Approval: approvalResolution,
		PromptSections: systemPromptSections,
	})
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorDelegationBudgetExceeded,
			errors.New("delegated child wall-time budget exceeded"))
	}
	if runErr != nil {
		var approvalRequired *agent.ApprovalRequiredError
		if errors.As(runErr, &approvalRequired) && e.approvals != nil {
			encoded, encodeErr := json.Marshal(approvalRequired.State)
			if encodeErr != nil {
				return domain.RunOutput{}, domain.NewCodedError(domain.ErrorApprovalCheckpointInvalid, encodeErr)
			}
			if _, suspendErr := e.approvals.Suspend(context.WithoutCancel(ctx), run.ID,
				agent.ResumeStateVersion, approvalRequired.State.Iteration, approvalRequired.BatchDigest,
				encoded, approvalRequired.Items, approvalRequired.StandingCandidates); suspendErr != nil {
				return domain.RunOutput{}, domain.NewCodedError(domain.ErrorEventPersistence, suspendErr)
			}
			return domain.RunOutput{Suspended: true}, nil
		}
		return domain.RunOutput{}, runErr
	}
	// The approved batch is done with, so its checkpoint must stop being claimable.
	// Without this a resumed child leaves the checkpoint claimed forever, and a
	// later retry would find a checkpoint that no approval can resolve.
	if e.approvals != nil {
		if err := e.approvals.CompleteExecuting(context.WithoutCancel(ctx), run.ID); err != nil {
			return domain.RunOutput{}, domain.NewCodedError(domain.ErrorEventPersistence, err)
		}
	}
	if loop.SubmitResultGate.Result == nil {
		// The model stopped without calling submit_result: the terminal contract
		// is incomplete. V1 fails closed; the parent sees a failed child item.
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorIncompleteTerminalContract,
			errors.New("child Run ended without calling submit_result"))
	}
	if resolved.Effective.Hero.OutputContract == "structured-v1" && len(loop.SubmitResultGate.Result.Payload) == 0 {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorIncompleteTerminalContract,
			errors.New("structured-v1 child result requires an object payload"))
	}
	return domain.RunOutput{Messages: result.Generated, Terminal: loop.SubmitResultGate.Result}, nil
}

// delegateProvider creates a DelegateHeroesProvider that executes delegation
// via the Store's DelegationRepo and RunRepo.
func (e *agentExecutor) delegateProvider(run *domain.AgentRun) *agentExecutorDelegationProvider {
	return &agentExecutorDelegationProvider{
		db: e.db, runs: e.runs, sessions: e.sessionDB,
		skillsDir: e.skillsDir, builtinDir: e.builtinDir,
		runID: run.ID, sessionID: run.SessionID,
		delegations: e.delegationRepo(),
	}
}

type delegationAdmissionToolPolicy struct {
	Base        agent.ToolPolicy
	Delegations *store.DelegationRepo
	SessionID   string
	KnownSkills map[string]bool
	ParentRunID string
	Parent      *domain.EffectiveRunConfig
}

// rewriteDelegationArguments replaces only the "tasks" list with the
// system-resolved specs, leaving every other argument key byte-intact.
//
// Re-marshaling a narrow struct instead would silently drop
// executionMode/autoResume, disabling background delegation; rewriting the raw
// object preserves them.
func rewriteDelegationArguments(arguments json.RawMessage, specs []domain.TaskSpec) (json.RawMessage, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &raw); err != nil {
		return nil, err
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(raw["tasks"], &items); err != nil {
		return nil, err
	}
	if len(items) != len(specs) {
		return nil, fmt.Errorf("delegation list has %d items but %d tasks were resolved", len(items), len(specs))
	}
	// Rewrite only the identity fields on each item and leave the rest of the
	// item (notably budget) byte-identical to what the model sent. Building the
	// item from domain.TaskSpec instead would emit zero-valued optional budget
	// fields and fail the schema's per-field minimums.
	quote := func(value string) json.RawMessage {
		encoded, _ := json.Marshal(value)
		return encoded
	}
	for index := range items {
		spec := specs[index]
		if _, isInline := items[index]["inline"]; !isInline {
			items[index]["hero"] = quote(spec.Hero)
			items[index]["goal"] = quote(spec.Goal)
		}
		items[index]["heroVersionId"] = quote(spec.HeroVersionID)
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	raw["tasks"] = encoded
	return json.Marshal(raw)
}

// delegationAdmissionHook is the per-exec chain-listener form of
// delegationAdmissionToolPolicy.BeforeToolBatch (design 一 Stage 1/2). It runs
// after the builtin listeners and upgrades/denies delegation tool calls.
func delegationAdmissionHook(delegations *store.DelegationRepo, sessionID string, knownSkills map[string]bool,
	parentRunID string, parent *domain.EffectiveRunConfig) agent.PreToolHook {
	return func(ctx context.Context, exec *agent.ToolExecution, next func(*agent.ToolExecution) (agent.PreToolDecision, error)) (agent.PreToolDecision, error) {
		d, err := next(exec)
		if err != nil {
			return d, err
		}
		if !domain.IsDelegationToolName(exec.Effective.Name) || d.Action == agent.ToolTerminateBatch {
			return d, nil
		}
		var input struct {
			Tasks []domain.TaskSpec `json:"tasks"`
		}
		effectiveArguments := exec.Effective.Arguments
		if len(d.Arguments) > 0 {
			effectiveArguments = d.Arguments
		}
		if json.Unmarshal(effectiveArguments, &input) != nil {
			return d, nil // Registry schema validation reports malformed arguments.
		}
		specs := input.Tasks
		if len(specs) == 0 {
			return d, nil
		}
		if topologyErr := store.ValidateTaskTopology(specs); topologyErr != nil {
			return agent.PreToolDecision{Action: agent.ToolDeny, Code: string(domain.ErrorDelegationDagInvalid),
				Reason: topologyErr.Error(), RiskClass: domain.RiskDelegation}, nil
		}
		requiresApproval := false
		denial := ""
		denialCode := ""
		for specIndex := range specs {
			spec := &specs[specIndex]
			for _, rawSkillID := range spec.Skills {
				skillID := strings.TrimSpace(rawSkillID)
				if skillID == "" || !knownSkills[skillID] {
					denial = fmt.Sprintf("Task %q references unavailable Skill %q", spec.Name, skillID)
					denialCode = "skill_not_found"
					break
				}
			}
			if denial != "" {
				break
			}
			if spec.Inline != nil {
				inlineSnapshot, inlineErr := synthesizeInlineSnapshot(ctx, delegations.Models, parent, parentRunID, *spec)
				if inlineErr != nil {
					denial = inlineErr.Error()
					break
				}
				spec.HeroVersionID = inlineSnapshot.VersionID
				continue
			}
			snapshot, resolveErr := delegations.ResolveHeroForDelegation(ctx, sessionID, spec.Hero)
			if errors.Is(resolveErr, store.ErrDelegationHeroUnavailable) {
				denial = fmt.Sprintf("Hero %q is unavailable in this project", spec.Hero)
				break
			}
			if resolveErr != nil {
				return agent.PreToolDecision{}, resolveErr
			}
			if !snapshot.DelegationEnabled {
				denial = fmt.Sprintf("Hero %q delegation is disabled by the kill switch", spec.Hero)
				denialCode = string(domain.ErrorHeroDelegationRevoked)
				break
			}
			if snapshot.Definition.DelegationPolicy.Admission == domain.DelegationDeny {
				denial = fmt.Sprintf("Hero %q does not allow Host delegation", spec.Hero)
				break
			}
			spec.HeroVersionID = snapshot.VersionID
			requiresApproval = requiresApproval ||
				snapshot.Definition.DelegationPolicy.Admission == domain.DelegationApprovalRequired
		}
		if denial != "" {
			if denialCode == "" {
				denialCode = string(domain.ErrorDelegationNotAuthorized)
			}
			return agent.PreToolDecision{Action: agent.ToolDeny, Code: denialCode, Reason: denial, RiskClass: domain.RiskDelegation}, nil
		}
		encodedArguments, err := rewriteDelegationArguments(effectiveArguments, specs)
		if err != nil {
			return agent.PreToolDecision{}, err
		}
		d.Arguments = encodedArguments
		if requiresApproval && d.Action == agent.ToolAllow {
			d.Action = agent.ToolRequireApproval
			d.Code = "hero_delegation_approval_required"
			d.Reason = "The selected Hero requires delegation approval"
			d.RiskClass = domain.RiskDelegation
		}
		return d, nil
	}
}

func (p *delegationAdmissionToolPolicy) BeforeToolBatch(ctx context.Context, batch agent.ToolBatchContext,
	calls []domain.ToolCall) ([]agent.ToolDecision, error) {
	decisions, err := p.Base.BeforeToolBatch(ctx, batch, calls)
	if err != nil {
		return nil, err
	}
	for index, call := range calls {
		if !domain.IsDelegationToolName(call.Name) || index >= len(decisions) || decisions[index].Action == agent.ToolTerminateBatch {
			continue
		}
		var input struct {
			Tasks []domain.TaskSpec `json:"tasks"`
		}
		effectiveArguments := call.Arguments
		if len(decisions[index].Arguments) > 0 {
			effectiveArguments = decisions[index].Arguments
		}
		if json.Unmarshal(effectiveArguments, &input) != nil {
			continue // Registry schema validation reports malformed arguments.
		}
		specs := input.Tasks
		if len(specs) == 0 {
			continue
		}
		if topologyErr := store.ValidateTaskTopology(specs); topologyErr != nil {
			decisions[index] = agent.ToolDecision{
				Action: agent.ToolDeny, Code: string(domain.ErrorDelegationDagInvalid),
				Reason: topologyErr.Error(), RiskClass: domain.RiskDelegation,
			}
			continue
		}
		requiresApproval := false
		denial := ""
		denialCode := ""
		for specIndex := range specs {
			spec := &specs[specIndex]
			for _, rawSkillID := range spec.Skills {
				skillID := strings.TrimSpace(rawSkillID)
				if skillID == "" || !p.KnownSkills[skillID] {
					denial = fmt.Sprintf("Task %q references unavailable Skill %q", spec.Name, skillID)
					denialCode = "skill_not_found"
					break
				}
			}
			if denial != "" {
				break
			}
			if spec.Inline != nil {
				inlineSnapshot, inlineErr := synthesizeInlineSnapshot(ctx, p.Delegations.Models, p.Parent, p.ParentRunID, *spec)
				if inlineErr != nil {
					denial = inlineErr.Error()
					break
				}
				spec.HeroVersionID = inlineSnapshot.VersionID
				continue
			}
			snapshot, resolveErr := p.Delegations.ResolveHeroForDelegation(ctx, p.SessionID, spec.Hero)
			if errors.Is(resolveErr, store.ErrDelegationHeroUnavailable) {
				denial = fmt.Sprintf("Hero %q is unavailable in this project", spec.Hero)
				break
			}
			if resolveErr != nil {
				return nil, resolveErr
			}
			if !snapshot.DelegationEnabled {
				denial = fmt.Sprintf("Hero %q delegation is disabled by the kill switch", spec.Hero)
				denialCode = string(domain.ErrorHeroDelegationRevoked)
				break
			}
			if snapshot.Definition.DelegationPolicy.Admission == domain.DelegationDeny {
				denial = fmt.Sprintf("Hero %q does not allow Host delegation", spec.Hero)
				break
			}
			spec.HeroVersionID = snapshot.VersionID
			requiresApproval = requiresApproval ||
				snapshot.Definition.DelegationPolicy.Admission == domain.DelegationApprovalRequired
		}
		if denial != "" {
			if denialCode == "" {
				denialCode = string(domain.ErrorDelegationNotAuthorized)
			}
			decisions[index] = agent.ToolDecision{Action: agent.ToolDeny, Code: denialCode,
				Reason: denial, RiskClass: domain.RiskDelegation}
			continue
		}
		encodedArguments, err := rewriteDelegationArguments(effectiveArguments, specs)
		if err != nil {
			return nil, err
		}
		decisions[index].Arguments = encodedArguments
		if requiresApproval && decisions[index].Action == agent.ToolAllow {
			decisions[index].Action = agent.ToolRequireApproval
			decisions[index].Code = "hero_delegation_approval_required"
			decisions[index].Reason = "The selected Hero requires delegation approval"
			decisions[index].RiskClass = domain.RiskDelegation
		}
	}
	return decisions, nil
}

func (p *delegationAdmissionToolPolicy) AfterToolCall(ctx context.Context, callCtx agent.ToolCallContext,
	call domain.ToolCall, result domain.ToolResult) (agent.AfterToolDecision, error) {
	return p.Base.AfterToolCall(ctx, callCtx, call, result)
}

type agentExecutorDelegationProvider struct {
	db          *sql.DB
	runs        *store.RunRepo
	sessions    *store.SessionRepo
	skillsDir   string
	builtinDir  string
	runID       string
	sessionID   string
	delegations *store.DelegationRepo
}

func delegationStrategy(itemCount int) domain.DelegationStrategy {
	if itemCount > 1 {
		return domain.DelegationStrategyParallel
	}
	return domain.DelegationStrategySingle
}

func effectiveDelegationBudget(request domain.BudgetCeilingJSON, ceiling domain.DelegationBudgetCeiling) domain.BudgetCeilingJSON {
	if request.MaxModelCalls == 0 {
		request.MaxModelCalls = ceiling.MaxModelCalls
	}
	if request.MaxToolCalls == 0 {
		request.MaxToolCalls = ceiling.MaxToolCalls
	}
	if request.MaxTotalTokens == 0 {
		request.MaxTotalTokens = ceiling.MaxTotalTokens
	}
	if request.MaxOutputTokens == 0 {
		request.MaxOutputTokens = ceiling.MaxOutputTokens
	}
	if request.MaxWallTimeMS == 0 {
		request.MaxWallTimeMS = ceiling.MaxWallTimeMS
	}
	// A zero cost request means no monetary cap. Unlike token and wall limits,
	// it cannot safely inherit when the chosen model has no pricing metadata.
	return request
}

func (p *agentExecutorDelegationProvider) ExecuteDelegation(ctx context.Context, runID, sessionID, toolCallID string, specs []domain.TaskSpec) (*tools.DelegateTasksResult, error) {
	delegations := p.delegations
	if delegations == nil {
		delegations = &store.DelegationRepo{DB: p.db}
	}
	availableSkills := make(map[string]*skills.LoadedSkill)
	for _, skill := range skills.Discover(p.skillsDir, p.builtinDir) {
		availableSkills[skill.Manifest.ID] = skill
	}

	executionMode := domain.DelegationExecutionBlocking
	autoResume := false
	// Background mode and auto-resume are frozen with the group; admission
	// digests them so the client cannot alter them after approval.
	if mode, ok := ctx.Value(tools.DelegateExecutionModeKey).(string); ok && mode == string(domain.DelegationExecutionBackground) {
		executionMode = domain.DelegationExecutionBackground
	}
	if resume, ok := ctx.Value(tools.DelegateAutoResumeKey).(bool); ok {
		autoResume = resume
	}

	type resolvedSpec struct {
		spec     domain.TaskSpec
		snapshot *store.DelegationHeroSnapshot
	}
	var resolved []resolvedSpec
	var parentEffective *domain.EffectiveRunConfig
	for _, spec := range specs {
		for _, rawSkillID := range spec.Skills {
			skillID := strings.TrimSpace(rawSkillID)
			if skillID == "" {
				return nil, fmt.Errorf("task %q has an empty skill id", spec.Name)
			}
			if _, ok := availableSkills[skillID]; !ok {
				return nil, fmt.Errorf("task %q references unavailable skill %q", spec.Name, skillID)
			}
		}
		var snapshot *store.DelegationHeroSnapshot
		var err error
		if spec.Inline != nil {
			if parentEffective == nil {
				parentRun, runErr := p.runs.Get(ctx, p.runID)
				if runErr != nil {
					return nil, fmt.Errorf("load parent run for inline hero: %w", runErr)
				}
				var effective domain.EffectiveRunConfig
				if err := json.Unmarshal(parentRun.EffectiveConfig, &effective); err != nil {
					return nil, fmt.Errorf("decode parent effective config: %w", err)
				}
				parentEffective = &effective
			}
			snapshot, err = synthesizeInlineSnapshot(ctx, delegations.Models, parentEffective, p.runID, spec)
			if err != nil {
				return nil, fmt.Errorf("inline hero %q: %w", spec.Name, err)
			}
		} else {
			snapshot, err = delegations.ResolveHeroForDelegation(ctx, sessionID, spec.Hero)
			if err != nil {
				return nil, fmt.Errorf("resolve hero %q: %w", spec.Hero, err)
			}
		}
		if spec.HeroVersionID == "" || spec.HeroVersionID != snapshot.VersionID {
			return nil, fmt.Errorf("hero %q version changed after delegation admission", spec.Hero)
		}
		spec.Budget = effectiveDelegationBudget(spec.Budget, snapshot.Definition.DelegationPolicy.BudgetCeiling)
		if spec.OutputContract == "" {
			spec.OutputContract = snapshot.Definition.OutputContract
		}
		resolved = append(resolved, resolvedSpec{spec: spec, snapshot: snapshot})
	}
	admissionApproved, err := delegations.DelegationToolCallApproved(ctx, runID, toolCallID)
	if err != nil {
		return nil, fmt.Errorf("resolve delegation approval: %w", err)
	}

	items := make([]store.CreateDelegationItemInput, len(resolved))
	for i, r := range resolved {
		outputContract := r.spec.OutputContract
		if outputContract == "" {
			outputContract = "text-v1"
		}
		definitionJSON, err := json.Marshal(r.snapshot.Definition)
		if err != nil {
			return nil, fmt.Errorf("encode hero %q definition: %w", r.spec.Hero, err)
		}
		heroMeta, err := store.NewDelegationHeroMeta(r.snapshot.VersionID, definitionJSON)
		if err != nil {
			return nil, fmt.Errorf("freeze hero %q meta: %w", r.spec.Hero, err)
		}
		heroMeta.Handle = r.spec.Hero
		heroMeta.DisplayName = r.spec.Hero
		heroMeta.DelegationEpoch = r.snapshot.DelegationEpoch
		// Task skills are pinned by content digest at creation, like Agent Flow
		// task skills: the child preloads the exact bytes admitted here even if
		// the skill changes on disk while the child waits.
		var pinnedSkills domain.FrozenSkillRefs
		for _, skillID := range r.spec.Skills {
			digest, digestErr := skills.ComputeLeafDigest(availableSkills[skillID].BaseDir)
			if digestErr != nil {
				return nil, fmt.Errorf("digest task skill %q: %w", skillID, digestErr)
			}
			pinnedSkills = append(pinnedSkills, domain.FrozenSkillRef{ID: skillID, Digest: digest})
		}
		items[i] = store.CreateDelegationItemInput{
			Name:           r.spec.Name,
			HeroVersionID:  r.snapshot.VersionID,
			AssignmentJSON: json.RawMessage(fmt.Sprintf(`{"task":%q}`, r.spec.Goal)),
			OutputContract: outputContract,
			Budget:         r.spec.Budget,
			FrozenSkills:   pinnedSkills,
			Depends:        r.spec.Depends,
			HeroMeta:       heroMeta,
		}
	}

	group, groupItems, children, err := delegations.CreateGroupWithChildren(ctx, store.CreateDelegationGroupInput{
		ParentRunID: runID, ParentToolCallID: toolCallID,
		Strategy:          delegationStrategy(len(items)),
		Items:             items,
		ExecutionMode:     executionMode,
		AutoResume:        autoResume,
		AdmissionApproved: admissionApproved,
	}, sessionID)
	if err != nil {
		return nil, fmt.Errorf("materialize delegation tree: %w", err)
	}
	result := &tools.DelegateTasksResult{Status: "delegated", GroupID: group.ID, ExecutionMode: string(executionMode)}
	if executionMode == domain.DelegationExecutionBackground {
		handle, handleErr := delegations.HandleForGroup(ctx, group.ID)
		if handleErr != nil {
			return nil, fmt.Errorf("resolve delegation handle: %w", handleErr)
		}
		result.Status = "accepted"
		result.HandleID = handle.ID
	}
	for index, item := range groupItems {
		result.Items = append(result.Items, tools.DelegateTasksItemResult{
			Name: item.Name, ItemID: item.ID, ChildRunID: children[index].ID,
		})
	}
	return result, nil
}

// delegatedChildSegments returns the ordered composition of a private delegated
// child's system prompt: the platform Hero envelope, the frozen Hero definition,
// the Hero's preload Skill bodies, and the explicit task Skill bodies frozen on
// the delegation item.
//
// A child deliberately receives no project instruction files and no Skill
// catalog. Its context policy is task_only, and it has no /skills mount, so
// naming a catalog would describe a capability the child does not have. Preload
// Skills are inlined precisely because they must work without filesystem access.
func (e *agentExecutor) delegatedChildSegments(hero *domain.FrozenHeroExecution, agentPrompt string,
	taskSkills domain.FrozenSkillRefs, taskSource string, catalogPrompt string) ([]systemprompt.Segment, error) {
	if hero == nil {
		return nil, domain.NewCodedError(domain.ErrorInvocationTargetInvalid,
			errors.New("delegated child prompt requires a frozen Hero execution"))
	}
	taskSegments, err := e.taskPreloadSegments(hero, taskSkills, taskSource)
	if err != nil {
		return nil, err
	}
	heroSegments, err := e.heroPreloadSegments(hero)
	if err != nil {
		return nil, err
	}
	segments := make([]systemprompt.Segment, 0, 5+len(taskSegments)+len(heroSegments))
	segments = append(segments, agent.HeroSystemPromptSegments(*hero, agentPrompt)...)
	if catalogPrompt != "" {
		segments = append(segments, systemprompt.Segment{
			ID: "skills.catalog", Kind: domain.PromptSectionSkillsCatalog, Source: "skills:catalog",
			Text: "\n" + catalogPrompt,
		})
	}
	segments = append(segments, heroSegments...)
	segments = append(segments, taskSegments...)
	return segments, nil
}

// childWorktreeRoot resolves a delegated child's execution root and narrowed
// git binds from the worktree assignment frozen on its delegation item. The
// canonical root stays the trust/digest anchor (the parent froze those); only
// the execution root swaps. A degraded (SandboxNone) runtime cannot narrow the
// shared git directory binds, so an isolated assignment fails closed instead
// of running against canonical. No assignment keeps the canonical root.
func childWorktreeRoot(ctx context.Context, db *sql.DB, sandbox, runID, canonicalRoot string) (string, *workspace.WorktreeMount, error) {
	worktree, err := (&store.DelegationRepo{DB: db}).WorktreeForChild(ctx, runID)
	if err != nil {
		return "", nil, fmt.Errorf("load child worktree assignment: %w", err)
	}
	if worktree == nil {
		return canonicalRoot, nil, nil
	}
	if workspace.SandboxMode(sandbox) != workspace.SandboxBubblewrap {
		return "", nil, domain.NewCodedError(domain.ErrorInvocationTargetInvalid,
			errors.New("worktree isolation requires the bubblewrap sandbox"))
	}
	mount, mountErr := workspace.WorktreeMountFor(worktree.Root, worktree.Branch)
	if mountErr != nil {
		return "", nil, domain.NewCodedError(domain.ErrorInvocationTargetInvalid,
			fmt.Errorf("resolve worktree git binds: %w", mountErr))
	}
	return worktree.Root, mount, nil
}
