package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/agent"
	"github.com/seqyuan/ennote/ennoworker/internal/api"
	"github.com/seqyuan/ennote/ennoworker/internal/artifacts"
	"github.com/seqyuan/ennote/ennoworker/internal/capability"
	"github.com/seqyuan/ennote/ennoworker/internal/compaction"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/events"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/hooks"
	"github.com/seqyuan/ennote/ennoworker/internal/llm"
	"github.com/seqyuan/ennote/ennoworker/internal/mcpclient"
	"github.com/seqyuan/ennote/ennoworker/internal/projectcontext"
	"github.com/seqyuan/ennote/ennoworker/internal/runs"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/skills"
	"github.com/seqyuan/ennote/ennoworker/internal/skillsmgmt"
	"github.com/seqyuan/ennote/ennoworker/internal/spill"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/seqyuan/ennote/ennoworker/internal/systemprompt"
	"github.com/seqyuan/ennote/ennoworker/internal/tools"
	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
)

// mcpBytesPublisher publishes MCP binary/image content into immutable
// conversation artifacts so the model only sees a bounded reference.
type mcpBytesPublisher struct {
	service   *artifacts.Service
	projectID string
	sessionID string
	runID     string
}

func (p *mcpBytesPublisher) PublishBytes(ctx context.Context, toolCallID, name, mime string, data []byte) (domain.ArtifactReference, error) {
	if p.service == nil {
		return domain.ArtifactReference{}, fmt.Errorf("artifact service is unavailable")
	}
	artifact, err := p.service.Store(ctx, artifacts.PublishInput{
		ProjectID: p.projectID, SessionID: p.sessionID, RunID: p.runID, ToolCallID: toolCallID,
		Name: name, SourceKind: "mcp", RetentionClass: "project",
	}, bytes.NewReader(data))
	if err != nil {
		return domain.ArtifactReference{}, err
	}
	return artifact.Reference(), nil
}

// mcpRecorder persists the MCP request state machine (planned/dispatched ->
// completed/failed/cancelled/outcome_unknown).
type mcpRecorder struct {
	runs  *store.MCPRunRepo
	runID string
}

func (r *mcpRecorder) RecordMCPStep(runServerID, runToolID, toolCallID string, generation int,
	status domain.MCPRequestStatus, requestDigest, responseDigest, errorCode string) {
	if r.runs == nil || toolCallID == "" {
		return
	}
	ctx := context.Background()
	record := store.MCPRequestRecord{
		RunID: r.runID, RunServerID: runServerID, RunToolID: runToolID, ToolCallID: toolCallID,
		ConnectionGeneration: generation, Status: status,
		RequestDigest: requestDigest, ResponseDigest: responseDigest, ErrorCode: errorCode,
	}
	// CreateRequest advances the state machine with CAS; an illegal transition
	// (e.g. terminal -> dispatched) is a violation and must not be swallowed
	// silently — it means the call is being replayed after terminalization.
	if _, err := r.runs.CreateRequest(ctx, record); err != nil {
		slog.Warn("record mcp request", "run", r.runID, "toolCall", toolCallID, "status", status, "error", err)
	}
}

type agentExecutor struct {
	db                *sql.DB
	writer            *events.Writer
	hub               *events.Hub
	homeDir           string
	sessionPath       string
	trustStore        *workspace.TrustStore
	outboxStore       *hooks.OutboxStore
	runs              *store.RunRepo
	calls             *store.CallRepo
	projects          *store.ProjectRepo
	sessionDB         *store.SessionRepo
	msgRepo           *store.MessageRepo
	skillRepo         *store.SkillSnapshotRepo
	skillsDir         string
	builtinDir        string
	sandbox           string
	artifacts         *artifacts.Service
	compaction        *compaction.Service
	approvals         *store.ApprovalRepo
	standingApprovals *store.StandingApprovalRepo
	// OnChildRunsCreated is called after delegate_heroes creates children.
	// The coordinator provides this to enqueue child runs.
	OnChildRunsCreated func(ctx context.Context, runIDs []string)
	// MCP wires the MCP tools-only client stores for Run freezing.
	MCP *api.MCPServer
}

// registerCreateSkill exposes the Agent-driven Skill authoring tool. The
// implementation writes into the Worker user skills root through skillsmgmt,
// so it works in sandboxed Runs where the workspace cannot write there.
func (e *agentExecutor) registerCreateSkill(registry *tools.Registry) error {
	service := &skillsmgmt.Service{UserRoot: e.skillsDir, BuiltinRoot: e.builtinDir, HomeDir: e.homeDir}
	_, err := registry.Register(&tools.CreateSkillTool{Create: func(input tools.CreateSkillInput) (tools.CreateSkillResult, error) {
		created, err := service.Create(skillsmgmt.CreateInput{
			ID: input.ID, Name: input.Name, Description: input.Description,
			Prompt: input.Prompt, AllowedTools: input.AllowedTools,
		})
		if err != nil {
			return tools.CreateSkillResult{}, err
		}
		return tools.CreateSkillResult{ID: created.ID, Path: created.Path,
			Description: created.Description, AllowedTools: created.AllowedTools}, nil
	}})
	if err != nil {
		return fmt.Errorf("register create_skill: %w", err)
	}
	return nil
}

// delegationRepo returns the Session-scoped delegation repository with the
// file-native Hero resolver wired (V2). Host delegation resolves global Heroes
// from immutable file revisions, never from the removed global hero SQL.
func (e *agentExecutor) delegationRepo() *store.DelegationRepo {
	var sources *globalsource.Store
	var models *store.ModelRepo
	var policies *fileconfig.PolicyStore
	if e.runs != nil {
		sources = e.runs.HeroSources
		models = e.runs.Models
		policies = e.runs.Policies
	}
	return &store.DelegationRepo{DB: e.db, HeroSources: sources, Models: models, Policies: policies}
}

type sessionExecutorRouter struct {
	sessions *sessionstore.Manager
	build    func(*sql.DB, string) (*agentExecutor, error)
	onChild  func(context.Context, []string)
}

func (r *sessionExecutorRouter) Execute(ctx context.Context, run *domain.AgentRun) (domain.RunOutput, error) {
	if r == nil || r.sessions == nil || r.build == nil {
		return domain.RunOutput{}, fmt.Errorf("Session executor router is unavailable")
	}
	db, err := r.sessions.OpenSession(ctx, run.SessionID)
	if err != nil {
		return domain.RunOutput{}, err
	}
	path, err := r.sessions.SessionPath(run.SessionID)
	if err != nil {
		return domain.RunOutput{}, err
	}
	executor, err := r.build(db, path)
	if err != nil {
		return domain.RunOutput{}, err
	}
	executor.OnChildRunsCreated = r.onChild
	return executor.Execute(ctx, run)
}

func (r *sessionExecutorRouter) CheckPrompt(ctx context.Context, sessionID, prompt string, parts []domain.ContentBlock) api.PromptHookOutcome {
	if r == nil || r.sessions == nil || r.build == nil {
		return api.PromptHookOutcome{Error: fmt.Errorf("Session prompt router is unavailable")}
	}
	db, err := r.sessions.OpenSession(ctx, sessionID)
	if err != nil {
		return api.PromptHookOutcome{Error: err}
	}
	path, err := r.sessions.SessionPath(sessionID)
	if err != nil {
		return api.PromptHookOutcome{Error: err}
	}
	executor, err := r.build(db, path)
	if err != nil {
		return api.PromptHookOutcome{Error: err}
	}
	return executor.CheckPrompt(ctx, sessionID, prompt, parts)
}

// freezeMCPIntoRegistry freezes the Run's MCP snapshots (atomic server+tool
// rows), registers frozen McpTool adapters, and returns a per-Run connection
// set. Required server failures abort Run initialization; optional failures
// freeze an unavailable snapshot and continue. Returns nil connection set when
// MCP is disabled.
//
// allowlist filters exposed MCP tools to the exact intersection with a Hero's
// allowedTools (delegation children): a Hero never sees MCP tools outside its
// frozen allowlist. nil allowlist means no filtering (Host runs).
func (e *agentExecutor) freezeMCPIntoRegistry(ctx context.Context, run *domain.AgentRun,
	session *domain.Session, toolReg *tools.Registry, allowlist []string) (*mcpclient.RunConnectionSet, error) {
	if e.MCP == nil {
		return nil, nil
	}
	allowed := map[string]bool{}
	if allowlist != nil {
		for _, name := range allowlist {
			allowed[name] = true
		}
	}
	// FreezeRun is idempotent per Run: on approval resume / rewind it reuses
	// the already-frozen snapshots verbatim, so a Run's capability set is
	// immutable even if bindings changed in between.
	servers, err := e.MCP.FreezeRun(ctx, run.ID, session.ProjectID)
	if err != nil {
		return nil, err
	}
	connSet := mcpclient.NewRunConnectionSet(run.ID)
	// tools/list_changed from any server marks the matching binding's FUTURE
	// catalog stale; the active Run's frozen Registry is never hot-updated.
	connSet.SetListChangedHandler(func() {
		ctx := context.Background()
		for _, server := range servers {
			if err := e.MCP.Catalogs.MarkCatalogStale(ctx, server.Snapshot.BindingID, 0); err != nil {
				slog.Warn("mark mcp catalog stale", "binding", server.Snapshot.BindingID, "error", err)
			}
		}
	})
	publisher := &mcpBytesPublisher{service: e.artifacts, projectID: session.ProjectID,
		sessionID: run.SessionID, runID: run.ID}
	recorder := &mcpRecorder{runs: e.MCP.Runs, runID: run.ID}
	for _, server := range servers {
		serverID := server.Snapshot.ID
		if server.Snapshot.UnavailableReason != "" {
			// Optional server unavailable: freeze the unavailable fact; no tools.
			continue
		}
		version := server.Version
		for _, frozen := range server.Tools {
			toolID := frozen.ID
			remoteName := frozen.RemoteName
			exposedName := frozen.ExposedName
			// Delegation child: expose only the exact intersection with the
			// Hero's frozen allowlist. Host runs (nil allowlist) expose all
			// binding-selected tools.
			if allowlist != nil && !allowed[exposedName] {
				continue
			}
			definition := domain.ToolDefinition{
				Name:        exposedName,
				Description: frozen.Description,
				Parameters:  frozen.InputSchema,
				RiskClass:   frozen.RiskClass,
			}
			mcpTool := &mcpclient.Tool{
				DefinitionSnapshot: definition,
				ServerSlug:         exposedName,
				RemoteName:         remoteName,
				Recorder:           recorder,
				Publisher:          publisher,
				RunServerID:        serverID,
				RunToolID:          toolID,
				ProfileVersionID:   server.Snapshot.ProfileVersionID,
				ProjectID:          session.ProjectID,
				BindingID:          server.Snapshot.BindingID,
				BindingRevision:    server.Snapshot.BindingRevision,
				CatalogDigest:      server.Snapshot.CatalogDigest,
				SchemaDigest:       frozen.SchemaDigest,
				GenerationProvider: func() int { return connSet.CurrentGeneration(serverID) },
				ConnectionProvider: func() *mcpclient.Session {
					sess, _, err := connSet.GetOrConnect(ctx, serverID, version, e.mcpConnectOption(), slog.Default())
					if err != nil {
						slog.Warn("mcp reconnect failed", "run", run.ID, "server", serverID, "error", err)
						return nil
					}
					return sess
				},
			}
			if _, err := toolReg.Register(mcpTool); err != nil {
				connSet.Close()
				return nil, fmt.Errorf("register mcp tool %s: %w", exposedName, err)
			}
		}
	}
	return connSet, nil
}

func (e *agentExecutor) mcpConnectOption() mcpclient.ConnectOption {
	return mcpclient.ConnectOption{
		ResolveSecret:          e.MCP.ResolveSecret,
		Logger:                 slog.Default(),
		AllowedPrivateNetworks: e.MCP.AllowedPrivate,
	}
}

func (e *agentExecutor) Execute(ctx context.Context, run *domain.AgentRun) (domain.RunOutput, error) {
	if run.RunKind == domain.RunKindContextCompaction {
		return e.executeContextCompaction(ctx, run)
	}
	if run.RunKind == domain.RunKindDelegatedAgent {
		return e.executeDelegatedChild(ctx, run)
	}
	frozen, err := e.loadFrozenResume(ctx, run.ID)
	if err != nil {
		return domain.RunOutput{}, err
	}
	var resumeState *agent.ResumeState
	if frozen != nil {
		resumeState = frozen.State
	}

	session, err := e.sessionDB.FindByID(ctx, run.SessionID)
	if err != nil || session == nil {
		return domain.RunOutput{}, fmt.Errorf("load session: %w", err)
	}
	resolved, err := e.runs.ResolveAndFreezeConfig(ctx, run)
	if err != nil {
		return domain.RunOutput{}, err
	}
	wSpace, canonicalRoot, trusted, err := e.prepareWorkspace(ctx, run, resolved)
	if err != nil {
		return domain.RunOutput{}, err
	}
	if run.BaseMessageID == "" {
		if session.ActiveLeafMessageID == nil {
			return domain.RunOutput{}, fmt.Errorf("session has no active message leaf")
		}
		run.BaseMessageID = *session.ActiveLeafMessageID
	}
	var history []domain.Message
	if run.CommitFormatVersion == domain.CommitFormatSpeakerV2 {
		projected, projectErr := (&store.ContextProjector{DB: e.db}).ProjectAndFreeze(ctx, *run)
		if projectErr != nil {
			return domain.RunOutput{}, fmt.Errorf("project target-aware context: %w", projectErr)
		}
		history = projected.Messages
	} else {
		history, err = e.msgRepo.Lineage(ctx, run.SessionID, run.BaseMessageID)
		if err != nil {
			return domain.RunOutput{}, fmt.Errorf("load message history: %w", err)
		}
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
	snapshotRoot := filepath.Join(e.sessionPath, "snapshots", "runs", run.ID)
	if e.sessionPath == "" {
		snapshotRoot = wDir
	}
	snapDir := filepath.Join(snapshotRoot, "skills")
	if e.sessionPath != "" && workspace.SandboxMode(e.sandbox) != workspace.SandboxNone && resumeState != nil &&
		resumeState.SkillCatalogState == "materialized" && resumeState.SkillCatalogDigest != "" {
		snapDir = filepath.Join(e.sessionPath, "snapshots", "skills", "sha256-"+resumeState.SkillCatalogDigest)
	}

	composition, err := e.composeRunPrompt(ctx, run, resolved, resumeState, canonicalRoot, trusted, snapDir, snapshotRoot)
	if err != nil {
		return domain.RunOutput{}, err
	}
	systemPrompt := composition.Prompt
	systemPromptSections := composition.Sections
	skillCatalogState := composition.CatalogState
	skillCatalogDigest := composition.CatalogDigest
	snapDir = composition.SnapDir

	var wManager *workspace.Manager
	if skillCatalogState == "disabled" {
		// Read is statically denied: register no /skills mount and do not
		// create an empty snapshot directory.
		wManager, err = workspace.NewManager(canonicalRoot, ioDir, "", workspace.SandboxMode(e.sandbox))
	} else {
		wManager, err = workspace.NewManagerWithSkills(canonicalRoot, ioDir, snapDir, workspace.SandboxMode(e.sandbox))
	}
	if err != nil {
		return domain.RunOutput{}, fmt.Errorf("create workspace: %w", err)
	}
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
	// Register delegate_tasks with the Host delegation provider, plus its
	// legacy delegate_heroes alias so runs started before the rename can replay
	// persisted tool calls and approval records. Models only ever see
	// delegate_tasks (aliases are hidden by the Registry).
	delegateTasks := &tools.DelegateTasksTool{Provider: e.delegateProvider(run), RunID: run.ID, SessionID: run.SessionID}
	if _, err := toolReg.Register(delegateTasks); err != nil {
		return domain.RunOutput{}, fmt.Errorf("register delegate_tasks: %w", err)
	}
	if _, err := toolReg.RegisterAlias("delegate_heroes", "delegate_tasks", delegateTasks.LegacySchema()); err != nil {
		return domain.RunOutput{}, fmt.Errorf("register delegate_heroes alias: %w", err)
	}
	if resolved.Effective.Hero != nil {
		toolReg.Restrict(resolved.Effective.Hero.AllowedTools)
	}

	// Freeze MCP server/tool snapshots BEFORE the first Provider request and
	// register the frozen McpTool adapters. Required server failures abort the
	// Run; optional servers freeze an unavailable snapshot and continue.
	mcpConnSet, mcpErr := e.freezeMCPIntoRegistry(ctx, run, session, toolReg, nil)
	if mcpErr != nil {
		return domain.RunOutput{}, mcpErr
	}
	if mcpConnSet != nil {
		defer mcpConnSet.Close()
	}

	prepared, err := e.compaction.Prepare(ctx, run, history, resolved.Effective, systemPrompt, toolReg.Definitions())
	if err != nil {
		return domain.RunOutput{}, err
	}
	chatHistory := prepared.Messages
	// Restore the private parent transcript after delegated children settle.
	// It carries the original assistant tool_call followed by the folded result.
	chatHistory, resumeMessages, err := e.injectToolCallResults(ctx, run.ID, chatHistory)
	if err != nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorTranscriptCorrupt, err)
	}
	var compactionConfig domain.CompactionPolicyConfig
	if err := json.Unmarshal(resolved.Effective.CompactionPolicy.Config, &compactionConfig); err != nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorCompactionConfigInvalid, err)
	}
	var historyTool *tools.CompactedHistoryTool
	heroAllowsHistory := resolved.Effective.Hero == nil || slices.Contains(resolved.Effective.Hero.AllowedTools, "search_compacted_history")
	if heroAllowsHistory && compactionConfig.AllowHistoryLookup &&
		(prepared.Checkpoint != nil || compactionConfig.Mode == domain.CompactionManualAndAuto) {
		checkpoint := domain.ContextCompaction{}
		if prepared.Checkpoint != nil {
			checkpoint = *prepared.Checkpoint
		}
		historyTool = tools.NewCompactedHistoryTool(history, checkpoint)
		if resumeState != nil {
			historyTool.UseRunLocal(run.ID, resumeState.Generated, resumeState.MidRunCompaction.CoveredGenerated)
		}
		if _, err := toolReg.Register(historyTool); err != nil {
			return domain.RunOutput{}, fmt.Errorf("register compacted history lookup: %w", err)
		}
	}

	var runCompactor *compaction.RunCompactor
	if historyTool != nil {
		runCompactor, err = compaction.NewRunCompactor(e.compaction, run, resolved.Effective, historyTool)
	} else {
		runCompactor, err = compaction.NewRunCompactor(e.compaction, run, resolved.Effective)
	}
	if err != nil {
		return domain.RunOutput{}, err
	}
	// BuiltinToolPolicy must observe the FINAL effective tool set (after Hero
	// Restrict and conditional registration), so it is constructed from the
	// completed Registry. Unknown/restricted tools resolve to RiskSensitive.
	tp, policyErr := agent.NewBuiltinToolPolicy(resolved.Effective.ToolPolicy, toolReg)
	if policyErr != nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorToolPolicyFailed, policyErr)
	}
	var effectiveToolPolicy agent.ToolPolicy = tp
	var knownTaskSkills map[string]bool
	if resolved.Effective.Hero == nil {
		knownTaskSkills = make(map[string]bool)
		for _, skill := range skills.Discover(e.skillsDir, e.builtinDir) {
			knownTaskSkills[skill.Manifest.ID] = true
		}
		effectiveToolPolicy = &delegationAdmissionToolPolicy{Base: tp,
			Delegations: e.delegationRepo(), SessionID: run.SessionID,
			KnownSkills: knownTaskSkills}
	}
	var delegationHook agent.PreToolHook
	if resolved.Effective.Hero == nil {
		delegationHook = delegationAdmissionHook(e.delegationRepo(), run.SessionID, knownTaskSkills)
	}
	// Single chain assembly path shared by fresh and resume runs (I6).
	policyChain, chainErr := agent.BuildRunPolicyChain(resolved.Effective.ToolPolicy, resolved.Effective.ToolPolicyHooks, delegationHook)
	if chainErr != nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorToolPolicyFailed, chainErr)
	}
	// Spill policy (design 二 P2): enabled by the frozen tool policy config.
	var toolPolicyCfg domain.ToolPolicyConfig
	if json.Unmarshal(resolved.Effective.ToolPolicy.Config, &toolPolicyCfg) == nil && toolPolicyCfg.MaxInlineToolResultBytes > 0 {
		spillStore := spill.NewLocal(filepath.Join(e.homeDir, "spill"))
		if _, regErr := policyChain.RegisterPost(agent.SpillPostHook(spillStore, toolPolicyCfg.MaxInlineToolResultBytes, func(exec *agent.ToolExecution) spill.Owner {
			return spill.Owner{SessionID: run.SessionID}
		})); regErr != nil {
			return domain.RunOutput{}, domain.NewCodedError(domain.ErrorToolPolicyFailed, regErr)
		}
	}
	frozenChain, freezeErr := policyChain.Freeze()
	if freezeErr != nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorToolPolicyFailed, freezeErr)
	}
	// Stage 0 capability shell: frozen per-run views owned by the Run. The MCP
	// connection set keeps its existing close site for now; Stage 1 folds it
	// into this snapshot's disposer.
	capSnapshot := capability.New(run.ID, run.ExecutionDepth, toolReg, frozenChain)
	defer capSnapshot.Dispose()
	loop := &agent.Loop{
		Provider: provider, ModelRouter: router, TurnPlanner: agent.ContextTurnPlanner{},
		MidRunCompactor:   runCompactor,
		VisionResolver:    &agent.BuiltinVisionResolver{Loader: e.artifacts},
		ImageDescriptions: &store.ImageDescriptionRepo{DB: e.db},
		Tools:             toolReg, ToolPolicy: effectiveToolPolicy, ToolPolicySnapshot: resolved.Effective.ToolPolicy,
		PolicyChain:           frozenChain,
		StandingScopeResolver: toolReg, StandingApprovals: e.standingApprovals,
		WorkspaceID: wSpace.ID, SessionID: session.ID, Events: e.writer, Hub: e.hub, Recorder: e.calls,
		QueuedInputs: &queueAdapter{repo: &store.QueueRepo{DB: e.db}},
		SteeringMode: domain.QueueOneAtATime, FollowUpMode: domain.QueueOneAtATime,
		AllowQuestions:     true,
		MaxIterations:      resolved.Effective.MaxIterations,
		ContextTokens:      resolved.Effective.ContextTokens,
		MaxOutput:          resolved.Effective.MaxOutputTokens,
		ToolExecution:      resolved.Effective.ToolExecution,
		TodoStore:          todoStore,
		DelegationDetector: e.runs,
		Reminders: agent.NewReminderRegistry(
			&agent.TodoReminderProvider{Store: todoStore},
			&agent.BudgetReminderProvider{},
		),
	}
	if resumeState != nil {
		// Resume pins the digest version and replays the frozen standing
		// authorization snapshot instead of querying live rules.
		loop.ApprovalDigestVersion = resumeState.ApprovalDigestVersion
		loop.StandingAuthorizationSnapshot = resumeState.StandingAuthorizations
	}
	if e.hub != nil {
		loop.LivePublisher = e.hub
	}
	var runStartContext string
	if !resolved.Effective.HookConfig.IsEmpty() {
		loop.HookLife = agent.NewHookLifecycle(resolved.Effective.HookConfig).WithRun(run.ID, session.ID)
		// RunStart hook: inject additionalContext as a one-shot reminder for
		// iteration 1 only (never repeated on later iterations or resumes).
		runStartSource := "initial"
		if resumeState != nil {
			runStartSource = "retry"
		}
		runStartContext = loop.HookLife.RunStart(ctx, runStartSource)
	}
	if runStartContext != "" {
		loop.Reminders.Register(&agent.RunStartReminderProvider{Context: runStartContext})
	}
	overflowRecovery := func(recoveryCtx context.Context) ([]domain.ChatMessage, error) {
		result, recoveryErr := e.compaction.RecoverOverflow(recoveryCtx, run, history, resolved.Effective,
			systemPrompt, toolReg.Definitions())
		if recoveryErr == nil && result.Checkpoint != nil && compactionConfig.AllowHistoryLookup {
			if historyTool == nil {
				historyTool = tools.NewCompactedHistoryTool(history, *result.Checkpoint)
				if _, registerErr := toolReg.Register(historyTool); registerErr != nil {
					return nil, registerErr
				}
			} else {
				historyTool.UseCheckpoint(*result.Checkpoint)
			}
		}
		return result.Messages, recoveryErr
	}
	if compactionConfig.Mode != domain.CompactionManualAndAuto || !compactionConfig.AllowOverflowRecovery {
		overflowRecovery = nil
	}
	var approvalResolution *agent.ApprovalResolution
	if frozen != nil {
		approvalResolution = frozen.Resolution
	}
	claimGen, startIteration, err := e.resumeCounters(ctx, run.ID, resumeState)
	if err != nil {
		return domain.RunOutput{}, err
	}

	result, err := loop.Run(ctx, agent.RunInput{
		RunID: run.ID, Model: resolved.Effective.APIModel,
		ProviderProfileID: resolved.Effective.ProviderProfileID,
		ModelProfileID:    resolved.Effective.ModelProfileID,
		RequestedConfig:   run.RequestedConfig, EffectiveConfig: run.EffectiveConfig,
		InitialRuntime: resolved.Effective.InitialRuntime, Routing: resolved.Effective.Routing,
		VisionPolicy: resolved.Effective.VisionPolicy, ThinkingEffort: resolved.Effective.ThinkingEffort,
		SystemPrompt: systemPrompt, History: chatHistory, OverflowRecovery: overflowRecovery,
		Resume: resumeState, Approval: approvalResolution,
		SkillCatalogState: string(skillCatalogState), SkillCatalogDigest: skillCatalogDigest,
		PromptSections:    systemPromptSections,
		RequestGeneration: claimGen, StartIteration: startIteration,
	})

	// Queue observer hooks (RunEnd / SessionEnd) via durable outbox.
	e.queueRunEndObserver(ctx, run, session, wSpace, resolved.Effective, err, result.Iterations)

	if err != nil {
		return e.suspendForInteraction(ctx, run.ID, err)
	}
	if e.approvals != nil {
		if err := e.approvals.CompleteExecuting(context.WithoutCancel(ctx), run.ID); err != nil {
			return domain.RunOutput{}, domain.NewCodedError(domain.ErrorEventPersistence, err)
		}
	}
	outputMessages := result.Generated
	if len(resumeMessages) != 0 {
		outputMessages = make([]domain.ChatMessage, 0, len(resumeMessages)+len(result.Generated))
		outputMessages = append(outputMessages, resumeMessages...)
		outputMessages = append(outputMessages, result.Generated...)
	}
	if result.Waiting {
		if err := e.persistWaitingTranscript(ctx, run, outputMessages); err != nil {
			return domain.RunOutput{}, err
		}
	}
	return domain.RunOutput{Messages: outputMessages, Waiting: result.Waiting}, nil
}

// enqueueQueuedChildren finds queued child runs for this parent whose task
// dependencies are satisfied (dynamic task graph readiness) and notifies the
// coordinator so children start executing. Dependent tasks whose dependencies
// have not settled stay queued and are woken by the coordinator's
// enqueueReadySuccessors when their dependencies settle.
func (e *agentExecutor) enqueueQueuedChildren(ctx context.Context, parentRunID string) {
	if e.OnChildRunsCreated == nil {
		return
	}
	rows, err := e.db.QueryContext(ctx,
		`SELECT id FROM agent_runs WHERE parent_run_id=? AND status='queued'`, parentRunID)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rowErr := rows.Err()
	closeErr := rows.Close()
	if rowErr != nil || closeErr != nil {
		return
	}
	if len(ids) > 0 {
		ready, filterErr := (&store.DelegationRepo{DB: e.db}).ReadyChildrenForEnqueue(ctx, ids)
		if filterErr != nil {
			slog.Warn("filter queued children by task readiness", "parentRunID", parentRunID, "error", filterErr)
			return
		}
		if len(ready) > 0 {
			e.OnChildRunsCreated(ctx, ready)
		}
	}
}

func (e *agentExecutor) executeContextCompaction(ctx context.Context, run *domain.AgentRun) (domain.RunOutput, error) {
	resolved, err := e.runs.ResolveAndFreezeConfig(ctx, run)
	if err != nil {
		return domain.RunOutput{}, err
	}
	workspaceRecord, err := e.loadProjectWorkspace(ctx, run.SessionID)
	if err != nil {
		return domain.RunOutput{}, err
	}
	workDir := filepath.Join(e.homeDir, "runtime", "runs", run.ID)
	ioDir := filepath.Join(workDir, "io")
	if err := os.MkdirAll(ioDir, 0o700); err != nil {
		return domain.RunOutput{}, err
	}
	manager, err := workspace.NewManager(workspaceRecord.HostPath, ioDir, filepath.Join(workDir, "skills"), workspace.SandboxMode(e.sandbox))
	if err != nil {
		return domain.RunOutput{}, err
	}
	manager.ProtectHome(e.homeDir)
	registry, err := tools.NewDefaultRegistry(manager)
	if err != nil {
		return domain.RunOutput{}, err
	}
	err = e.compaction.ExecuteManual(ctx, run, resolved, "You are a helpful assistant.", registry.Definitions())
	return domain.RunOutput{}, err
}

// injectToolCallResults appends the Waiting run's private transcript after the
// canonical history. RunMessageRepo performs the folded-result projection by
// provider-visible tool_call_id and closes SQLite rows between queries.
func (e *agentExecutor) injectToolCallResults(ctx context.Context, runID string,
	history []domain.ChatMessage) ([]domain.ChatMessage, []domain.ChatMessage, error) {
	resumeMessages, err := (&store.RunMessageRepo{DB: e.db}).ResumeMessages(ctx, runID)
	if err != nil {
		return nil, nil, err
	}
	return append(history, resumeMessages...), resumeMessages, nil
}

func (e *agentExecutor) resolveProvider(resolved *store.ResolvedRunConfig) (llm.Provider, error) {
	runtime := resolved.Effective.InitialRuntime
	if runtime.ModelProfileID == "" {
		runtime = domain.ModelRuntimeSnapshot{ProviderProfileID: resolved.Provider.ID,
			ModelProfileID: resolved.Model.ID, APIModel: resolved.Model.ModelName,
			BaseURL: resolved.Provider.BaseURL, APIKey: resolved.Provider.APIKey,
			Proxy: resolved.Provider.Proxy, ContextTokens: resolved.Model.ContextWindow,
			MaxOutputTokens: resolved.Model.MaxOutputTokens, SupportsVision: resolved.Model.SupportsVision,
			SupportsToolUse: resolved.Model.SupportsToolUse, SupportsThinking: resolved.Model.SupportsThinking}
	}
	return e.resolveRuntimeProvider(runtime)
}

// livePublisherFor returns the live delta publisher for a Run. Delegated
// children additionally translate their tool/turn activity into live
// child_progress events on the parent run's channel (bounded, non-durable) so
// the parent surface can render per-task activity without a second SSE
// subscription. Returns nil when no Hub is configured.
func (e *agentExecutor) livePublisherFor(run *domain.AgentRun) events.LivePublisher {
	if e.hub == nil {
		return nil
	}
	if run.RunKind != domain.RunKindDelegatedAgent || run.ParentRunID == "" {
		return e.hub
	}
	var groupID, taskName string
	if err := e.db.QueryRow(`SELECT i.group_id,i.name FROM delegation_item_attempts a
		JOIN delegation_items i ON i.id=a.item_id
		WHERE a.child_run_id=?`, run.ID).Scan(&groupID, &taskName); err != nil {
		return e.hub // not a resolvable delegation child: plain forwarding
	}
	return &childProgressPublisher{
		hub: e.hub, childRunID: run.ID, parentRunID: run.ParentRunID,
		groupID: groupID, taskName: taskName, reported: make(map[string]struct{}),
	}
}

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

func (e *agentExecutor) resolveRuntimeProvider(runtime domain.ModelRuntimeSnapshot) (llm.Provider, error) {
	if strings.TrimSpace(runtime.APIKey) == "" {
		return nil, domain.NewCodedError(domain.ErrorProviderCredentialUnavailable,
			fmt.Errorf("provider %s has no API key configured", runtime.ProviderProfileID))
	}
	provider, err := llm.NewProviderForAPI(runtime.Protocol(), llm.ProviderConfig{
		BaseURL: runtime.BaseURL, APIKey: llm.NewSecret(runtime.APIKey),
		Model: runtime.APIModel, MaxTokens: runtime.MaxOutputTokens,
	})
	if err != nil {
		return nil, domain.NewCodedError(domain.ErrorProviderConfigurationInvalid, err)
	}
	return provider, nil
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

type queueAdapter struct{ repo *store.QueueRepo }

func (a *queueAdapter) Drain(ctx context.Context, runID string, kind domain.QueuedInputKind, mode domain.QueueMode) ([]domain.QueuedInput, error) {
	return a.repo.Drain(ctx, runID, kind, mode)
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

func (e *agentExecutor) queueRunEndObserver(ctx context.Context, run *domain.AgentRun, session *domain.Session,
	wSpace *domain.ProjectWorkspace, effective domain.EffectiveRunConfig, runErr error, iterations int) {
	if e.outboxStore == nil || effective.HookConfig.IsEmpty() {
		return
	}

	status := "succeeded"
	errCode := ""
	if runErr != nil {
		status = "failed"
		errCode = string(domain.ErrorCodeOf(runErr))
	}

	payloadJSON, _ := json.Marshal(map[string]any{
		"status":     status,
		"error_code": errCode,
		"iterations": iterations,
	})

	canonicalRoot, _ := workspace.CanonicalWorkspaceRoot(wSpace.HostPath)
	deliveryID := fmt.Sprintf("runend_%s", run.ID)
	entry := hooks.OutboxEntry{
		DeliveryID:    deliveryID,
		EventID:       0, // event_id is UNIQUE; we use delivery_id as primary
		RunID:         run.ID,
		SessionID:     session.ID,
		EventType:     "RunEnd",
		PayloadJSON:   string(payloadJSON),
		WorkspaceID:   wSpace.ID,
		WorkspaceRoot: canonicalRoot,
		Status:        hooks.OutboxStatusPending,
		CreatedAt:     time.Now(),
	}
	// Use a background context so the outbox write is not cancelled with the run.
	tx, err := e.db.BeginTx(context.Background(), nil)
	if err != nil {
		slog.Warn("outbox: begin tx for RunEnd", "run_id", run.ID, "error", err)
		return
	}
	if err := e.outboxStore.InsertOutbox(ctx, tx, entry); err != nil {
		slog.Warn("outbox: insert RunEnd", "run_id", run.ID, "error", err)
		tx.Rollback()
		return
	}
	tx.Commit()
}

// CheckPrompt implements api.PromptHookGate: evaluates UserPromptSubmit hooks
// before a new run is created. Fail-open on any infrastructure error.
func (e *agentExecutor) CheckPrompt(ctx context.Context, sessionID, prompt string, parts []domain.ContentBlock) api.PromptHookOutcome {
	wSpace, err := e.loadProjectWorkspace(ctx, sessionID)
	if err != nil {
		return api.PromptHookOutcome{Error: fmt.Errorf("load workspace for prompt hook: %w", err)}
	}
	canonicalRoot, err := workspace.CanonicalWorkspaceRoot(wSpace.HostPath)
	if err != nil {
		return api.PromptHookOutcome{Error: fmt.Errorf("resolve workspace root: %w", err)}
	}

	globalLayer, err := hooks.LoadGlobalHookLayer(e.homeDir)
	if err != nil {
		return api.PromptHookOutcome{Error: err}
	}
	envLayer, err := hooks.LoadEnvHookLayer(e.homeDir)
	if err != nil {
		return api.PromptHookOutcome{Error: err}
	}
	trusted, trustErr := e.trustStore.IsTrusted(wSpace.ID, canonicalRoot)
	if trustErr != nil {
		return api.PromptHookOutcome{Error: fmt.Errorf("check workspace trust: %w", trustErr)}
	}
	var wsLayer *hooks.HookLayer
	if trusted {
		if err := e.verifyWorkspaceConfigPinned(wSpace.ID, canonicalRoot); err != nil {
			return api.PromptHookOutcome{Error: err}
		}
		wsLayer, err = hooks.LoadWorkspaceHookLayer(canonicalRoot)
		if err != nil {
			return api.PromptHookOutcome{Error: err}
		}
	}
	set, err := hooks.ResolveHookSet(globalLayer, envLayer, wsLayer)
	if err != nil {
		return api.PromptHookOutcome{Error: err}
	}
	if set.IsEmpty() || len(set["UserPromptSubmit"].Matchers) == 0 {
		return api.PromptHookOutcome{}
	}

	d := hooks.NewDispatcher(set, canonicalRoot, nil)
	if d == nil {
		return api.PromptHookOutcome{}
	}
	dec := d.Dispatch(ctx, "UserPromptSubmit", "", hooks.HookInput{
		DeliveryID:    "prompt_" + sessionID,
		EventType:     "UserPromptSubmit",
		SessionID:     sessionID,
		WorkspaceID:   wSpace.ID,
		WorkspaceRoot: canonicalRoot,
		Prompt:        prompt,
	})
	return api.PromptHookOutcome{
		Blocked:           dec.Block,
		Reason:            dec.Reason,
		AdditionalContext: dec.AdditionalContext,
	}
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

func msgToChat(msg domain.Message) domain.ChatMessage {
	return domain.ChatMessage{Role: domain.Role(msg.Role), Content: append([]domain.ContentBlock(nil), msg.Parts...)}
}

func main() {
	if err := run(); err != nil {
		slog.Error("ennoworker stopped", "error", err)
		os.Exit(1)
	}
}

func tickSessionAutoResume(ctx context.Context, db *sql.DB, coordinator *runs.Coordinator, sessionID string) error {
	continuation, err := (&store.DelegationRepo{DB: db}).TickSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if continuation == nil {
		return nil
	}
	if err := coordinator.Enqueue(context.Background(), continuation.ID); err != nil {
		return fmt.Errorf("enqueue continuation run %s: %w", continuation.ID, err)
	}
	return nil
}

// describePromptSections renders the section record as one compact log field:
// kind, id and byte count per section, in composition order.
func describePromptSections(sections []domain.PromptSection) string {
	parts := make([]string, 0, len(sections))
	for _, section := range sections {
		parts = append(parts, fmt.Sprintf("%s/%s=%dB", section.Kind, section.ID, section.Bytes))
	}
	return strings.Join(parts, " ")
}
