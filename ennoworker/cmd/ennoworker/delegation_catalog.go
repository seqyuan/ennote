package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
)

// The delegatable Hero catalog: the frozen answer to "who may the Host
// delegate to, and under which limits". Without it the Host only knows handles
// the user happened to mention, so "autonomous delegation" would silently be
// the user deciding. The catalog is built once at Run freeze, recorded as a
// PromptSection, and never rebuilt on resume.
const (
	delegatableCatalogMaxEntries = 50
	delegatableCatalogMaxBytes   = 16 * 1024
)

type delegatableHero struct {
	handle      string
	description string
	authority   domain.HeroAuthority
	admission   domain.DelegationAdmission
	parallel    bool
	invocations int
	concurrency int
	budget      heroesource.DelegationBudgetCeiling
}

// buildDelegatableHeroCatalog renders <delegatable_heroes> for a Host run:
// every resolvable global Hero, plus the flow-local Heroes of a flow run, that
// the Host may actually delegate to. Heroes are filtered by the same facts the
// admission gate enforces (kill switch, admission, task_only context, host
// caller kind), so a listed Hero is a delegatable Hero — listing one that would
// be refused is a lie the model would act on.
func (e *agentExecutor) buildDelegatableHeroCatalog(ctx context.Context, run *domain.AgentRun) (string, error) {
	sources := e.runs.HeroSources
	if sources == nil {
		return "", nil
	}
	entries := make([]delegatableHero, 0)
	heroes, err := sources.ListHeroes()
	if err != nil {
		return "", fmt.Errorf("list heroes for delegation catalog: %w", err)
	}
	for _, hero := range heroes {
		if hero.Error != "" {
			continue
		}
		document, _, readErr := sources.LatestHeroRevision(hero.ID)
		if readErr != nil {
			continue
		}
		control, controlErr := sources.HeroDelegationControl(hero.ID)
		if controlErr != nil || !control.Enabled {
			continue
		}
		if entry, ok := delegatableEntry(document.Handle, document); ok {
			entries = append(entries, entry)
		}
	}
	// A flow run's Host may also delegate the flow's own Heroes.
	var flowVersionID string
	err = e.db.QueryRowContext(ctx, `SELECT flow_version_id FROM run_agent_flow WHERE run_id=?`, run.ID).Scan(&flowVersionID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// not a flow run
	case err != nil:
		return "", fmt.Errorf("resolve flow run for delegation catalog: %w", err)
	default:
		graphID, _, _ := strings.Cut(flowVersionID, "@")
		locals, listErr := sources.ListGraphLocalHeroes(graphID)
		if listErr != nil {
			return "", fmt.Errorf("list flow-local heroes for delegation catalog: %w", listErr)
		}
		for _, document := range locals {
			if entry, ok := delegatableEntry(document.Handle, document); ok {
				entries = append(entries, entry)
			}
		}
	}
	return renderDelegatableCatalog(entries), nil
}

// delegatableEntry applies the admission facts the creation gate enforces.
func delegatableEntry(handle string, document *heroesource.Document) (delegatableHero, bool) {
	if document.Delegation.Admission == domain.DelegationDeny {
		return delegatableHero{}, false
	}
	taskOnly := false
	for _, mode := range document.Context.AllowedModes {
		if mode == domain.HeroContextTask {
			taskOnly = true
		}
	}
	if !taskOnly {
		return delegatableHero{}, false
	}
	hostCaller := false
	for _, caller := range document.Delegation.AllowedCallerKinds {
		if caller == "host" {
			hostCaller = true
		}
	}
	if !hostCaller {
		return delegatableHero{}, false
	}
	parallel := false
	for _, strategy := range document.Delegation.AllowedStrategies {
		if strategy == "parallel" {
			parallel = true
		}
	}
	description := strings.Join(strings.Fields(document.Description), " ")
	return delegatableHero{
		handle: handle, description: description,
		authority: document.Authority, admission: document.Delegation.Admission,
		parallel:    parallel,
		invocations: document.Delegation.MaxInvocationsPerParentRun,
		concurrency: document.Delegation.MaxConcurrentInstances,
		budget:      document.Delegation.BudgetCeiling,
	}, true
}

// renderDelegatableCatalog sorts by handle (deterministic bytes) and caps the
// block at 50 entries / 16 KiB. Truncation is always explicit: silently
// dropping Heroes would teach the model a false catalog.
func renderDelegatableCatalog(entries []delegatableHero) string {
	if len(entries) == 0 {
		return ""
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].handle < entries[j].handle })
	var body strings.Builder
	listed := 0
	for _, entry := range entries {
		line := fmt.Sprintf("- hero `%s`", entry.handle)
		if entry.description != "" {
			line += ": " + entry.description
		}
		parallel := "no"
		if entry.parallel {
			parallel = "yes"
		}
		line += fmt.Sprintf("\n  authority=%s admission=%s parallel=%s\n  invocations=%d concurrency=%d budget={models:%d,tools:%d,tokens:%d,wall:%ds}\n",
			entry.authority, entry.admission, parallel,
			entry.invocations, entry.concurrency,
			entry.budget.MaxModelCalls, entry.budget.MaxToolCalls, entry.budget.MaxTotalTokens, entry.budget.MaxWallTimeMS/1000)
		if listed >= delegatableCatalogMaxEntries || body.Len()+len(line) > delegatableCatalogMaxBytes {
			break
		}
		body.WriteString(line)
		listed++
	}
	if listed < len(entries) {
		body.WriteString(fmt.Sprintf("…and %d more Heroes not listed.\n", len(entries)-listed))
	}
	return "<delegatable_heroes>\n" + body.String() + "</delegatable_heroes>"
}
