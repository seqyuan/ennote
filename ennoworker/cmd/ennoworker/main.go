package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	wSpace, err := e.loadProjectWorkspace(ctx, run.SessionID)
	if err != nil {
		return domain.RunOutput{}, fmt.Errorf("load project: %w", err)
	}
	// Compute canonical workspace root and trust before hooks.
	canonicalRoot, err := workspace.CanonicalWorkspaceRoot(wSpace.HostPath)
	if err != nil {
		return domain.RunOutput{}, fmt.Errorf("canonical workspace root: %w", err)
	}
	trusted, trustErr := e.trustStore.IsTrusted(wSpace.ID, canonicalRoot)
	if trustErr != nil {
		return domain.RunOutput{}, fmt.Errorf("check workspace trust: %w", trustErr)
	}
	if trusted {
		if err := e.verifyWorkspaceConfigPinned(wSpace.ID, canonicalRoot); err != nil {
			return domain.RunOutput{}, err
		}
	}
	var trustedAt time.Time
	if trusted && e.trustStore != nil {
		records, _ := e.trustStore.List()
		for _, r := range records {
			if r.WorkspaceID == wSpace.ID && r.CanonicalRoot == canonicalRoot {
				trustedAt = r.TrustedAt
				break
			}
		}
	}

	// Project tool policy patch + hooks (design 一 Stage 2a/2b): a trusted
	// workspace may whole-row replace the tool policy config and declare
	// project listeners for FRESH runs only. Resume loads the already-frozen
	// config and never re-reads workspace files (G5).
	if err := e.applyWorkspaceToolPolicy(ctx, run, &resolved.Effective, canonicalRoot, trusted); err != nil {
		return domain.RunOutput{}, err
	}

	// Resolve hooks config (Phase 2): global + workspace layers, trust-gated.
	// The resolved set is frozen into the effective config so later Phase 3
	// lifecycle wiring reads a stable snapshot.
	if err := e.resolveAndFreezeHooks(ctx, run, wSpace, &resolved.Effective, canonicalRoot, trusted, trustedAt); err != nil {
		return domain.RunOutput{}, fmt.Errorf("hooks config: %w", err)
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

	// The base of the prompt is platform-owned: either the frozen Agent prompt,
	// or the platform Hero envelope plus the frozen Hero definition.
	baseSegments := agent.BaseSystemPromptSegments(resolved.SystemPrompt.AgentPrompt)
	if resolved.Effective.Hero != nil {
		baseSegments = agent.HeroSystemPromptSegments(*resolved.Effective.Hero, resolved.SystemPrompt.AgentPrompt)
	}
	systemPrompt := ""
	var systemPromptSections []domain.PromptSection
	var skillCatalogState domain.SkillCatalogState
	var skillCatalogDigest string
	if resumeState != nil {
		// A resumed Run keeps the frozen prompt; load its section record so
		// context categories describe the same bytes. Missing sections simply
		// omit categories (the legacy three totals remain authoritative).
		if composition, loadErr := e.runs.LoadRunPromptComposition(ctx, run.ID); loadErr == nil {
			systemPromptSections = composition.Sections
		}
		skillCatalogState = domain.SkillCatalogState(resumeState.SkillCatalogState)
		if resumeState.SkillCatalogState == "materialized" && resumeState.SkillCatalogDigest != "" {
			if err := skills.VerifyMaterializedCatalog(snapDir, resumeState.SkillCatalogDigest); err != nil {
				return domain.RunOutput{}, domain.NewCodedError(domain.ErrorApprovalCheckpointInvalid, fmt.Errorf("catalog verification failed: %w", err))
			}
		}
		skillCatalogDigest = resumeState.SkillCatalogDigest
		systemPrompt = resumeState.SystemPrompt
	} else {
		// Load project context files (AGENTS/MEMORY). This is independent of
		// skill catalog availability and must always run for a fresh run.
		projCtx, loadErr := e.loadProjectContext(canonicalRoot, trusted)
		if loadErr != nil {
			slog.Warn("load project context failed", "error", loadErr)
			projCtx = &projectcontext.Context{}
		}

		// Check if read is allowed by frozen tool policy
		allowRead := agent.AllowsTool(resolved.Effective.ToolPolicy.Config, "read") &&
			(resolved.Effective.Hero == nil || slices.Contains(resolved.Effective.Hero.AllowedTools, "read"))
		catalogPrompt := ""
		if allowRead {
			// Build catalog from source roots
			sources := []skills.SourceRoot{
				{Name: "user", Path: e.skillsDir, Priority: 0},
			}
			if e.builtinDir != "" {
				sources = append(sources, skills.SourceRoot{Name: "builtin", Path: e.builtinDir, Priority: 1})
			}
			catalog := skills.BuildCatalog(sources)

			// Determine template vars based on sandbox mode
			sandboxMode := workspace.SandboxMode(e.sandbox)
			vars := skills.TemplateVars{Mode: "bwrap", Workspace: "/workspace", SkillDir: "/skills"}
			if sandboxMode == workspace.SandboxNone {
				// For none mode, skill_dir uses the absolute host path
				absSnapDir, _ := filepath.Abs(snapDir)
				vars = skills.TemplateVars{Mode: "none", Workspace: ".", SkillDir: absSnapDir}
			}

			plan, planErr := skills.PlanMaterialization(catalog, vars)
			if planErr != nil {
				slog.Warn("plan materialization failed", "error", planErr)
			} else {
				result, matErr := skills.MaterializeCatalog(snapshotRoot, plan, catalog)
				if matErr == nil && e.sessionPath != "" && workspace.SandboxMode(e.sandbox) != workspace.SandboxNone {
					target := filepath.Join(e.sessionPath, "snapshots", "skills", "sha256-"+result.CatalogDigest)
					matErr = skills.PromoteMaterializedCatalog(result, target)
					if matErr == nil {
						snapDir = result.Root
						_ = os.Remove(snapshotRoot)
					}
				}
				if matErr != nil {
					slog.Warn("materialize catalog failed", "error", matErr)
				} else {
					// Save snapshot records to DB
					if saveErr := e.skillRepo.SaveCatalog(ctx, run.ID, result.Records); saveErr != nil {
						slog.Warn("save catalog failed", "error", saveErr)
					}
					skillCatalogState = domain.SkillCatalogMaterialized
					skillCatalogDigest = result.CatalogDigest
				}
			}
			catalogPrompt = skills.BuildCatalogPrompt(catalog, 16*1024)
		} else {
			skillCatalogState = domain.SkillCatalogDisabled
			slog.Info("read tool not allowed by policy, skipping skill catalog")
		}

		// One ordered segment list produces both the exact prompt bytes and the
		// per-section identity record that the Run freezes, so nothing can be in
		// the prompt without also being in the record.
		taskSkills, taskSkillsErr := (&store.DelegationRepo{DB: e.db}).TaskFrozenSkillsForChildRun(ctx, run.ID)
		if taskSkillsErr != nil {
			return domain.RunOutput{}, fmt.Errorf("load task skills: %w", taskSkillsErr)
		}
		taskSegments, taskSkillsErr := e.taskPreloadSegments(resolved.Effective.Hero, taskSkills,
			fmt.Sprintf("task:%s", run.ID))
		if taskSkillsErr != nil {
			return domain.RunOutput{}, taskSkillsErr
		}
		segments := make([]systemprompt.Segment, 0, len(baseSegments)+6)
		segments = append(segments, baseSegments...)
		segments = append(segments, projCtx.Segments(catalogPrompt)...)
		heroSegments, heroSkillsErr := e.heroPreloadSegments(resolved.Effective.Hero)
		if heroSkillsErr != nil {
			return domain.RunOutput{}, heroSkillsErr
		}
		segments = append(segments, heroSegments...)
		selectedSegments, selectedErr := agent.SelectedSkillSegments(resolved.Effective.SelectedSkills,
			skills.Discover(e.skillsDir, e.builtinDir))
		if selectedErr != nil {
			return domain.RunOutput{}, selectedErr
		}
		segments = append(segments, selectedSegments...)
		segments = append(segments, taskSegments...)
		systemPrompt, systemPromptSections = systemprompt.Compose(segments)
		// Freeze what the model is about to be given before the first Provider
		// request, exactly like the effective config. A Run whose composition
		// cannot be recorded must not start: the point of the freeze is that no
		// model-visible input exists without a verifiable record of it.
		if freezeErr := e.runs.FreezeSystemPromptComposition(ctx, run.ID, store.PromptCompositionInput{
			Prompt: systemPrompt, Sections: systemPromptSections,
			SkillCatalogState: skillCatalogState, SkillCatalogDigest: skillCatalogDigest,
		}); freezeErr != nil {
			return domain.RunOutput{}, fmt.Errorf("freeze prompt composition: %w", freezeErr)
		}
		// Log the composition's identity, never its content: the Worker must stay
		// quiet about prompt text in logs (engine design, observability), while
		// the section record makes the composition auditable through the API.
		if digest, digestErr := systemprompt.SectionsDigest(systemPromptSections); digestErr == nil {
			slog.Info("composed system prompt", "runId", run.ID, "bytes", len(systemPrompt),
				"sectionsDigest", digest, "sections", describePromptSections(systemPromptSections))
		}
	}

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
	// Determine request generation: Claim count on this run from run_started
	// events. Re-claims (e.g. parent resume after waiting_children) must start
	// at generation = count-1 to avoid duplicate model_calls entries.
	var claimCount int
	if err := e.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM run_events WHERE run_id=? AND event_type='run_started'`,
		run.ID).Scan(&claimCount); err != nil {
		return domain.RunOutput{}, domain.NewCodedError(domain.ErrorEventPersistence, err)
	}
	claimGen := max(0, claimCount-1)
	// Re-claims that are not approval resumes (e.g. a parent waking from
	// waiting_children) must continue iteration numbering: tool_calls is unique
	// on (run_id, iteration, call_index) with no request-generation component,
	// so reusing iteration 1 would collide with the pre-wait batch and fail the
	// run. Approval resumes already continue past the checkpoint iteration via
	// ResumeState. A fresh run records no iterations and keeps the default.
	startIteration := 0
	if resumeState == nil {
		var maxIteration int
		if err := e.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(iteration),0) FROM (
			SELECT iteration FROM model_calls WHERE run_id=?
			UNION ALL SELECT iteration FROM tool_calls WHERE run_id=?)`,
			run.ID, run.ID).Scan(&maxIteration); err != nil {
			return domain.RunOutput{}, domain.NewCodedError(domain.ErrorEventPersistence, err)
		}
		if maxIteration > 0 {
			startIteration = maxIteration + 1
		}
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
		var approvalRequired *agent.ApprovalRequiredError
		if errors.As(err, &approvalRequired) && e.approvals != nil {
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
		var questionRequired *agent.QuestionRequiredError
		if errors.As(err, &questionRequired) && e.approvals != nil {
			encoded, encodeErr := json.Marshal(questionRequired.State)
			if encodeErr != nil {
				return domain.RunOutput{}, domain.NewCodedError(domain.ErrorApprovalCheckpointInvalid, encodeErr)
			}
			if _, suspendErr := e.approvals.SuspendQuestion(context.WithoutCancel(ctx), run.ID,
				agent.ResumeStateVersion, questionRequired.State.Iteration, questionRequired.Digest,
				encoded, questionRequired.Questions); suspendErr != nil {
				return domain.RunOutput{}, domain.NewCodedError(domain.ErrorEventPersistence, suspendErr)
			}
			return domain.RunOutput{Suspended: true}, nil
		}
		return domain.RunOutput{}, err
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
		// Persist the complete generated transcript so parent resume preserves the
		// provider protocol: assistant tool_call immediately followed by tool result.
		persistCtx := context.WithoutCancel(ctx)
		tx, txErr := e.db.BeginTx(persistCtx, nil)
		if txErr != nil {
			return domain.RunOutput{}, domain.NewCodedError(domain.ErrorEventPersistence, txErr)
		}
		if _, _, appendErr := store.AppendRunMessagesTx(persistCtx, tx, run.ID,
			run.CommitFormatVersion, outputMessages, time.Now().UTC()); appendErr != nil {
			_ = tx.Rollback()
			return domain.RunOutput{}, domain.NewCodedError(domain.ErrorEventPersistence, appendErr)
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return domain.RunOutput{}, domain.NewCodedError(domain.ErrorEventPersistence, commitErr)
		}
		e.enqueueQueuedChildren(persistCtx, run.ID)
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
	// A delegated child runs in the same workspace as its parent: the trust
	// decision was already made and frozen when the parent resolved its config,
	// so there is nothing to branch on here.
	wManager, err := workspace.NewManager(canonicalRoot, ioDir, "", workspace.SandboxMode(e.sandbox))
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
	// definition, the Hero's preload Skill bodies, and the explicit task Skill
	// bodies frozen on its delegation item. Preloads are inlined data on purpose:
	// a child has no /skills mount, so a Skill it cannot read is still a Skill it
	// must be able to follow.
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
			return domain.RunOutput{}, fmt.Errorf("load child task skills: %w", taskSkillsErr)
		}
		childSegments, childSegmentsErr := e.delegatedChildSegments(resolved.Effective.Hero,
			resolved.SystemPrompt.AgentPrompt, taskSkills, fmt.Sprintf("task:%s", run.ID))
		if childSegmentsErr != nil {
			return domain.RunOutput{}, childSegmentsErr
		}
		systemPrompt, systemPromptSections = systemprompt.Compose(childSegments)
		// A child has no /skills mount, so its catalog state is deliberately empty
		// rather than "disabled": there is no catalog decision to record.
		if freezeErr := e.runs.FreezeSystemPromptComposition(ctx, run.ID, store.PromptCompositionInput{
			Prompt: systemPrompt, Sections: systemPromptSections,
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
}

// rewriteDelegationArguments replaces only the task-list key the model used
// ("tasks", or the legacy "delegations" for replayed calls) with the
// system-resolved specs, leaving every other argument key byte-intact.
//
// Re-marshaling a narrow {tasks, delegations} struct instead used to
// (a) inject `"delegations": null`, which the delegate_tasks schema rejects via
// additionalProperties:false and which failed the whole Run as
// tool_policy_failed, and (b) silently drop executionMode/autoResume, disabling
// background delegation. Rewriting the raw object fixes both.
func rewriteDelegationArguments(arguments json.RawMessage, listKey string, specs []domain.TaskSpec) (json.RawMessage, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &raw); err != nil {
		return nil, err
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(raw[listKey], &items); err != nil {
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
		if listKey == "delegations" {
			items[index]["heroHandle"] = quote(spec.Hero)
			items[index]["assignment"] = quote(spec.Goal)
			delete(items[index], "hero")
			delete(items[index], "goal")
		} else {
			items[index]["hero"] = quote(spec.Hero)
			items[index]["goal"] = quote(spec.Goal)
			delete(items[index], "heroHandle")
			delete(items[index], "assignment")
		}
		items[index]["heroVersionId"] = quote(spec.HeroVersionID)
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	raw[listKey] = encoded
	other := "delegations"
	if listKey == "delegations" {
		other = "tasks"
	}
	delete(raw, other)
	return json.Marshal(raw)
}

// delegationAdmissionHook is the per-exec chain-listener form of
// delegationAdmissionToolPolicy.BeforeToolBatch (design 一 Stage 1/2). It runs
// after the builtin listeners and upgrades/denies delegation tool calls.
func delegationAdmissionHook(delegations *store.DelegationRepo, sessionID string, knownSkills map[string]bool) agent.PreToolHook {
	return func(ctx context.Context, exec *agent.ToolExecution, next func(*agent.ToolExecution) (agent.PreToolDecision, error)) (agent.PreToolDecision, error) {
		d, err := next(exec)
		if err != nil {
			return d, err
		}
		if !domain.IsDelegationToolName(exec.Effective.Name) || d.Action == agent.ToolTerminateBatch {
			return d, nil
		}
		var input struct {
			Tasks       []domain.TaskSpec `json:"tasks"`
			Delegations []domain.TaskSpec `json:"delegations"` // legacy replay compat
		}
		effectiveArguments := exec.Effective.Arguments
		if len(d.Arguments) > 0 {
			effectiveArguments = d.Arguments
		}
		if json.Unmarshal(effectiveArguments, &input) != nil {
			return d, nil // Registry schema validation reports malformed arguments.
		}
		listKey := "tasks"
		specs := input.Tasks
		if len(specs) == 0 {
			listKey = "delegations"
			specs = input.Delegations
		}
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
			spec.Normalize()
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
			snapshot, resolveErr := delegations.ResolveHeroForDelegation(ctx, sessionID, spec.Hero)
			if errors.Is(resolveErr, store.ErrDelegationHeroUnavailable) {
				denial = fmt.Sprintf("Hero %q is unavailable in this project", spec.Hero)
				break
			}
			if resolveErr != nil {
				return agent.PreToolDecision{}, resolveErr
			}
			if !snapshot.DelegationEnabled || snapshot.Definition.DelegationPolicy.Admission == domain.DelegationDenied {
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
		encodedArguments, err := rewriteDelegationArguments(effectiveArguments, listKey, specs)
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
			Tasks       []domain.TaskSpec `json:"tasks"`
			Delegations []domain.TaskSpec `json:"delegations"` // legacy replay compat
		}
		effectiveArguments := call.Arguments
		if len(decisions[index].Arguments) > 0 {
			effectiveArguments = decisions[index].Arguments
		}
		if json.Unmarshal(effectiveArguments, &input) != nil {
			continue // Registry schema validation reports malformed arguments.
		}
		listKey := "tasks"
		specs := input.Tasks
		if len(specs) == 0 {
			listKey = "delegations"
			specs = input.Delegations
		}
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
			spec.Normalize()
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
			snapshot, resolveErr := p.Delegations.ResolveHeroForDelegation(ctx, p.SessionID, spec.Hero)
			if errors.Is(resolveErr, store.ErrDelegationHeroUnavailable) {
				denial = fmt.Sprintf("Hero %q is unavailable in this project", spec.Hero)
				break
			}
			if resolveErr != nil {
				return nil, resolveErr
			}
			if !snapshot.DelegationEnabled || snapshot.Definition.DelegationPolicy.Admission == domain.DelegationDenied {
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
		encodedArguments, err := rewriteDelegationArguments(effectiveArguments, listKey, specs)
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
	availableSkills := make(map[string]struct{})
	for _, skill := range skills.Discover(p.skillsDir, p.builtinDir) {
		availableSkills[skill.Manifest.ID] = struct{}{}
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
	for _, spec := range specs {
		spec.Normalize()
		for _, rawSkillID := range spec.Skills {
			skillID := strings.TrimSpace(rawSkillID)
			if skillID == "" {
				return nil, fmt.Errorf("task %q has an empty skill id", spec.Name)
			}
			if _, ok := availableSkills[skillID]; !ok {
				return nil, fmt.Errorf("task %q references unavailable skill %q", spec.Name, skillID)
			}
		}
		snapshot, err := delegations.ResolveHeroForDelegation(ctx, sessionID, spec.Hero)
		if err != nil {
			return nil, fmt.Errorf("resolve hero %q: %w", spec.Hero, err)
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
		items[i] = store.CreateDelegationItemInput{
			Name:           r.spec.Name,
			HeroVersionID:  r.snapshot.VersionID,
			AssignmentJSON: json.RawMessage(fmt.Sprintf(`{"task":%q}`, r.spec.Goal)),
			OutputContract: outputContract,
			Budget:         r.spec.Budget,
			Skills:         append([]string(nil), r.spec.Skills...),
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
			fmt.Errorf("workspace config changed since trust was granted; re-approve the workspace to run its hooks and tool policy patch"))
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
	taskSkills domain.FrozenSkillRefs, taskSource string) ([]systemprompt.Segment, error) {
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
	segments := make([]systemprompt.Segment, 0, 4+len(taskSegments)+len(heroSegments))
	segments = append(segments, agent.HeroSystemPromptSegments(*hero, agentPrompt)...)
	segments = append(segments, heroSegments...)
	segments = append(segments, taskSegments...)
	return segments, nil
}
