package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestDeriveMapping pins the deterministic verdict→blocker mapping row by row
// (initiation §6) plus the fail-closed branches. DeriveInput carries no
// model/router/DB field: the mapping is a pure function of persisted facts.
func TestDeriveMapping(t *testing.T) {
	cases := []struct {
		name string
		in   DeriveInput
		want DeriveOutput
	}{
		{
			name: "M1 does_not_hold -> run_failed",
			in:   DeriveInput{Terminal: true, Verdicts: []AcceptanceResult{AcceptanceDoesNotHold}},
			want: DeriveOutput{DeriveBlockerRunFailed, BoardNeedsMe, AttentionDelegationFailed, true},
		},
		{
			name: "M2 report_contract_violation is an independent run_failed signal",
			in:   DeriveInput{Terminal: true, Verdicts: []AcceptanceResult{AcceptanceHolds}, NodeErrorCodes: []string{"report_contract_violation"}},
			want: DeriveOutput{DeriveBlockerRunFailed, BoardNeedsMe, AttentionDelegationFailed, true},
		},
		{
			name: "M3 unverified -> needs_input",
			in:   DeriveInput{Terminal: true, Verdicts: []AcceptanceResult{AcceptanceUnverified}},
			want: DeriveOutput{DeriveBlockerUnverified, BoardNeedsMe, AttentionNeedsInput, true},
		},
		{
			name: "M4 all holds -> met (suggest close, human required)",
			in:   DeriveInput{Terminal: true, Verdicts: []AcceptanceResult{AcceptanceHolds, AcceptanceHolds}},
			want: DeriveOutput{DeriveBlockerMet, BoardDone, AttentionDelegationCompleted, true},
		},
		{
			name: "M5 delegation missing_evidence",
			in:   DeriveInput{Terminal: true, SubmitStatus: SubmitBlocked, SubmitBlocker: BlockerMissingEvidence},
			want: DeriveOutput{string(BlockerMissingEvidence), BoardNeedsMe, AttentionNeedsInput, true},
		},
		{
			name: "M5 flow node blocked:missing_evidence",
			in:   DeriveInput{Terminal: true, NodeErrorCodes: []string{"blocked:missing_evidence"}},
			want: DeriveOutput{string(BlockerMissingEvidence), BoardNeedsMe, AttentionNeedsInput, true},
		},
		{
			name: "M6 needs_user_input",
			in:   DeriveInput{Terminal: true, SubmitStatus: SubmitNeedsInput, SubmitBlocker: BlockerNeedsUserInput},
			want: DeriveOutput{string(BlockerNeedsUserInput), BoardNeedsMe, AttentionNeedsInput, true},
		},
		{
			name: "M7 external_wait -> scheduled, no attention kind",
			in:   DeriveInput{Terminal: true, SubmitStatus: SubmitBlocked, SubmitBlocker: BlockerExternalWait},
			want: DeriveOutput{string(BlockerExternalWait), BoardScheduled, "", true},
		},
		{
			name: "F1 undeclared run completed normally -> done, empty kind",
			in:   DeriveInput{Terminal: true},
			want: DeriveOutput{"", BoardDone, "", true},
		},
		{
			name: "F2 blocked with empty blocker -> needs me, no guess",
			in:   DeriveInput{Terminal: true, SubmitStatus: SubmitBlocked, SubmitBlocker: ""},
			want: DeriveOutput{"", BoardNeedsMe, "", true},
		},
		{
			name: "F3 blocked: empty suffix -> needs me, no guess",
			in:   DeriveInput{Terminal: true, NodeErrorCodes: []string{"blocked:"}},
			want: DeriveOutput{"", BoardNeedsMe, "", true},
		},
		{
			name: "F4 blocked:unknown -> needs me, no guess",
			in:   DeriveInput{Terminal: true, NodeErrorCodes: []string{"blocked:unknown_blocker"}},
			want: DeriveOutput{"", BoardNeedsMe, "", true},
		},
		{
			name: "F5 declared but unreadable verdict -> fail-closed, never holds",
			in:   DeriveInput{Terminal: true, Verdicts: []AcceptanceResult{""}},
			want: DeriveOutput{"", BoardNeedsMe, "", true},
		},
		{
			name: "F6 target still running -> active",
			in:   DeriveInput{Terminal: false},
			want: DeriveOutput{"", BoardActive, "", true},
		},
		{
			name: "rule8 failed terminal with no verdict/blocker is not swallowed",
			in:   DeriveInput{Terminal: true, TargetFailed: true},
			want: DeriveOutput{DeriveBlockerRunFailed, BoardNeedsMe, AttentionDelegationFailed, true},
		},
		{
			name: "rule9 completed delegation without acceptance -> done, empty kind",
			in:   DeriveInput{Terminal: true, SubmitStatus: SubmitCompleted},
			want: DeriveOutput{"", BoardDone, "", true},
		},
		{
			name: "does_not_hold wins over a sibling blocked signal",
			in: DeriveInput{Terminal: true,
				Verdicts:       []AcceptanceResult{AcceptanceDoesNotHold},
				NodeErrorCodes: []string{"blocked:missing_evidence"}},
			want: DeriveOutput{DeriveBlockerRunFailed, BoardNeedsMe, AttentionDelegationFailed, true},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, Derive(tc.in))
		})
	}
}
