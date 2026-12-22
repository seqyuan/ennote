package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/api"
	"github.com/seqyuan/ennote/ennoworker/internal/artifacts"
	"github.com/seqyuan/ennote/ennoworker/internal/compaction"
	"github.com/seqyuan/ennote/ennoworker/internal/config"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/events"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/goaleval"
	"github.com/seqyuan/ennote/ennoworker/internal/graphbuilder"
	"github.com/seqyuan/ennote/ennoworker/internal/graphrun"
	"github.com/seqyuan/ennote/ennoworker/internal/herobuilder"
	"github.com/seqyuan/ennote/ennoworker/internal/hooks"
	"github.com/seqyuan/ennote/ennoworker/internal/keyring"
	"github.com/seqyuan/ennote/ennoworker/internal/llm"
	"github.com/seqyuan/ennote/ennoworker/internal/mcpclient"
	"github.com/seqyuan/ennote/ennoworker/internal/packinstall"
	"github.com/seqyuan/ennote/ennoworker/internal/projection"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/prompts"
	"github.com/seqyuan/ennote/ennoworker/internal/providerdoctor"
	"github.com/seqyuan/ennote/ennoworker/internal/runs"
	"github.com/seqyuan/ennote/ennoworker/internal/runtimeinfo"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/skills"
	"github.com/seqyuan/ennote/ennoworker/internal/skillsmgmt"
	"github.com/seqyuan/ennote/ennoworker/internal/spill"
	"github.com/seqyuan/ennote/ennoworker/internal/storage"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
)

func run() error {
	// The supervisor (ennogate) forwards this process's stderr through a pipe of
	// its own. If the supervisor dies, the pipe's read end closes and the next
	// routine log write would raise SIGPIPE, which by default kills the Worker
	// and every in-flight Run with it. Disarm the signal before the first log
	// line: routine logs keep going to stderr, and a write to the now-broken
	// supervisor pipe yields EPIPE (a discarded write error) instead of
	// terminating the process.
	ignoreSIGPIPE()
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if cfg.BootstrapToken == "" {
		return fmt.Errorf("ENNOTE_BOOTSTRAP_TOKEN is required")
	}
	level, err := config.ParseLogLevel(cfg.LogLevel)
	if err != nil {
		return err
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	if cfg.SandboxMode == string(workspace.SandboxNone) {
		slog.Warn("sandbox disabled (ENNOTE_SANDBOX=none): commands run directly on the host and can read host files; enable bubblewrap for real isolation")
	}

	var projections *projection.Stores
	var coordinationDB *sql.DB
	layout, err := storage.Bootstrap(cfg.HomeDir, func(layout storage.Layout) error {
		var openErr error
		projections, openErr = projection.Open(layout.CatalogDB, layout.UsageDB)
		if openErr != nil {
			return openErr
		}
		// coordination.db is authoritative, not a rebuildable projection: a
		// migration failure here is fatal rather than a quarantine-and-rebuild.
		coordinationDB, openErr = store.OpenCoordination(layout.CoordinationDB)
		return openErr
	})
	if err != nil {
		if projections != nil {
			_ = projections.Close()
		}
		if coordinationDB != nil {
			_ = coordinationDB.Close()
		}
		return fmt.Errorf("bootstrap V2 storage: %w", err)
	}
	defer projections.Close()
	if coordinationDB != nil {
		defer coordinationDB.Close()
	}

	projectFiles := &projectstore.Store{Root: layout.Projects}
	projects := &store.ProjectRepo{Files: projectFiles}
	sessionManager := sessionstore.NewManager(layout.Projects, projectFiles)
	defer sessionManager.Close()
	modelFiles := fileconfig.NewModelStore(layout.Models, layout.ProviderAuth, layout.Settings)
	// Hot reload: external edits to the models catalog and settings re-load the
	// in-memory snapshot on a debounce. A watch that cannot be established is a
	// no-op (reads already re-read on every access).
	stopModelWatch := modelFiles.StartWatch()
	stopSettingsWatch := modelFiles.Settings.StartWatch()
	defer func() {
		stopModelWatch()
		stopSettingsWatch()
	}()
	providers := &store.ProviderRepo{Files: modelFiles}
	models := &store.ModelRepo{Files: modelFiles}
	policyFiles := &fileconfig.PolicyStore{Path: layout.Policies}
	policies := &store.PolicyRepo{Files: policyFiles}
	sessions := &store.SessionRepo{Files: sessionManager, Models: models}
	mcpProfiles := &store.MCPProfileRepo{FilePath: layout.MCP}
	mcpBindings := &store.MCPBindingRepo{Projects: projectFiles}
	mcpCatalogs := &store.MCPCatalogRepo{CacheDir: filepath.Join(layout.Cache, "mcp")}
	mcpServer := &api.MCPServer{Profiles: mcpProfiles, Bindings: mcpBindings, Catalogs: mcpCatalogs,
		Runs: &store.MCPRunRepo{}, Bundled: mcpclient.NewBundledRegistry(), Logger: slog.Default(),
		ResolveSecret: func(ref string) (string, error) {
			secret, err := (llm.CredentialResolver{Keyring: keyring.SecretService{}}).Resolve(ref)
			if err != nil {
				return "", err
			}
			return secret.Reveal(), nil
		}}

	rebuilder := &projection.Rebuilder{Stores: projections, Projects: projectFiles, Sessions: sessionManager}
	if err := rebuilder.Rebuild(context.Background()); err != nil {
		return fmt.Errorf("rebuild global projections: %w", err)
	}
	// Spent outbox rows and their dedup ledger entries only grew. Collect the ones
	// that can no longer replay; a crash-leftover un-projected row keeps its ledger
	// entry so its replay stays idempotent. Best effort, like the other startup passes.
	if collected, gcErr := rebuilder.CollectSpentProjectionEvents(context.Background(), time.Now(),
		projection.SpentProjectionGrace); gcErr != nil {
		slog.Warn("collect spent projection events", "error", gcErr)
	} else if collected > 0 {
		slog.Info("collected spent projection events", "rows", collected)
	}
	projector := &projection.Projector{Stores: projections, Sessions: sessionManager}

	trustStore, err := workspace.NewTrustStore(cfg.HomeDir)
	if err != nil {
		return fmt.Errorf("init trust store: %w", err)
	}
	hub := events.NewHub()
	globalSources := &globalsource.Store{HomeDir: cfg.HomeDir}
	// The same live ID -> content digest catalog pins both Flow task Skills
	// (graphrun) and Hero preload Skills (RunRepo config freeze). It is resolved
	// at each freeze, never at startup, so a Skill created or edited through
	// Ennote (or on disk) is usable without restarting the Worker.
	skillCatalog := func() map[string]string {
		return skills.DigestCatalog(cfg.SkillsDir, cfg.BuiltinSkillsDir)
	}
	// The pack installer writes the same file-native stores the Graph, Hero, and
	// Skill surfaces read, so it shares their roots instead of keeping a second
	// installed copy. A crash mid-install leaves only packs/staging/<txid>,
	// which is garbage once this process is the only writer.
	packInstaller := &packinstall.Service{
		HomeDir: cfg.HomeDir, Sources: globalSources, Models: models,
		SkillsRoot: cfg.SkillsDir, Sessions: sessionManager,
		Policies: policyFiles, Projects: projectFiles,
	}
	if err := packInstaller.GCStaging(); err != nil {
		return fmt.Errorf("collect Agent Pack staging directories: %w", err)
	}
	runTemplate := &store.RunRepo{Publisher: hub, Providers: providers, Models: models, Policies: policyFiles,
		HeroSources: globalSources, SkillCatalog: skillCatalog}
	routedRuns := &store.RoutedRunRepo{Sessions: sessionManager, Template: runTemplate}

	executorRouter := &sessionExecutorRouter{sessions: sessionManager}
	executorRouter.build = func(db *sql.DB, sessionPath string) (*agentExecutor, error) {
		runRepo := *runTemplate
		runRepo.DB = db
		eventWriter := events.NewWriter(&store.EventRepo{DB: db}, hub)
		callRepo := &store.CallRepo{DB: db, Publisher: hub}
		compactionRepo := &store.CompactionRepo{DB: db, Publisher: hub, Policies: policyFiles}
		runCompactionRepo := &store.RunCompactionRepo{DB: db, Publisher: hub}
		approvalRepo := &store.ApprovalRepo{DB: db, Publisher: hub}
		artifactService := &artifacts.Service{DB: db, Root: filepath.Join(sessionPath, "artifacts")}
		if err := artifactService.Reconcile(context.Background()); err != nil {
			return nil, fmt.Errorf("reconcile Session artifacts: %w", err)
		}
		sessionMCP := *mcpServer
		sessionMCP.Runs = &store.MCPRunRepo{DB: db}
		executor := &agentExecutor{
			db: db, writer: eventWriter, hub: hub, homeDir: cfg.HomeDir, sessionPath: sessionPath, MCP: &sessionMCP,
			trustStore: trustStore, outboxStore: &hooks.OutboxStore{DB: db}, runs: &runRepo,
			calls: callRepo, projects: projects, sessionDB: &store.SessionRepo{DB: db},
			msgRepo: &store.MessageRepo{DB: db}, skillRepo: &store.SkillSnapshotRepo{DB: db},
			skillsDir: cfg.SkillsDir, builtinDir: cfg.BuiltinSkillsDir,
			sandbox: cfg.SandboxMode, artifacts: artifactService, approvals: approvalRepo,
			standingApprovals: &store.StandingApprovalRepo{DB: db},
		}
		executor.compaction = &compaction.Service{
			Repo: compactionRepo, RunRepo: runCompactionRepo, Calls: callRepo,
			Messages: executor.msgRepo, Events: eventWriter, Providers: executor.resolveRuntimeProvider,
		}
		return executor, nil
	}

	coordinator := runs.NewCoordinator(routedRuns, executorRouter, cfg.MaxConcurrentRuns)
	executorRouter.onChild = func(_ context.Context, ids []string) {
		for _, id := range ids {
			// Children materialized by a delegate_heroes call are batch work.
			if err := coordinator.EnqueueWithClass(context.Background(), id, domain.RunClassBatch); err != nil {
				slog.Warn("enqueue child run failed", "runID", id, "error", err)
			}
		}
	}
	goalEval := &goaleval.Service{
		Coordination: store.NewCoordinationRepo(coordinationDB),
		Assembler:    &goaleval.SessionAssembler{Sessions: sessionManager},
		Runtime:      goaleval.ConfigRuntimeResolver{},
		Providers: func(runtime domain.ModelRuntimeSnapshot) (llm.Provider, error) {
			if strings.TrimSpace(runtime.APIKey) == "" {
				return nil, fmt.Errorf("management-plane provider %s has no API key configured", runtime.ProviderProfileID)
			}
			return llm.NewProviderForAPI(runtime.Protocol(), llm.ProviderConfig{
				BaseURL: runtime.BaseURL, APIKey: llm.NewSecret(runtime.APIKey),
				Model: runtime.APIModel, MaxTokens: runtime.MaxOutputTokens,
			})
		},
	}
	coordinator.SetRunSettledHook(func(ctx context.Context, run *domain.AgentRun) error {
		db, err := sessionManager.OpenSession(ctx, run.SessionID)
		if err != nil {
			return err
		}
		if _, err := projector.DrainSession(ctx, run.SessionID, 100); err != nil {
			slog.Warn("project Session changes", "sessionID", run.SessionID, "error", err)
		}
		// The goal evaluator shadow slice is best-effort: a judgment failure is
		// logged and recorded as a fail-closed last_eval, never propagated to fail
		// the Run settle or the auto-resume tick that shares this hook.
		if evalErr := goalEval.EvaluateSettled(ctx, run); evalErr != nil {
			slog.Warn("goal evaluator shadow slice", "sessionID", run.SessionID, "error", evalErr)
		}
		return tickSessionAutoResume(ctx, db, coordinator, run.SessionID)
	})
	graphRuns := &graphrun.Service{
		Sources: globalSources, Models: models, Sessions: sessionManager,
		SkillCatalog: skillCatalog, Projects: projectFiles,
		OnRunStarted: func(_ context.Context, db *sql.DB, sessionPath, runID string) error {
			startFlowOrchestrator(db, runID, hub, coordinator, globalSources, models, policyFiles,
				sessionManager, projectFiles, cfg.HomeDir, cfg.SandboxMode)
			return nil
		},
	}
	// Worktrees outlive their run when the exit reconciliation never ran again
	// (plan §15 known limitation). Collect before recovery resumes any run, so
	// the pass cannot interleave its git worktree prune/remove with a resumed
	// orchestrator provisioning into the same canonical repository. A run that
	// recovery would have settled is collected on the next start instead. Best
	// effort: a failed pass reports instead of blocking startup.
	if collected, gcErr := gcStaleWorktrees(context.Background(), sessionRunStates{sessionManager},
		sessionManager, projectFiles, cfg.HomeDir, time.Now(), staleWorktreeGrace); gcErr != nil {
		slog.Warn("collect stale worktrees", "error", gcErr)
	} else if collected.Removed > 0 || collected.Branches > 0 || collected.Failed > 0 || collected.Kept > 0 {
		slog.Info("collected stale worktrees", "summary", collected.describe())
	}

	// Durable run events are the replay substrate, not the canonical record. Collect
	// the events of terminal, non-newest runs quiet for the retention window before
	// recovery resumes anything, so the pass cannot interleave with an orchestrator
	// appending to the same session. Best effort: a failed pass reports (and deletes
	// nothing) instead of blocking startup.
	if collected, gcErr := gcRunEvents(context.Background(), sessionManager, projectFiles,
		time.Now(), runEventRetentionWindow); gcErr != nil {
		slog.Warn("collect retained run events", "error", gcErr)
	} else if collected.RunsCollected > 0 || collected.RunsKept > 0 {
		slog.Info("collected retained run events", "summary", collected.describe())
	}

	if err := recoverV2Sessions(context.Background(), sessionManager, runTemplate, coordinator, graphRuns,
		globalSources, models, policyFiles); err != nil {
		return err
	}

	// Spill files hold full tool output for the Run that produced it; nothing
	// reads them once that Run is over. Reclaim on startup so a long-lived
	// install does not grow the home directory forever, and never block startup
	// on it: the pass is best effort and reports instead of failing.
	if reclaimed, spillErr := spill.NewLocal(filepath.Join(cfg.HomeDir, "spill")).Reclaim(
		context.Background(), spill.ReclaimOptions{MaxAge: spill.DefaultMaxAge, MaxBytes: spill.DefaultMaxBytes},
	); spillErr != nil {
		slog.Warn("reclaim spill files", "error", spillErr)
	} else if reclaimed.Removed > 0 || reclaimed.Failed > 0 {
		slog.Info("reclaimed spill files", "files", reclaimed.Removed,
			"bytes", reclaimed.RemovedBytes, "failed", reclaimed.Failed)
	}

	builtins, err := prompts.LoadBuiltins()
	if err != nil {
		return fmt.Errorf("load builtin prompts: %w", err)
	}
	globalPrompts, err := prompts.OpenGlobalStore(cfg.HomeDir)
	if err != nil {
		return fmt.Errorf("open global prompt store: %w", err)
	}
	promptService := &prompts.Service{
		HomeDir: cfg.HomeDir, Projects: projects, TrustStore: trustStore,
		Builtins: builtins, GlobalStore: globalPrompts,
	}
	settings, err := modelFiles.Settings.Read()
	if err != nil {
		return fmt.Errorf("read settings: %w", err)
	}
	additionalRoots := make([]skillsmgmt.Root, 0, len(settings.SkillRoots))
	for index, path := range settings.SkillRoots {
		additionalRoots = append(additionalRoots, skillsmgmt.Root{Name: filepath.Base(path), Path: path, Priority: (index + 1) * 10})
	}
	userHome, _ := os.UserHomeDir()
	builderCompleter := graphbuilder.CompleteFunc(func(ctx context.Context, modelID, systemPrompt, userPrompt string) (string, error) {
		model, err := models.FindByID(ctx, modelID)
		if err != nil || model == nil {
			return "", fmt.Errorf("resolve Graph Builder model: %w", err)
		}
		providerProfile, err := providers.FindByID(ctx, model.ProviderID)
		if err != nil || providerProfile == nil {
			return "", fmt.Errorf("resolve Graph Builder provider: %w", err)
		}
		provider, err := llm.NewProviderForAPI(providerProfile.API, llm.ProviderConfig{
			BaseURL: providerProfile.BaseURL, APIKey: llm.NewSecret(providerProfile.APIKey),
			Model: model.ModelName, MaxTokens: model.MaxOutputTokens,
		})
		if err != nil {
			return "", err
		}
		completion, err := provider.Stream(ctx, domain.CompletionRequest{
			Model: model.ModelName,
			Messages: []domain.ChatMessage{
				{Role: domain.RoleSystem, Content: []domain.ContentBlock{{Kind: domain.ContentText, Text: systemPrompt}}},
				{Role: domain.RoleUser, Content: []domain.ContentBlock{{Kind: domain.ContentText, Text: userPrompt}}},
			},
		}, llm.NopSink{})
		if err != nil {
			return "", err
		}
		var output strings.Builder
		for _, block := range completion.Content {
			if block.Kind == domain.ContentText {
				output.WriteString(block.Text)
			}
		}
		return output.String(), nil
	})
	instanceID, err := runtimeinfo.NewInstanceID()
	if err != nil {
		return err
	}
	doctor := &providerdoctor.Service{Providers: providers, Models: models, Timeout: 15 * time.Second}
	checkAllowlist, checkUnrestricted, allowlistErr := store.CheckAllowlistFromPolicy(policyFiles)
	if allowlistErr != nil {
		slog.Warn("resolve check allowlist failed; check tasks will stay blocked", "error", allowlistErr)
	}
	packInstaller.CheckAllowlist = checkAllowlist
	packInstaller.CheckAllowlistAllowsAll = checkUnrestricted

	// The Builder reports what publish will say, so it asks for the same validator
	// publish builds (see api/graph_sources.go publishGlobalGraph). It is a
	// factory because the validator is scoped to one Graph. The report never gates
	// Apply; a nil factory or a down model catalog only marks it unavailable.
	builderValidators := graphbuilder.ValidatorFactory(func(graphID string) *agentflow.Validator {
		if models == nil {
			return nil
		}
		return store.NewFlowValidator(store.FlowPublishOptions{
			FlowID:                  graphID,
			Sources:                 globalSources,
			Models:                  models,
			SkillCatalog:            skillCatalog,
			CheckAllowlist:          checkAllowlist,
			CheckAllowlistAllowsAll: checkUnrestricted,
		})
	})

	// The Hero Builder reuses the Graph Builder's local completer (same Complete
	// signature) and resolves the generating model's portable ref so the draft's
	// model is the author's, not the model's invention. PublishReport is wired
	// after the server exists because it is a Server method.
	heroBuilder := &herobuilder.Service{
		Sources:   globalSources,
		Completer: builderCompleter,
		ResolveRef: func(ctx context.Context, modelProfileID string) (string, error) {
			model, err := models.FindByID(ctx, modelProfileID)
			if err != nil || model == nil {
				return "", fmt.Errorf("resolve Hero Builder model: %w", err)
			}
			return model.ProviderID + "/" + model.ModelName, nil
		},
	}

	server := &api.Server{
		CatalogDB: projections.Catalog, UsageDB: projections.Usage, Coordination: coordinationDB, SessionStores: sessionManager,
		Token: cfg.BootstrapToken, Sandbox: cfg.SandboxMode,
		Projects: projects, Providers: providers, Models: models, Policies: policies,
		Artifacts: &artifacts.Service{}, Sessions: sessions,
		Branches: &store.BranchRepo{}, Messages: &store.MessageRepo{}, Compactions: &store.CompactionRepo{Publisher: hub, Policies: policyFiles},
		Approvals: &store.ApprovalRepo{Publisher: hub}, StandingApprovals: &store.StandingApprovalRepo{},
		Delegations:         &store.DelegationRepo{HeroSources: globalSources, Models: models, Policies: policyFiles},
		DelegationApprovals: &store.DelegationApprovalRepo{Policies: policyFiles},
		Attention:           &store.AttentionRepo{},
		Runs:                runTemplate, Queue: &store.QueueRepo{}, Events: &store.EventRepo{},
		Hub: hub, Control: api.CoordinatorController{Coordinator: coordinator}, Projection: projector, InstanceID: instanceID,
		PromptGate: executorRouter, Prompts: promptService, Doctor: doctor, MCP: mcpServer,
		Skills: &skillsmgmt.Service{
			UserRoot: cfg.SkillsDir, BuiltinRoot: cfg.BuiltinSkillsDir,
			HomeDir: userHome, AdditionalRoots: additionalRoots,
		},
		SkillRoots: &store.SkillRootRepo{Settings: modelFiles.Settings},
		Trust:      trustStore, GlobalSources: globalSources,
		GraphBuilder:   &graphbuilder.Service{Sources: globalSources, Completer: builderCompleter, ValidatorFactory: builderValidators},
		HeroBuilder:    heroBuilder,
		Packs:          packInstaller,
		HostRoots:      cfg.HostRoots,
		RuntimeHome:    cfg.HomeDir,
		GraphRuns:      graphRuns,
		SkillCatalog:   skillCatalog,
		CheckRunner:    &store.CheckTaskRunner{PolicyResolver: store.FlowCheckPolicyResolver(policyFiles)},
		CheckAllowlist: checkAllowlist, CheckAllowlistAllowsAll: checkUnrestricted,
		GraphRunResume: func(_ context.Context, db *sql.DB, sessionID, runID string) error {
			startFlowOrchestrator(db, runID, hub, coordinator, globalSources, models, policyFiles,
				sessionManager, projectFiles, cfg.HomeDir, cfg.SandboxMode)
			return nil
		},
		GraphRunFork:        graphRuns.Fork,
		GraphRunForkPreview: graphRuns.ForkPreview,
	}
	heroBuilder.PublishReport = server.HeroBuilderPublishReport

	listener, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.ListenAddr, err)
	}
	httpServer := &http.Server{
		Handler: server.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 0, IdleTimeout: 90 * time.Second,
	}
	serverErrors := make(chan error, 1)
	go func() { serverErrors <- httpServer.Serve(listener) }()
	slog.Info("ennoworker ready", "address", listener.Addr().String(), "sandbox", cfg.SandboxMode, "storageLayout", storage.LayoutVersion)

	if err := runtimeinfo.WriteAtomic(layout.WorkerState, runtimeinfo.WorkerState{
		Version: runtimeinfo.StateVersion, URL: fmt.Sprintf("http://%s", listener.Addr().String()),
		PID: os.Getpid(), InstanceID: instanceID, BootstrapToken: cfg.BootstrapToken,
		StartedAt: time.Now().UTC(),
	}); err != nil {
		_ = httpServer.Close()
		return fmt.Errorf("write worker runtime state: %w", err)
	}
	defer func() {
		if err := runtimeinfo.RemoveIfOwner(layout.WorkerState, os.Getpid(), instanceID); err != nil {
			slog.Warn("remove worker runtime state", "error", err)
		}
	}()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	select {
	case received := <-signals:
		slog.Info("ennoworker shutting down", "signal", received.String())
	case err := <-serverErrors:
		return err
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	shutdownErr := httpServer.Shutdown(shutdownCtx)
	skillsmgmt.CleanupNpxScratchHome()
	return shutdownErr
}

func recoverV2Sessions(ctx context.Context, sessions *sessionstore.Manager, template *store.RunRepo,
	coordinator *runs.Coordinator, graphRuns *graphrun.Service, sources *globalsource.Store,
	models *store.ModelRepo, policyFiles *fileconfig.PolicyStore) error {
	ids, err := sessions.AllSessionIDs()
	if err != nil {
		return err
	}
	for _, sessionID := range ids {
		db, err := sessions.OpenSession(ctx, sessionID)
		if err != nil {
			return err
		}
		if graphRuns != nil {
			if err := graphRuns.RecoverSession(ctx, sessionID); err != nil {
				return fmt.Errorf("recover Session %s flow runs: %w", sessionID, err)
			}
		}
		runRepo := *template
		runRepo.DB = db
		queued, err := runRepo.RecoverActive(ctx)
		if err != nil {
			return fmt.Errorf("recover Session %s runs: %w", sessionID, err)
		}
		delegations := &store.DelegationRepo{DB: db, HeroSources: sources, Models: models, Policies: policyFiles}
		if _, err := delegations.ReapOrphans(ctx); err != nil {
			return err
		}
		if _, err := delegations.RecoverDelegation(ctx); err != nil {
			return err
		}
		if _, err := delegations.RebuildMissingCompletions(ctx, 100); err != nil {
			return err
		}
		if _, err := delegations.RebuildMissingDeliveryEvents(ctx, 100); err != nil {
			return err
		}
		if _, err := (&store.AttentionRepo{DB: db}).RebuildAttention(ctx, 100); err != nil {
			return err
		}
		ready, err := delegations.ReadyChildrenForEnqueue(ctx, queued)
		if err != nil {
			return err
		}
		for _, runID := range ready {
			// Classify each recovered Run by its own persisted facts. A Run stays
			// `queued` while its goroutine is parked on the semaphore, so this list
			// holds the person's own queued turn as well as delegated children:
			// labelling them all batch re-throttles a turn that was interactive
			// before the restart.
			recovered, err := runRepo.Get(ctx, runID)
			if err != nil {
				return fmt.Errorf("recover Session %s run %s: %w", sessionID, runID, err)
			}
			class := runs.ClassifyRun(recovered.RunKind, recovered.ParentRunID)
			if err := coordinator.EnqueueWithClass(context.Background(), runID, class); err != nil {
				return err
			}
		}
	}
	return nil
}

// startFlowOrchestrator wires a per-Session agentflow.Orchestrator for one
// frozen Graph Run and resumes it. The flow store resolves the frozen
// execution plan from the owning Session database; child Runs materialize
// from frozen delegation hero meta and are enqueued through the coordinator.
// Recovery is idempotent: terminal runs are skipped and crashed nodes are
// reconciled from child Run terminal facts.
func startFlowOrchestrator(db *sql.DB, runID string,
	hub *events.Hub, coordinator *runs.Coordinator, sources *globalsource.Store,
	models *store.ModelRepo, policyFiles *fileconfig.PolicyStore,
	sessions *sessionstore.Manager, projectFiles *projectstore.Store,
	homeDir, sandbox string) {
	// The orchestrator goroutine must outlive the HTTP request that created
	// the run: it runs on the Worker lifetime context, never the request
	// context (which is cancelled when the handler returns).
	ctx := context.Background()
	eventWriter := events.NewWriter(&store.EventRepo{DB: db}, hub)
	checkRunner := &store.CheckTaskRunner{
		DB: db, PolicyResolver: store.FlowCheckPolicyResolver(policyFiles),
		MaxOutputBytes: 32 << 10, DefaultTimeoutSeconds: 120,
		ManagerBuilder: func(ctx context.Context, sessionID string) (*workspace.Manager, error) {
			return flowWorkspaceManager(ctx, sessions, projectFiles, homeDir, sandbox, "checks", sessionID, nil)
		},
	}
	orchestrator := &agentflow.Orchestrator{
		Store: &store.OrchestratorStore{Runs: &store.AgentFlowRunRepo{DB: db}},
		Children: &store.OrchestratorChildren{
			DB: db, Delegations: &store.DelegationRepo{DB: db, HeroSources: sources, Models: models, Policies: policyFiles},
			Policies: policyFiles,
			// The flow's own cancel must reach the in-process execution, not just the
			// row: the coordinator is what stops an executing child Run, and the
			// orchestrator's timeout path re-reads the child's status afterwards.
			CancelExecution: func(ctx context.Context, childRunID string) error {
				return coordinator.Cancel(ctx, childRunID)
			},
		},
		Events:  &store.FlowEventSink{Writer: eventWriter},
		Checker: checkRunner,
		// Acceptance evidence resolves through the same per-Session workspace
		// jail the check runner uses, so one jail rule decides both what a check
		// task may execute against and what a verdict may read. An isolated
		// writer's evidence reads its worktree: the files it produced are there,
		// not yet in the canonical workspace the settlement merge lands them in.
		AcceptanceEvidence: func(ctx context.Context, sessionID string, worktree *domain.FlowWorktree) (agentflow.AcceptanceEvidence, error) {
			manager, err := flowWorkspaceManager(ctx, sessions, projectFiles, homeDir, sandbox, "acceptance", sessionID, worktree)
			if err != nil {
				return nil, err
			}
			return workspace.NewAcceptanceEvidence(manager.Jail), nil
		},
		// ArtifactPresent confirms a published artifact against the Session
		// database the Run lives in. The digest the child recorded must equal the
		// stored one: an id alone would accept a rewritten or replaced artifact,
		// and the leaf exists to prove the frozen bytes are still retrievable.
		ArtifactPresent: func(ctx context.Context, artifactID, sha256 string) (bool, error) {
			return artifactPresent(ctx, db, artifactID, sha256)
		},
		// ChildExecutions reads the child Run's own tool_calls rows from the same
		// Session database. A query failure is an error (the leaf stays unverified),
		// never an empty list: "could not read" must not become "ran nothing".
		ChildExecutions: func(ctx context.Context, childRunID string) ([]domain.ToolExecution, error) {
			return (&store.CallRepo{DB: db}).ListToolExecutions(ctx, childRunID)
		},
		Enqueue: func(ctx context.Context, childRunID string, class domain.RunClass) error {
			return coordinator.EnqueueWithClass(ctx, childRunID, class)
		},
		// Isolation provisioning resolves the same session→project→canonical
		// workspace chain the check runner uses; nil falls back to the shared
		// canonical root (non-git / degraded sandbox), an error fails the task.
		ProvisionWorktree: flowWorktreeProvisioner(sessions, projectFiles, homeDir, sandbox),
		// Settlement merges a succeeded writer's branch into the canonical HEAD
		// (D9-a) and removes its worktree; failure/cancel discards without merging.
		// The run-exit reconciliation prunes whatever no node fact claims.
		SettleWorktree:     flowWorktreeSettler(sessions, projectFiles),
		ReconcileWorktrees: flowWorktreeReconciler(sessions, projectFiles),
		// An infrastructure hold projects an Attention item so a delayed task is
		// visible (auth_required is actionable: the user must fix a credential).
		// The item is keyed by run + task and resolved when the node settles terminal.
		RaiseAttention: func(ctx context.Context, projectID, sessionID, runID, taskHandle, kind, reason string, requiresAction bool) error {
			return (&store.AttentionRepo{DB: db}).ProjectAttention(ctx, projectID, sessionID,
				domain.AttentionSourceFlowNode, runID+":"+taskHandle, 0,
				domain.AttentionInfraHold, requiresAction,
				map[string]any{"kind": kind, "reason": reason},
				&domain.AttentionAction{Kind: "none"})
		},
		ResolveAttention: func(ctx context.Context, runID, taskHandle string) error {
			return (&store.AttentionRepo{DB: db}).ResolveAttentionForSource(ctx,
				domain.AttentionSourceFlowNode, runID+":"+taskHandle, 0)
		},
	}
	orchestrator.Recover(ctx, []string{runID})
}

// artifactPresent reports whether a published artifact is still retrievable
// from managed storage with the digest a child Run recorded. An absent row is
// "not retrievable" (false, nil) — a retry can never make it true; a query
// error is an error, so the acceptance leaf stays unverified instead of reading
// an unreachable database as a missing artifact.
func artifactPresent(ctx context.Context, db *sql.DB, artifactID, sha256 string) (bool, error) {
	var stored string
	err := db.QueryRowContext(ctx, `SELECT sha256 FROM artifacts WHERE id=?`, artifactID).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look up artifact %s: %w", artifactID, err)
	}
	return strings.EqualFold(strings.TrimSpace(stored), strings.TrimSpace(sha256)), nil
}

// flowWorkspaceManager resolves one Session's workspace jail: Session → Project
// workspace record → canonical root → sandboxed Manager. It is the single
// session→manager lookup shared by the check runner and acceptance evidence; a
// copy per consumer is how the two would drift on what counts as the workspace.
// A non-nil worktree swaps the execution root to the isolated writer's linked
// worktree (its files are not merged into canonical until settlement), with the
// narrowed git binds; the canonical record still anchors the lookup.
func flowWorkspaceManager(ctx context.Context, sessions *sessionstore.Manager,
	projectFiles *projectstore.Store, homeDir, sandbox, runtimeKind, sessionID string,
	worktree *domain.FlowWorktree) (*workspace.Manager, error) {
	session, err := sessions.FindByID(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("load flow session: %w", err)
	}
	workspaceRecord, err := projectFiles.FindWorkspaceByProjectID(ctx, session.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("load flow workspace: %w", err)
	}
	root, err := workspace.CanonicalWorkspaceRoot(workspaceRecord.HostPath)
	if err != nil {
		return nil, err
	}
	var worktreeMount *workspace.WorktreeMount
	if worktree != nil {
		// Same fail-closed rule as the executor (delegation_execute.go): a
		// runtime without bubblewrap cannot narrow the shared gitdir binds, so
		// a worktree assignment must not silently run against an unisolated root.
		if workspace.SandboxMode(sandbox) != workspace.SandboxBubblewrap {
			return nil, fmt.Errorf("worktree isolation requires the bubblewrap sandbox")
		}
		mount, mountErr := workspace.WorktreeMountFor(worktree.Root, worktree.Branch)
		if mountErr != nil {
			return nil, fmt.Errorf("resolve worktree git binds: %w", mountErr)
		}
		root, worktreeMount = worktree.Root, mount
	}
	manager, err := workspace.NewManager(root,
		filepath.Join(homeDir, "runtime", runtimeKind, sessionID), "", workspace.SandboxMode(sandbox))
	if err != nil {
		return nil, err
	}
	manager.Worktree = worktreeMount
	manager.ProtectHome(homeDir)
	return manager, nil
}
