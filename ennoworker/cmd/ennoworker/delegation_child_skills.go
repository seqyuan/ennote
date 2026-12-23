package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/skills"
	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
)

// childSkillCatalog gives a delegated child the same public skill surface a
// direct @hero run gets: a read-only /skills snapshot mount plus the
// <available_skills> catalog block, gated on the frozen Hero allowing read.
// Before this, a Hero could read every public skill when invoked directly but
// only its preloads when delegated — a path divergence, not a product decision.
//
// The snapshot is content-addressed. When the parent's promoted snapshot still
// verifies, the child reuses that exact directory (same content, same bytes);
// otherwise it materializes its own at its own freeze point with the same logic
// a direct run uses. A materialization failure degrades to no catalog, exactly
// like the direct path, rather than failing the child.
func (e *agentExecutor) childSkillCatalog(ctx context.Context, run *domain.AgentRun, hero *domain.FrozenHeroExecution) (snapDir, catalogPrompt string, state domain.SkillCatalogState, digest string) {
	if hero == nil || !slices.Contains(hero.AllowedTools, "read") {
		return "", "", domain.SkillCatalogDisabled, ""
	}
	// Prefer the parent's promoted snapshot: the child sees the same catalog
	// the parent froze, and the mount is the same directory.
	if run.ParentRunID != "" && e.sessionPath != "" && workspace.SandboxMode(e.sandbox) != workspace.SandboxNone {
		if composition, loadErr := e.runs.LoadRunPromptComposition(ctx, run.ParentRunID); loadErr == nil &&
			composition.SkillCatalogState == domain.SkillCatalogMaterialized && composition.SkillCatalogDigest != "" {
			promoted := filepath.Join(e.sessionPath, "snapshots", "skills", "sha256-"+composition.SkillCatalogDigest)
			if verifyErr := skills.VerifyMaterializedCatalog(promoted, composition.SkillCatalogDigest); verifyErr == nil {
				catalog := skills.BuildCatalog([]skills.SourceRoot{{Name: "snapshot", Path: promoted, Priority: 0}})
				return promoted, skills.BuildCatalogPrompt(catalog, 16*1024), domain.SkillCatalogMaterialized, composition.SkillCatalogDigest
			}
		}
	}
	sources := []skills.SourceRoot{{Name: "user", Path: e.skillsDir, Priority: 0}}
	if e.builtinDir != "" {
		sources = append(sources, skills.SourceRoot{Name: "builtin", Path: e.builtinDir, Priority: 1})
	}
	catalog := skills.BuildCatalog(sources)
	sandboxMode := workspace.SandboxMode(e.sandbox)
	vars := skills.TemplateVars{Mode: "bwrap", Workspace: "/workspace", SkillDir: "/skills"}
	snapshotRoot := filepath.Join(e.homeDir, "runtime", "runs", run.ID, "skills-snapshot")
	if sandboxMode == workspace.SandboxNone {
		absSnapDir, _ := filepath.Abs(snapshotRoot)
		vars = skills.TemplateVars{Mode: "none", Workspace: ".", SkillDir: absSnapDir}
	}
	plan, planErr := skills.PlanMaterialization(catalog, vars)
	if planErr != nil {
		slog.Warn("plan child skill materialization failed", "error", planErr)
		return "", "", "", ""
	}
	result, matErr := skills.MaterializeCatalog(snapshotRoot, plan, catalog)
	if matErr != nil {
		slog.Warn("materialize child skill catalog failed", "error", matErr)
		return "", "", "", ""
	}
	snapDir = result.Root
	if sandboxMode != workspace.SandboxNone && e.sessionPath != "" {
		target := filepath.Join(e.sessionPath, "snapshots", "skills", "sha256-"+result.CatalogDigest)
		if promoteErr := skills.PromoteMaterializedCatalog(result, target); promoteErr == nil {
			snapDir = target
			_ = os.Remove(snapshotRoot)
		}
	}
	return snapDir, skills.BuildCatalogPrompt(catalog, 16*1024), domain.SkillCatalogMaterialized, result.CatalogDigest
}

// childResumeSkillDir resolves the mount directory for a resumed child from
// its frozen catalog state, mirroring the direct run's resume path. A
// materialized catalog that no longer verifies fails closed.
func (e *agentExecutor) childResumeSkillDir(run *domain.AgentRun, state domain.SkillCatalogState, digest string) (string, error) {
	if state != domain.SkillCatalogMaterialized || digest == "" {
		return "", nil
	}
	if e.sessionPath != "" && workspace.SandboxMode(e.sandbox) != workspace.SandboxNone {
		promoted := filepath.Join(e.sessionPath, "snapshots", "skills", "sha256-"+digest)
		if err := skills.VerifyMaterializedCatalog(promoted, digest); err != nil {
			return "", domain.NewCodedError(domain.ErrorApprovalCheckpointInvalid, fmt.Errorf("child catalog verification failed: %w", err))
		}
		return promoted, nil
	}
	return filepath.Join(e.homeDir, "runtime", "runs", run.ID, "skills-snapshot"), nil
}
