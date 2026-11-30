package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"
)

// GoalEvalKind is the evaluator's top-level judgment. "met" only suggests closing
// the Commitment; it is never a sufficient condition for closing (closing needs
// evidence and a human command). "blocked" carries one of five typed blockers.
type GoalEvalKind string

const (
	GoalEvalMet     GoalEvalKind = "met"
	GoalEvalBlocked GoalEvalKind = "blocked"
)

// GoalEvalBlocker is the management-plane judgment vocabulary. It is deliberately
// NOT merged with the child's three-value SubmitBlocker (execution-plane self
// report): goal_not_met_yet and run_failed can only be produced by the evaluator.
type GoalEvalBlocker string

const (
	GoalBlockerGoalNotMetYet   GoalEvalBlocker = "goal_not_met_yet"
	GoalBlockerMissingEvidence GoalEvalBlocker = "missing_evidence"
	GoalBlockerNeedsUserInput  GoalEvalBlocker = "needs_user_input"
	GoalBlockerExternalWait    GoalEvalBlocker = "external_wait"
	GoalBlockerRunFailed       GoalEvalBlocker = "run_failed"
)

// Valid reports whether b is one of the five management-plane blockers.
func (b GoalEvalBlocker) Valid() bool {
	switch b {
	case GoalBlockerGoalNotMetYet, GoalBlockerMissingEvidence, GoalBlockerNeedsUserInput,
		GoalBlockerExternalWait, GoalBlockerRunFailed:
		return true
	}
	return false
}

// GoalEvalStatus records how an evaluation ended. Only "ok" carries a judgment;
// every other value is fail-closed (no continuation, the shadow slice has none).
type GoalEvalStatus string

const (
	GoalEvalOK             GoalEvalStatus = "ok"
	GoalEvalTimeout        GoalEvalStatus = "timeout"
	GoalEvalInvalidOutput  GoalEvalStatus = "invalid_output"
	GoalEvalBudgetExceeded GoalEvalStatus = "budget_exceeded"
	GoalEvalProviderFailed GoalEvalStatus = "provider_failed"
	GoalEvalNoCandidate    GoalEvalStatus = "no_candidate"
)

// GoalEvidenceRef is a resolvable citation, never free text. Source names a fact
// class the validator can resolve against the assembled evidence:
//
//	verdict:<task_handle>            -> a flow node verdict
//	assignment:<id>.submit_result    -> an assignment's submit_result
//	artifact:<ref>                   -> an artifactRef in the submit_result
type GoalEvidenceRef struct {
	Source string `json:"source"`
	Ref    string `json:"ref"`
	Quote  string `json:"quote,omitempty"`
}

// GoalEvaluation is the evaluator's only persisted output, stored on the
// Commitment management plane (last_eval). The metrics fields make the shadow
// slice an evidence generator; rationale is an annotation, never a decision basis.
type GoalEvaluation struct {
	Kind           GoalEvalKind      `json:"kind"`
	Blocker        GoalEvalBlocker   `json:"blocker,omitempty"`
	Evidence       []GoalEvidenceRef `json:"evidence"`
	Rationale      string            `json:"rationale,omitempty"`
	AssignmentID   string            `json:"assignmentId"`
	EvidenceDigest string            `json:"evidenceDigest"`
	ModelProfileID string            `json:"modelProfileId,omitempty"`
	InputTokens    int               `json:"inputTokens"`
	OutputTokens   int               `json:"outputTokens"`
	LatencyMs      int64             `json:"latencyMs"`
	Status         GoalEvalStatus    `json:"status"`
	EvaluatedAt    time.Time         `json:"evaluatedAt"`
}

// GoalEvalFacts are the resolvable facts the validator checks citations against.
// It carries no I/O: validation is pure and replayable.
type GoalEvalFacts struct {
	VerdictHandles          map[string]AcceptanceResult
	SubmitResultAssignments map[string]bool
	ArtifactRefs            map[string]bool
	AnyDoesNotHold          bool
}

const (
	goalRationaleMaxRunes = 200
	goalQuoteMaxRunes     = 140
)

// ValidateGoalEvaluation enforces the output contract and the burden of proof.
// A does_not_hold input forces run_failed (a verdict-type failure can never be
// washed into "keep going"); every citation must resolve to a real fact; an
// unresolvable citation is a hallucination and fails closed.
func ValidateGoalEvaluation(out GoalEvaluation, facts GoalEvalFacts) error {
	switch out.Kind {
	case GoalEvalMet:
		if out.Blocker != "" {
			return fmt.Errorf("kind met must not carry a blocker")
		}
	case GoalEvalBlocked:
		if !out.Blocker.Valid() {
			return fmt.Errorf("unknown blocker %q", out.Blocker)
		}
		if len(out.Evidence) == 0 {
			return fmt.Errorf("blocked judgment must cite resolvable evidence")
		}
	default:
		return fmt.Errorf("unknown kind %q", out.Kind)
	}

	if facts.AnyDoesNotHold {
		if out.Kind != GoalEvalBlocked || out.Blocker != GoalBlockerRunFailed {
			return fmt.Errorf("does_not_hold input must be judged run_failed")
		}
	}

	if len([]rune(out.Rationale)) > goalRationaleMaxRunes {
		return fmt.Errorf("rationale exceeds %d chars", goalRationaleMaxRunes)
	}

	for _, ref := range out.Evidence {
		if len([]rune(ref.Quote)) > goalQuoteMaxRunes {
			return fmt.Errorf("evidence quote exceeds %d chars", goalQuoteMaxRunes)
		}
		if err := resolveGoalEvidenceRef(ref, facts); err != nil {
			return err
		}
	}
	return nil
}

func resolveGoalEvidenceRef(ref GoalEvidenceRef, facts GoalEvalFacts) error {
	source := ref.Source
	switch {
	case strings.HasPrefix(source, "verdict:"):
		handle := strings.TrimPrefix(source, "verdict:")
		if _, ok := facts.VerdictHandles[handle]; !ok {
			return fmt.Errorf("unresolvable verdict citation %q", source)
		}
	case strings.HasPrefix(source, "assignment:") && strings.HasSuffix(source, ".submit_result"):
		id := strings.TrimSuffix(strings.TrimPrefix(source, "assignment:"), ".submit_result")
		if !facts.SubmitResultAssignments[id] {
			return fmt.Errorf("unresolvable submit_result citation %q", source)
		}
	case strings.HasPrefix(source, "artifact:"):
		artifact := strings.TrimPrefix(source, "artifact:")
		if !facts.ArtifactRefs[artifact] {
			return fmt.Errorf("unresolvable artifact citation %q", source)
		}
	default:
		return fmt.Errorf("unknown evidence source %q", source)
	}
	return nil
}

// GoalEvidenceDigest is the no-progress fingerprint: goal identity + sorted
// verdict codes + submit blocker + artifact content digests. It deliberately
// excludes rationale, so rewording alone never changes the fingerprint; only new
// artifact content does. The shadow slice records it as a metric; the breaker
// that consumes it is Stage 2.
func GoalEvidenceDigest(goalDigest string, verdicts []AcceptanceResult, submitBlocker string, artifactContentDigests []string) string {
	sortedVerdicts := append([]string(nil), acceptanceStrings(verdicts)...)
	sort.Strings(sortedVerdicts)
	sortedArtifacts := append([]string(nil), artifactContentDigests...)
	sort.Strings(sortedArtifacts)
	h := sha256.New()
	h.Write([]byte(goalDigest))
	h.Write([]byte{0})
	h.Write([]byte(strings.Join(sortedVerdicts, ",")))
	h.Write([]byte{0})
	h.Write([]byte(submitBlocker))
	h.Write([]byte{0})
	h.Write([]byte(strings.Join(sortedArtifacts, ",")))
	return hex.EncodeToString(h.Sum(nil))
}

func acceptanceStrings(verdicts []AcceptanceResult) []string {
	out := make([]string, len(verdicts))
	for i, v := range verdicts {
		out[i] = string(v)
	}
	return out
}
