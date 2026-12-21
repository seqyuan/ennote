package agentflow

import (
	"context"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func warningCodes(result *ValidationResult) []string {
	out := make([]string, 0, len(result.Warnings))
	for _, w := range result.Warnings {
		out = append(out, w.Code)
	}
	return out
}

// The canonical fixture's worst case fits its budget: producer's 50000 task override
// plus reviewer's 60000 Hero ceiling = 110000 against max_total_tokens 120000.
func TestBudgetWorstCaseSilentWhenItFits(t *testing.T) {
	result := validator().Validate(context.Background(), parseValid(t))
	require.True(t, result.Valid, "%v", result.Diagnostics)
	assert.Empty(t, result.Warnings)
}

// An estimate over the declared total is advisory: the bound is pessimistic, so a
// graph that would rarely reach it must still publish.
func TestBudgetWorstCaseWarnsWithoutBlocking(t *testing.T) {
	def := parseValid(t)
	def.Budget.MaxTotalTokens = 80000
	result := validator().Validate(context.Background(), def)
	assert.True(t, result.Valid, "a worst-case estimate must not block the publish: %v", result.Diagnostics)
	assert.Empty(t, result.Diagnostics)
	assert.Contains(t, warningCodes(result), "budget_worst_case_exceeds")
}

// retry.max multiplies the estimate: the same graph fits without retries and
// overshoots with them.
func TestBudgetWorstCaseCountsRetries(t *testing.T) {
	def := parseValid(t)
	producer := def.Tasks["producer"]
	producer.Retry = &domain.FlowTaskRetry{Max: 2}
	def.Tasks["producer"] = producer

	result := validator().Validate(context.Background(), def)
	require.True(t, result.Valid, "%v", result.Diagnostics)
	assert.Contains(t, warningCodes(result), "budget_worst_case_exceeds",
		"three dispatches of a 50000-token task must count toward the worst case")
}

// A graph that cannot publish gets no estimate: the number would be noise beside
// the blocking finding, and the author fixes the blocker first. Warnings are a
// separate channel and never make a verdict valid.
func TestWarningsNeverChangeValidity(t *testing.T) {
	def := parseValid(t)
	def.Budget.MaxTotalTokens = 80000
	def.Tasks["ghost"] = domain.FlowTask{Type: domain.FlowTaskHero, Hero: "writer@1", Goal: "x"}

	result := validator().Validate(context.Background(), def)
	assert.False(t, result.Valid, "an unresolvable dependency must still block")
	assert.NotEmpty(t, result.Diagnostics)
	assert.Empty(t, result.Warnings, "an estimate over an unpublishable graph is noise")
}
