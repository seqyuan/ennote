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
// The snapshot is content-addressed: when the child's catalog is byte-identical
// to the parent's, promotion lands on the parent's exact directory (same
// content, same bytes); a different whitelist or changed skills materialize a
// new snapshot at the child's own freeze point, with the direct run's logic.
// A materialization failure degrades to no catalog, exactly like the direct
// path, rather than failing the child.
func (e *agentExecutor) childSkillCatalog(ctx context.Context, run *domain.AgentRun, hero *domain.FrozenHeroExecution,
	canonicalRoot string, trusted bool, taskSkills domain.FrozenSkillRefs) (snapDir, catalogPrompt string, state domain.SkillCatalogState, digest string) {
	if hero == nil || !slices.Contains(hero.AllowedTools, "read") {
		return "", "", domain.SkillCatalogDisabled, ""
	}
	catalog := skills.BuildCatalog(skillCatalogSources(e.skillsDir, e.builtinDir, canonicalRoot, trusted))
	// A Hero with `available` bindings whitelists the catalog; the snapshot
	// must carry exactly the listed set, so filter before materializing.
	catalog = skills.FilterCatalogByIDs(catalog, heroCatalogWhitelist(hero, taskSkills))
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

// skillCatalogSources is the single source-root list shared by the direct and
// delegated paths: user skills, builtin skills, and — only for a trusted
// workspace — the project's .ennote/skills. Project skills must materialize
// into the snapshot like the others: the sandbox masks .ennote, so an in-place
// read would be impossible.
func skillCatalogSources(userDir, builtinDir, canonicalRoot string, trusted bool) []skills.SourceRoot {
	sources := []skills.SourceRoot{{Name: "user", Path: userDir, Priority: 0}}
	if builtinDir != "" {
		sources = append(sources, skills.SourceRoot{Name: "builtin", Path: builtinDir, Priority: 1})
	}
	if trusted && canonicalRoot != "" {
		sources = append(sources, skills.SourceRoot{
			Name: "project", Path: filepath.Join(canonicalRoot, ".ennote", "skills"), Priority: 2,
		})
	}
	return sources
}

// heroCatalogWhitelist implements the `available` semantics: a Hero with any
// available binding lists only preload ∪ available ∪ task skills; a Hero with
// none keeps the full public catalog (nil = no filter).
func heroCatalogWhitelist(hero *domain.FrozenHeroExecution, taskSkills domain.FrozenSkillRefs) map[string]bool {
	if hero == nil {
		return nil
	}
	hasAvailable := false
	allowed := make(map[string]bool)
	for _, entry := range hero.Skills.Entries {
		allowed[entry.SkillID] = true
		if entry.Mode == domain.HeroSkillAvailable {
			hasAvailable = true
		}
	}
	if !hasAvailable {
		return nil
	}
	for _, ref := range taskSkills {
		allowed[ref.ID] = true
	}
	return allowed
}
