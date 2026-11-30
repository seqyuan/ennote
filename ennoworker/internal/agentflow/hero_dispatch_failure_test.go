package agentflow

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// heroDispatchDef declares a retry budget on the dispatched task, so "this
// failure code is not retryable" is observable as a dispatch count rather than
// as an assumption about the whitelist.
func heroDispatchDef() *domain.FlowDefinition {
	return &domain.FlowDefinition{
		SchemaVersion: 1, ID: "hero-dispatch",
		Outputs: map[string]domain.FlowPort{"report": {Type: domain.PortTypeString}},
		Budget:  domain.FlowBudget{MaxTotalTokens: 100000},
		Tasks: map[string]domain.FlowTask{
			"producer": {Type: domain.FlowTaskHero, Hero: "writer@1", Goal: "produce",
				Budget: &domain.FlowTaskBudget{Tokens: 1000}, Retry: &domain.FlowTaskRetry{Max: 2}},
			"accept": {Type: domain.FlowTaskHero, Depends: []string{"producer"},
				Terminal: &domain.FlowTerminal{Status: "success", Output: "report"}},
		},
	}
}

// A creation failure writes a NAMED node code, never the substrate's message:
// error_code is rendered verbatim in the UI, and a prose message there is both
// unreadable as a classification and asymmetric with the fan_out side.
//
// Neither code is retryable. That is deliberate and unchanged: a creation
// failure mixes deterministic admission refusals with transient substrate
// errors, so re-dispatching it would amplify the deterministic half. Splitting
// out a retryable creation failure is a separate design (infra hold).
func TestDispatchHeroChildFailureCodes(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode string
	}{
		{
			name:     "admission refusal",
			err:      fmt.Errorf("%w: %w: Hero invocation limit exceeded (2 of 1 used)", ErrChildAdmissionRejected, errors.New("delegation is not authorized")),
			wantCode: "hero_admission_rejected",
		},
		{
			name:     "other creation failure",
			err:      errors.New("database is locked"),
			wantCode: "hero_child_create_failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, err := newFakeStore(heroDispatchDef())
			require.NoError(t, err)
			children := newFakeChildren()
			children.createErr["producer"] = tc.err
			orch := newOrchestrator(fake, children, &fakeEvents{})
			orch.Start(context.Background(), "flow-run-1")
			assert.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

			nodes, err := fake.ListNodes(context.Background(), "flow-run-1")
			require.NoError(t, err)
			var producer *domain.RunAgentFlowNode
			for _, n := range nodes {
				if n.Handle == "producer" {
					producer = n
				}
			}
			require.NotNil(t, producer)
			assert.Equal(t, domain.FlowNodeFailed, producer.TerminalState)
			assert.Equal(t, tc.wantCode, producer.ErrorCode)
			assert.Empty(t, producer.ChildRunID)
			assert.Zero(t, producer.Attempts, "a creation failure spends no retry attempt")
			assert.Zero(t, children.dispatched("producer"), "no child was materialized")
		})
	}
}

// The sentinel is a ChildProvider contract, so a bare error must NOT be read as
// an admission refusal - and a wrapped one must be, at any depth.
func TestChildAdmissionRejectedClassification(t *testing.T) {
	bare := errors.New("delegation is not authorized")
	assert.False(t, errors.Is(bare, ErrChildAdmissionRejected))
	wrapped := fmt.Errorf("create task delegation group: %w: %w", ErrChildAdmissionRejected, bare)
	assert.True(t, errors.Is(wrapped, ErrChildAdmissionRejected))
	assert.True(t, errors.Is(wrapped, bare), "the substrate's own sentinel stays matchable")
}
