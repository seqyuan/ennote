package domain

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func evalFacts() GoalEvalFacts {
	return GoalEvalFacts{
		VerdictHandles:          map[string]AcceptanceResult{"producer": AcceptanceHolds, "reviewer": AcceptanceUnverified},
		SubmitResultAssignments: map[string]bool{"asg-1": true},
		ArtifactRefs:            map[string]bool{"outputs/qc.csv": true},
	}
}

// TestGoalEvaluationValidation pins the output contract row by row: the five
// blockers, the met/blocked split, the burden of proof (a blocked judgment must
// cite resolvable evidence), and the hard does_not_hold -> run_failed rule.
func TestGoalEvaluationValidation(t *testing.T) {
	cases := []struct {
		name    string
		out     GoalEvaluation
		facts   GoalEvalFacts
		wantErr bool
	}{
		{
			name:  "met without blocker is valid",
			out:   GoalEvaluation{Kind: GoalEvalMet},
			facts: evalFacts(),
		},
		{
			name:    "met carrying a blocker is invalid",
			out:     GoalEvaluation{Kind: GoalEvalMet, Blocker: GoalBlockerRunFailed},
			facts:   evalFacts(),
			wantErr: true,
		},
		{
			name:    "unknown kind is invalid",
			out:     GoalEvaluation{Kind: "maybe"},
			facts:   evalFacts(),
			wantErr: true,
		},
		{
			name:    "unknown blocker is invalid",
			out:     GoalEvaluation{Kind: GoalEvalBlocked, Blocker: "almost_done", Evidence: []GoalEvidenceRef{{Source: "verdict:producer", Ref: "holds"}}},
			facts:   evalFacts(),
			wantErr: true,
		},
		{
			name:    "blocked without evidence is invalid (burden of proof)",
			out:     GoalEvaluation{Kind: GoalEvalBlocked, Blocker: GoalBlockerGoalNotMetYet},
			facts:   evalFacts(),
			wantErr: true,
		},
		{
			name:  "goal_not_met_yet with resolvable verdict citation is valid",
			out:   GoalEvaluation{Kind: GoalEvalBlocked, Blocker: GoalBlockerGoalNotMetYet, Evidence: []GoalEvidenceRef{{Source: "verdict:reviewer", Ref: "unverified"}}},
			facts: evalFacts(),
		},
		{
			name:  "submit_result citation is valid",
			out:   GoalEvaluation{Kind: GoalEvalBlocked, Blocker: GoalBlockerMissingEvidence, Evidence: []GoalEvidenceRef{{Source: "assignment:asg-1.submit_result", Ref: "blocker=missing_evidence"}}},
			facts: evalFacts(),
		},
		{
			name:  "artifact citation is valid",
			out:   GoalEvaluation{Kind: GoalEvalBlocked, Blocker: GoalBlockerGoalNotMetYet, Evidence: []GoalEvidenceRef{{Source: "artifact:outputs/qc.csv", Ref: "head"}}},
			facts: evalFacts(),
		},
		{
			name:    "hallucinated verdict citation is invalid",
			out:     GoalEvaluation{Kind: GoalEvalBlocked, Blocker: GoalBlockerGoalNotMetYet, Evidence: []GoalEvidenceRef{{Source: "verdict:ghost", Ref: "holds"}}},
			facts:   evalFacts(),
			wantErr: true,
		},
		{
			name:    "hallucinated assignment citation is invalid",
			out:     GoalEvaluation{Kind: GoalEvalBlocked, Blocker: GoalBlockerMissingEvidence, Evidence: []GoalEvidenceRef{{Source: "assignment:ghost.submit_result", Ref: "x"}}},
			facts:   evalFacts(),
			wantErr: true,
		},
		{
			name:    "hallucinated artifact citation is invalid",
			out:     GoalEvaluation{Kind: GoalEvalBlocked, Blocker: GoalBlockerGoalNotMetYet, Evidence: []GoalEvidenceRef{{Source: "artifact:ghost.csv", Ref: "x"}}},
			facts:   evalFacts(),
			wantErr: true,
		},
		{
			name:    "unknown evidence source is invalid",
			out:     GoalEvaluation{Kind: GoalEvalBlocked, Blocker: GoalBlockerGoalNotMetYet, Evidence: []GoalEvidenceRef{{Source: "memory:whatever", Ref: "x"}}},
			facts:   evalFacts(),
			wantErr: true,
		},
		{
			name:    "does_not_hold forces run_failed",
			out:     GoalEvaluation{Kind: GoalEvalBlocked, Blocker: GoalBlockerGoalNotMetYet, Evidence: []GoalEvidenceRef{{Source: "verdict:producer", Ref: "does_not_hold"}}},
			facts:   GoalEvalFacts{VerdictHandles: map[string]AcceptanceResult{"producer": AcceptanceDoesNotHold}, AnyDoesNotHold: true},
			wantErr: true,
		},
		{
			name:  "does_not_hold judged run_failed is valid",
			out:   GoalEvaluation{Kind: GoalEvalBlocked, Blocker: GoalBlockerRunFailed, Evidence: []GoalEvidenceRef{{Source: "verdict:producer", Ref: "does_not_hold"}}},
			facts: GoalEvalFacts{VerdictHandles: map[string]AcceptanceResult{"producer": AcceptanceDoesNotHold}, AnyDoesNotHold: true},
		},
		{
			name:    "does_not_hold cannot be judged met",
			out:     GoalEvaluation{Kind: GoalEvalMet},
			facts:   GoalEvalFacts{AnyDoesNotHold: true},
			wantErr: true,
		},
		{
			name:    "overlong rationale is invalid",
			out:     GoalEvaluation{Kind: GoalEvalMet, Rationale: strings.Repeat("x", 201)},
			facts:   evalFacts(),
			wantErr: true,
		},
		{
			name:    "overlong quote is invalid",
			out:     GoalEvaluation{Kind: GoalEvalBlocked, Blocker: GoalBlockerGoalNotMetYet, Evidence: []GoalEvidenceRef{{Source: "verdict:producer", Ref: "holds", Quote: strings.Repeat("x", 141)}}},
			facts:   evalFacts(),
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateGoalEvaluation(tc.out, tc.facts)
			if tc.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestGoalEvalBlockerValid(t *testing.T) {
	for _, b := range []GoalEvalBlocker{GoalBlockerGoalNotMetYet, GoalBlockerMissingEvidence, GoalBlockerNeedsUserInput, GoalBlockerExternalWait, GoalBlockerRunFailed} {
		assert.True(t, b.Valid(), b)
	}
	for _, b := range []GoalEvalBlocker{"", "met", "almost", "blocked"} {
		assert.False(t, b.Valid(), b)
	}
}

// TestGoalEvidenceDigestStable pins the fingerprint semantics: rewording the
// rationale never changes it, verdict/artifact order is irrelevant, and new
// artifact content does change it. The breaker that consumes this is Stage 2.
func TestGoalEvidenceDigestStable(t *testing.T) {
	verdicts := []AcceptanceResult{AcceptanceHolds, AcceptanceUnverified}
	artifacts := []string{"digest-b", "digest-a"}
	base := GoalEvidenceDigest("goal-1", verdicts, "missing_evidence", artifacts)

	reordered := GoalEvidenceDigest("goal-1",
		[]AcceptanceResult{AcceptanceUnverified, AcceptanceHolds},
		"missing_evidence", []string{"digest-a", "digest-b"})
	assert.Equal(t, base, reordered, "order must not change the fingerprint")

	newContent := GoalEvidenceDigest("goal-1", verdicts, "missing_evidence", []string{"digest-a", "digest-c"})
	assert.NotEqual(t, base, newContent, "new artifact content must change the fingerprint")

	newGoal := GoalEvidenceDigest("goal-2", verdicts, "missing_evidence", artifacts)
	assert.NotEqual(t, base, newGoal, "a new goal revision must change the fingerprint")

	require.Len(t, base, 64, "sha256 hex")
}
