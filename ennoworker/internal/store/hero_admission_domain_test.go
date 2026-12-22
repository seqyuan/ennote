package store_test

import (
	"context"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	store "github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHeroAdmissionDenyPassesThrough pins the single canonical spelling: the
// portable Hero document, the Hero editor, and the frozen domain vocabulary all
// spell a denied delegation admission "deny". The pre-GA break removed the
// internal "denied" alias and the mapping function; the value must arrive at
// the frozen definition unchanged so the admission gate rejects it.
func TestHeroAdmissionDenyPassesThrough(t *testing.T) {
	stack := newFileConfigStack(t)
	document := &heroesource.Document{
		SchemaVersion: 1, Handle: "deny-hero", Name: "Deny",
		Description: "Denies delegation.", Positioning: "Independent", Icon: "bot", Color: "neutral",
		Model:  heroesource.ModelBinding{Ref: stack.DefaultRef, ThinkingEffort: domain.ThinkingDefault, Fallbacks: []string{}},
		Skills: []heroesource.SkillBinding{}, Authority: domain.HeroAuthorityReadOnly,
		PermissionCeiling: domain.PermissionDiscuss, AllowedTools: []string{"read"},
		Context: heroesource.ContextPolicy{DefaultMode: domain.HeroContextFresh,
			AllowedModes: []domain.HeroContextMode{domain.HeroContextFresh}, OwnExecutionContinuity: domain.HeroContinuityNone},
		// The literal wire value from the document/editor, so this test fails if
		// a mapping or alias is ever reintroduced.
		Delegation: heroesource.DelegationPolicy{Admission: domain.DelegationAdmission("deny"),
			AllowedCallerKinds: []string{"host"}, AllowedStrategies: []string{"single"},
			MaxInvocationsPerParentRun: 1, MaxConcurrentInstances: 1,
			BudgetCeiling: heroesource.DelegationBudgetCeiling{MaxModelCalls: 1, MaxToolCalls: 1,
				MaxTotalTokens: 20000, MaxOutputTokens: 4000, MaxWallTimeMS: 120000}},
		OutputContract: "text-v1", MaxLoopIterations: 8, Prompt: "You never delegate.",
	}
	definition, diagnostics := (&store.HeroDiscovery{Models: stack.ModelRepo}).ResolveDocument(context.Background(), document)
	require.Empty(t, diagnostics)
	require.NotNil(t, definition)
	assert.Equal(t, domain.DelegationDeny, definition.DelegationPolicy.Admission)
}
