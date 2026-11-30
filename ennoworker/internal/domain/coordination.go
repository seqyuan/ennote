package domain

import (
	"encoding/json"
	"strings"
	"time"
)

// CommitmentState is the one management-side state machine in the coordination
// ledger. It stores only human decisions and ownership; every observable bucket
// (met / unverified / run_failed / blocked) is derived at read time by Derive and
// never written back here.
type CommitmentState string

const (
	CommitmentProposed CommitmentState = "proposed"
	CommitmentAccepted CommitmentState = "accepted"
	CommitmentDropped  CommitmentState = "dropped"
	CommitmentClosed   CommitmentState = "closed"
)

// Commitment is the board's main card: a verifiable contract with the user. The
// goal text lives in Acceptance (digest as identity); a Commitment may not be
// accepted without acceptance, nor closed without evidence.
type Commitment struct {
	ID               string          `json:"id"`
	ProjectID        string          `json:"projectId,omitempty"`
	SessionID        string          `json:"sessionId"`
	Title            string          `json:"title"`
	Acceptance       string          `json:"acceptance"`
	AcceptanceDigest string          `json:"acceptanceDigest"`
	State            CommitmentState `json:"state"`
	Evidence         json.RawMessage `json:"evidence"`
	CreatedAt        time.Time       `json:"createdAt"`
	ClosedAt         *time.Time      `json:"closedAt,omitempty"`
	// AutoContinuation is the opt-in flag for the goal evaluator shadow slice
	// (default off). LastEval is the evaluator's only persisted output, a
	// management-plane judgment with metrics; it is never an execution fact.
	AutoContinuation bool            `json:"autoContinuation"`
	LastEval         json.RawMessage `json:"lastEval,omitempty"`
}

// TargetRef points at an existing execution object with only these two keys — no
// copy of Run semantics. run and flow share agent_runs.id (a flow anchor is an
// agent run); delegation pins delegation_groups.id.
type TargetRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Assignment is a reference-style dispatch: a management snapshot (goal /
// acceptance / budget) plus a target reference. It has no state machine; every
// bucket is derived from the target's persisted facts at read time.
type Assignment struct {
	ID           string          `json:"id"`
	CommitmentID string          `json:"commitmentId"`
	ProjectID    string          `json:"projectId"`
	SessionID    string          `json:"sessionId"`
	Goal         string          `json:"goal"`
	Acceptance   string          `json:"acceptance"`
	Budget       json.RawMessage `json:"budget"`
	LeaseID      *string         `json:"leaseId,omitempty"`
	Target       TargetRef       `json:"target"`
	Placement    string          `json:"placement"`
	CreatedAt    time.Time       `json:"createdAt"`
}

// Lease is a read-only audit record, not a permission engine. Source is an audit
// reference that may resolve to nothing; real authorization stays in the
// execution plane (StandingApproval / tool approval). State is derived:
// active = not revoked AND not expired.
type Lease struct {
	ID             string     `json:"id"`
	AssignmentID   string     `json:"assignmentId"`
	Source         string     `json:"source"`
	Scope          string     `json:"scope"`
	ExpiresAt      time.Time  `json:"expiresAt"`
	RevocableEpoch int        `json:"revocableEpoch"`
	RevokedAt      *time.Time `json:"revokedAt,omitempty"`
	Provenance     string     `json:"provenance"`
	CreatedAt      time.Time  `json:"createdAt"`
}

// BoardBucket is the derived board column a Commitment card lands in.
type BoardBucket string

const (
	BoardNeedsMe   BoardBucket = "needs_me"
	BoardActive    BoardBucket = "active"
	BoardScheduled BoardBucket = "scheduled"
	BoardDone      BoardBucket = "done"
)

// Derive-specific blocker vocabulary. The three child blockers reuse SubmitBlocker
// strings; run_failed / unverified / met are management-plane judgments the
// deterministic mapping produces. These are derived display values, never stored.
const (
	DeriveBlockerRunFailed  = "run_failed"
	DeriveBlockerUnverified = "unverified"
	DeriveBlockerMet        = "met"
)

// DeriveInput is the normalized persisted facts Derive judges. It carries no
// model/router/DB field: the function is pure, zero-I/O, replayable.
type DeriveInput struct {
	State          CommitmentState
	Terminal       bool
	TargetFailed   bool // run/flow target ended failed/cancelled (not succeeded)
	Verdicts       []AcceptanceResult
	NodeErrorCodes []string
	SubmitStatus   SubmitStatus
	SubmitBlocker  SubmitBlocker
}

// DeriveOutput is the read-time projection. ClosingRequiresHuman is always true:
// met only means the declared acceptance holds, never that the Commitment may be
// closed — closing needs evidence and a human command.
type DeriveOutput struct {
	Blocker              string        `json:"blocker"`
	BoardBucket          BoardBucket   `json:"boardBucket"`
	AttentionKind        AttentionKind `json:"attentionKind"`
	ClosingRequiresHuman bool          `json:"closingRequiresHuman"`
}

const blockedCodePrefix = "blocked:"

// Derive maps a Commitment's target terminal facts to "why it stopped" and a board
// bucket. It is deterministic and fail-closed: an unreadable verdict is never
// folded into holds, an unrecognized blocker yields no blocker (never a guess),
// and a real failure with no verdict is never swallowed by "no declaration".
// It reuses three AttentionKind strings but writes no Attention table.
func Derive(in DeriveInput) DeriveOutput {
	out := DeriveOutput{ClosingRequiresHuman: true}
	if !in.Terminal {
		out.BoardBucket = BoardActive
		return out
	}

	hasReportContractViolation := false
	for _, code := range in.NodeErrorCodes {
		if code == "report_contract_violation" {
			hasReportContractViolation = true
		}
	}
	anyDoesNotHold, anyUnverified, anyUnreadable := false, false, false
	for _, v := range in.Verdicts {
		switch v {
		case AcceptanceDoesNotHold:
			anyDoesNotHold = true
		case AcceptanceUnverified:
			anyUnverified = true
		case "":
			anyUnreadable = true
		}
	}

	switch {
	case anyDoesNotHold || hasReportContractViolation:
		return DeriveOutput{DeriveBlockerRunFailed, BoardNeedsMe, AttentionDelegationFailed, true}
	case anyUnverified:
		return DeriveOutput{DeriveBlockerUnverified, BoardNeedsMe, AttentionNeedsInput, true}
	case anyUnreadable:
		// Declared but unreadable: fail-closed to Needs me with no blocker, never holds.
		return DeriveOutput{"", BoardNeedsMe, "", true}
	}

	if blocker, signaled := resolveBlocker(in); signaled {
		switch blocker {
		case BlockerMissingEvidence:
			return DeriveOutput{string(BlockerMissingEvidence), BoardNeedsMe, AttentionNeedsInput, true}
		case BlockerNeedsUserInput:
			return DeriveOutput{string(BlockerNeedsUserInput), BoardNeedsMe, AttentionNeedsInput, true}
		case BlockerExternalWait:
			return DeriveOutput{string(BlockerExternalWait), BoardScheduled, "", true}
		default:
			// A stop signal with an empty/unrecognized blocker: Needs me, no guessed reason.
			return DeriveOutput{"", BoardNeedsMe, "", true}
		}
	}

	if len(in.Verdicts) > 0 {
		allHolds := true
		for _, v := range in.Verdicts {
			if v != AcceptanceHolds {
				allHolds = false
				break
			}
		}
		if allHolds {
			return DeriveOutput{DeriveBlockerMet, BoardDone, AttentionDelegationCompleted, true}
		}
	}

	// No declaration. A failed terminal must not be swallowed as a quiet done.
	if in.TargetFailed {
		return DeriveOutput{DeriveBlockerRunFailed, BoardNeedsMe, AttentionDelegationFailed, true}
	}
	return DeriveOutput{"", BoardDone, "", true}
}

// resolveBlocker reads the stop signal from a flow node's blocked:<blocker> code
// or a delegation's self-reported blocker. The bool reports whether a stop signal
// exists at all (distinct from a recognized blocker value).
func resolveBlocker(in DeriveInput) (SubmitBlocker, bool) {
	for _, code := range in.NodeErrorCodes {
		if strings.HasPrefix(code, blockedCodePrefix) {
			return SubmitBlocker(strings.TrimPrefix(code, blockedCodePrefix)), true
		}
	}
	if in.SubmitStatus == SubmitBlocked || in.SubmitStatus == SubmitNeedsInput {
		return in.SubmitBlocker, true
	}
	return "", false
}
