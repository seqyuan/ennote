package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/agent"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectcontext"
	"github.com/seqyuan/ennote/ennoworker/internal/skills"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/seqyuan/ennote/ennoworker/internal/systemprompt"
	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
)

// prepareWorkspace loads the Run's project workspace, computes its canonical
// root and trust, and applies the trust-gated workspace layers (tool policy
// patch, hooks) to the frozen effective config. A trusted workspace may
// whole-row replace the tool policy config and declare project listeners for
// FRESH runs only; resume loads the already-frozen config and never re-reads
// workspace files (G5).
func (e *agentExecutor) prepareWorkspace(ctx context.Context, run *domain.AgentRun, resolved *store.ResolvedRunConfig) (*domain.ProjectWorkspace, string, bool, error) {
	wSpace, err := e.loadProjectWorkspace(ctx, run.SessionID)
	if err != nil {
		return nil, "", false, fmt.Errorf("load project: %w", err)
	}
	canonicalRoot, err := workspace.CanonicalWorkspaceRoot(wSpace.HostPath)
	if err != nil {
		return nil, "", false, fmt.Errorf("canonical workspace root: %w", err)
	}
	trusted, trustErr := e.trustStore.IsTrusted(wSpace.ID, canonicalRoot)
	if trustErr != nil {
		return nil, "", false, fmt.Errorf("check workspace trust: %w", trustErr)
	}
	if trusted {
		if err := e.verifyWorkspaceConfigPinned(wSpace.ID, canonicalRoot); err != nil {
			return nil, "", false, err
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
	if err := e.applyWorkspaceToolPolicy(ctx, run, &resolved.Effective, canonicalRoot, trusted); err != nil {
		return nil, "", false, err
	}
	// Resolve hooks config (Phase 2): global + workspace layers, trust-gated.
	// The resolved set is frozen into the effective config so later Phase 3
	// lifecycle wiring reads a stable snapshot.
	if err := e.resolveAndFreezeHooks(ctx, run, wSpace, &resolved.Effective, canonicalRoot, trusted, trustedAt); err != nil {
		return nil, "", false, fmt.Errorf("hooks config: %w", err)
	}
	return wSpace, canonicalRoot, trusted, nil
}

// runPromptComposition is the model-visible prompt plus the identity record
// the Run freezes, and the skill catalog state the workspace mount needs.
type runPromptComposition struct {
	Prompt        string
	Sections      []domain.PromptSection
	CatalogState  domain.SkillCatalogState
	CatalogDigest string
	SnapDir       string
}

// composeRunPrompt produces the exact system prompt bytes for the Run. A
// resumed Run keeps its frozen prompt; a fresh Run materializes the skill
// catalog, composes the ordered segment list, and freezes the composition
// before the first Provider request.
func (e *agentExecutor) composeRunPrompt(ctx context.Context, run *domain.AgentRun, resolved *store.ResolvedRunConfig,
	resumeState *agent.ResumeState, canonicalRoot string, trusted bool, snapDir, snapshotRoot string) (runPromptComposition, error) {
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
				return runPromptComposition{}, domain.NewCodedError(domain.ErrorApprovalCheckpointInvalid, fmt.Errorf("catalog verification failed: %w", err))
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
		// Task skills feed the Hero catalog whitelist, so load them before the
		// catalog is built and materialized.
		taskSkills, taskSkillsErr := (&store.DelegationRepo{DB: e.db}).TaskFrozenSkillsForChildRun(ctx, run.ID)
		if taskSkillsErr != nil {
			return runPromptComposition{}, fmt.Errorf("load task skills: %w", taskSkillsErr)
		}
		catalogPrompt := ""
		if allowRead {
			// Build catalog from the shared source roots (user + builtin +
			// trusted project), then apply the Hero's available whitelist.
			catalog := skills.BuildCatalog(skillCatalogSources(e.skillsDir, e.builtinDir, canonicalRoot, trusted))
			catalog = skills.FilterCatalogByIDs(catalog, heroCatalogWhitelist(resolved.Effective.Hero, taskSkills))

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
		taskSegments, taskSkillsErr := e.taskPreloadSegments(resolved.Effective.Hero, taskSkills,
			fmt.Sprintf("task:%s", run.ID))
		if taskSkillsErr != nil {
			return runPromptComposition{}, taskSkillsErr
		}
		segments := make([]systemprompt.Segment, 0, len(baseSegments)+7)
		segments = append(segments, baseSegments...)
		segments = append(segments, projCtx.Segments(catalogPrompt)...)
		// The delegatable Hero catalog is a Host-run section: a Hero run (direct
		// @hero or a delegated child) has a frozen Hero and never delegates by
		// handle, so listing candidates there would describe a capability the
		// Run does not have.
		if resolved.Effective.Hero == nil {
			heroCatalog, catalogErr := e.buildDelegatableHeroCatalog(ctx, run)
			if catalogErr != nil {
				return runPromptComposition{}, fmt.Errorf("build delegatable hero catalog: %w", catalogErr)
			}
			if heroCatalog != "" {
				segments = append(segments, systemprompt.Segment{
					ID: "heroes.catalog", Kind: domain.PromptSectionHeroCatalog,
					Source: "heroes:catalog", Text: heroCatalog + "\n\n",
				})
			}
		}
		heroSegments, heroSkillsErr := e.heroPreloadSegments(resolved.Effective.Hero)
		if heroSkillsErr != nil {
			return runPromptComposition{}, heroSkillsErr
		}
		segments = append(segments, heroSegments...)
		selectedSegments, selectedErr := agent.SelectedSkillSegments(resolved.Effective.SelectedSkills,
			skills.Discover(e.skillsDir, e.builtinDir))
		if selectedErr != nil {
			return runPromptComposition{}, selectedErr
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
			return runPromptComposition{}, fmt.Errorf("freeze prompt composition: %w", freezeErr)
		}
		// Log the composition's identity, never its content: the Worker must stay
		// quiet about prompt text in logs (engine design, observability), while
		// the section record makes the composition auditable through the API.
		if digest, digestErr := systemprompt.SectionsDigest(systemPromptSections); digestErr == nil {
			slog.Info("composed system prompt", "runId", run.ID, "bytes", len(systemPrompt),
				"sectionsDigest", digest, "sections", describePromptSections(systemPromptSections))
		}
	}
	return runPromptComposition{
		Prompt: systemPrompt, Sections: systemPromptSections,
		CatalogState: skillCatalogState, CatalogDigest: skillCatalogDigest, SnapDir: snapDir,
	}, nil
}

// resumeCounters determines the request generation and starting iteration for
// a Run claim. Re-claims (e.g. parent resume after waiting_children) must start
// at generation = count-1 to avoid duplicate model_calls entries, and must
// continue iteration numbering: tool_calls is unique on (run_id, iteration,
// call_index) with no request-generation component, so reusing iteration 1
// would collide with the pre-wait batch and fail the run. Approval resumes
// already continue past the checkpoint iteration via ResumeState. A fresh run
// records no iterations and keeps the default.
func (e *agentExecutor) resumeCounters(ctx context.Context, runID string, resumeState *agent.ResumeState) (int, int, error) {
	var claimCount int
	if err := e.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM run_events WHERE run_id=? AND event_type='run_started'`,
		runID).Scan(&claimCount); err != nil {
		return 0, 0, domain.NewCodedError(domain.ErrorEventPersistence, err)
	}
	claimGen := max(0, claimCount-1)
	startIteration := 0
	if resumeState == nil {
		var maxIteration int
		if err := e.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(iteration),0) FROM (
			SELECT iteration FROM model_calls WHERE run_id=?
			UNION ALL SELECT iteration FROM tool_calls WHERE run_id=?)`,
			runID, runID).Scan(&maxIteration); err != nil {
			return 0, 0, domain.NewCodedError(domain.ErrorEventPersistence, err)
		}
		if maxIteration > 0 {
			startIteration = maxIteration + 1
		}
	}
	return claimGen, startIteration, nil
}

// suspendForInteraction turns an approval/question pause into a durable
// checkpoint. Any other failure passes through unchanged.
func (e *agentExecutor) suspendForInteraction(ctx context.Context, runID string, runErr error) (domain.RunOutput, error) {
	var approvalRequired *agent.ApprovalRequiredError
	if errors.As(runErr, &approvalRequired) && e.approvals != nil {
		encoded, encodeErr := json.Marshal(approvalRequired.State)
		if encodeErr != nil {
			return domain.RunOutput{}, domain.NewCodedError(domain.ErrorApprovalCheckpointInvalid, encodeErr)
		}
		if _, suspendErr := e.approvals.Suspend(context.WithoutCancel(ctx), runID,
			agent.ResumeStateVersion, approvalRequired.State.Iteration, approvalRequired.BatchDigest,
			encoded, approvalRequired.Items, approvalRequired.StandingCandidates); suspendErr != nil {
			return domain.RunOutput{}, domain.NewCodedError(domain.ErrorEventPersistence, suspendErr)
		}
		return domain.RunOutput{Suspended: true}, nil
	}
	var questionRequired *agent.QuestionRequiredError
	if errors.As(runErr, &questionRequired) && e.approvals != nil {
		encoded, encodeErr := json.Marshal(questionRequired.State)
		if encodeErr != nil {
			return domain.RunOutput{}, domain.NewCodedError(domain.ErrorApprovalCheckpointInvalid, encodeErr)
		}
		if _, suspendErr := e.approvals.SuspendQuestion(context.WithoutCancel(ctx), runID,
			agent.ResumeStateVersion, questionRequired.State.Iteration, questionRequired.Digest,
			encoded, questionRequired.Questions); suspendErr != nil {
			return domain.RunOutput{}, domain.NewCodedError(domain.ErrorEventPersistence, suspendErr)
		}
		return domain.RunOutput{Suspended: true}, nil
	}
	return domain.RunOutput{}, runErr
}

// persistWaitingTranscript persists the complete generated transcript so
// parent resume preserves the provider protocol: assistant tool_call
// immediately followed by tool result.
func (e *agentExecutor) persistWaitingTranscript(ctx context.Context, run *domain.AgentRun, messages []domain.ChatMessage) error {
	persistCtx := context.WithoutCancel(ctx)
	tx, txErr := e.db.BeginTx(persistCtx, nil)
	if txErr != nil {
		return domain.NewCodedError(domain.ErrorEventPersistence, txErr)
	}
	if _, _, appendErr := store.AppendRunMessagesTx(persistCtx, tx, run.ID,
		run.CommitFormatVersion, messages, time.Now().UTC()); appendErr != nil {
		_ = tx.Rollback()
		return domain.NewCodedError(domain.ErrorEventPersistence, appendErr)
	}
	if commitErr := tx.Commit(); commitErr != nil {
		return domain.NewCodedError(domain.ErrorEventPersistence, commitErr)
	}
	e.enqueueQueuedChildren(persistCtx, run.ID)
	return nil
}
