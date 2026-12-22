package agentflow

import (
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
)

// The writer lane's exclusivity contract. isolation=worktree promises the user
// an exclusive canonical lane when a worktree cannot be provisioned (non-git
// workspace, none sandbox), so it must override allowDisjointWriters: otherwise
// that fallback lands in PARALLEL shared-workspace writes while the editor says
// "exclusive". The disjoint path itself is unchanged.

func laneWriterNode(handle, scope string) *domain.RunAgentFlowNode {
	return &domain.RunAgentFlowNode{
		Handle: handle, TerminalState: domain.FlowNodePending, Writes: []string{scope},
	}
}

func laneReaderNode(handle string) *domain.RunAgentFlowNode {
	return &domain.RunAgentFlowNode{
		Handle: handle, TerminalState: domain.FlowNodePending, ReadOnly: true,
	}
}

func laneDef(isolation string, disjoint bool) *domain.FlowDefinition {
	return &domain.FlowDefinition{Parallelism: &domain.FlowParallelism{
		Max: 4, AllowDisjointWriters: disjoint, Isolation: isolation,
	}}
}

func TestWriterLaneIsolationOverridesDisjointWriters(t *testing.T) {
	threeDisjoint := []*domain.RunAgentFlowNode{
		laneWriterNode("a1", ".docs/a.md"),
		laneWriterNode("a2", ".docs/b.md"),
		laneWriterNode("a3", ".docs/c.md"),
	}

	cases := []struct {
		name      string
		isolation string
		disjoint  bool
		max       int
		ready     []*domain.RunAgentFlowNode
		inFlight  []inflightTask
		wantBatch int
		wantFound bool
	}{
		{
			// The fix: isolation wins over the disjoint opt-in.
			name: "isolation on overrides disjoint", isolation: domain.FlowIsolationWorktree,
			disjoint: true, max: 4, ready: threeDisjoint, wantBatch: 1, wantFound: true,
		},
		{
			name: "isolation on without disjoint stays exclusive", isolation: domain.FlowIsolationWorktree,
			disjoint: false, max: 4, ready: threeDisjoint, wantBatch: 1, wantFound: true,
		},
		{
			name: "isolation off keeps parallel disjoint writers", isolation: "",
			disjoint: true, max: 4, ready: threeDisjoint, wantBatch: 3, wantFound: true,
		},
		{
			name: "isolation off without disjoint stays exclusive", isolation: "",
			disjoint: false, max: 4, ready: threeDisjoint, wantBatch: 1, wantFound: true,
		},
		{
			name: "parallelism.max still caps the disjoint batch", isolation: "",
			disjoint: true, max: 1, ready: threeDisjoint, wantBatch: 1, wantFound: true,
		},
		{
			name: "overlapping scopes are not batched together", isolation: "",
			disjoint: true, max: 4,
			ready: []*domain.RunAgentFlowNode{
				laneWriterNode("a1", ".docs/a.md"),
				laneWriterNode("a2", ".docs/a.md"),
			},
			wantBatch: 1, wantFound: true,
		},
		{
			// found reports lane membership even when nothing can join the batch,
			// so the orchestrator drains the lane instead of flipping it.
			name: "in-flight overlap blocks the batch but keeps the lane", isolation: "",
			disjoint: true, max: 4,
			ready:     []*domain.RunAgentFlowNode{laneWriterNode("a2", ".docs/b.md")},
			inFlight:  []inflightTask{{node: laneWriterNode("a1", ".docs/b.md")}},
			wantBatch: 0, wantFound: true,
		},
		{
			name: "in-flight disjoint scope allows the batch", isolation: "",
			disjoint: true, max: 4,
			ready:     []*domain.RunAgentFlowNode{laneWriterNode("a2", ".docs/b.md")},
			inFlight:  []inflightTask{{node: laneWriterNode("a1", ".docs/a.md")}},
			wantBatch: 1, wantFound: true,
		},
		{
			name: "no ready writer means no lane", isolation: domain.FlowIsolationWorktree,
			disjoint: true, max: 4,
			ready:     []*domain.RunAgentFlowNode{laneReaderNode("r1")},
			wantBatch: 0, wantFound: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			batch, found := selectLaneBatch(tc.ready, laneWriter, laneDef(tc.isolation, tc.disjoint), tc.max, tc.inFlight)
			assert.Equal(t, tc.wantFound, found)
			assert.Len(t, batch, tc.wantBatch)
		})
	}
}

// Isolation constrains the mutation lane only. Read-only tasks never provision a
// worktree, so their parallelism must not change with the opt-in.
func TestReaderLaneUnaffectedByIsolation(t *testing.T) {
	readers := []*domain.RunAgentFlowNode{
		laneReaderNode("r1"), laneReaderNode("r2"), laneReaderNode("r3"),
	}
	for _, isolation := range []string{"", domain.FlowIsolationWorktree} {
		batch, found := selectLaneBatch(readers, laneReader, laneDef(isolation, true), 4, nil)
		assert.True(t, found)
		assert.Len(t, batch, 3, "isolation=%q must not narrow the reader lane", isolation)
	}
}
