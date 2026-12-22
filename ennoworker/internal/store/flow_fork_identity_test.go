package store_test

import (
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// identityFixture is one frozen hero task, expressed both as a fresh freeze and as
// the checkpoint persisted from it. The two must compare equal: that round trip is
// what lets a fork carry a checkpoint at all.
func identityFixture() (store.FlowNodeFreeze, *domain.RunAgentFlowNode) {
	heroJSON := json.RawMessage(`{"modelBinding":{"mode":"fixed","modelProfileId":"model-a"},"allowedTools":["read","write"]}`)
	budgetJSON := json.RawMessage(`{"maxTotalTokens":50000,"maxModelCalls":4}`)
	acceptance := []domain.FlowAcceptance{{File: "out.csv", Check: "non-empty"}}
	acceptanceJSON, err := json.Marshal(acceptance)
	if err != nil {
		panic(err)
	}
	skills := domain.FrozenSkillRefs{{ID: "go-dev", Digest: "sha256:aaa"}}
	freeze := store.FlowNodeFreeze{
		TaskIndex: 1, Handle: "writer", HeroVersionID: "writer@v000003",
		Skills: skills, GoalDigest: "goal-digest-1", GoalText: "write it",
		BudgetJSON: budgetJSON, AcceptanceJSON: acceptanceJSON,
		ReadOnly: false, Optional: false, Writes: []string{"src/**", "docs/**"},
		HeroDefinitionJSON: heroJSON,
	}
	node := &domain.RunAgentFlowNode{
		RunID: "run-1", TaskIndex: 1, Handle: "writer", HeroVersionID: "writer@v000003",
		FrozenSkills: skills, GoalDigest: "goal-digest-1", GoalText: "write it",
		BudgetJSON: budgetJSON, Acceptance: acceptance,
		ReadOnly: false, Optional: false, Writes: []string{"src/**", "docs/**"},
		HeroDefinitionJSON: heroJSON, TerminalState: domain.FlowNodeCompleted,
	}
	return freeze, node
}

func sameIdentity(freeze store.FlowNodeFreeze, node *domain.RunAgentFlowNode) bool {
	return store.IdentityOfFreeze(freeze, 0).SameAs(store.IdentityOfCheckpoint(node))
}

// The core risk the design names: the same document serialized with different key
// order must compare equal. A byte-wise comparison would re-run every task whose
// JSON happened to be re-marshalled, which is most of them.
func TestIdentityIgnoresJSONKeyOrder(t *testing.T) {
	freeze, node := identityFixture()
	require.True(t, sameIdentity(freeze, node), "the freeze/checkpoint round trip must be equal")

	node.HeroDefinitionJSON = json.RawMessage(`{"allowedTools":["read","write"],"modelBinding":{"modelProfileId":"model-a","mode":"fixed"}}`)
	node.BudgetJSON = json.RawMessage(`{"maxModelCalls":4,"maxTotalTokens":50000}`)
	assert.True(t, sameIdentity(freeze, node), "key order is not part of what the task ran under")
}

// The model lives in the Hero definition, so changing it must change the identity.
// This is the whole reason a model switch cannot carry the affected task's work.
func TestIdentityDetectsAModelChange(t *testing.T) {
	freeze, node := identityFixture()
	node.HeroDefinitionJSON = json.RawMessage(`{"modelBinding":{"mode":"fixed","modelProfileId":"model-cheaper"},"allowedTools":["read","write"]}`)
	assert.False(t, sameIdentity(freeze, node), "a different model is a different execution identity")
}

func TestIdentityDetectsEachComponentChange(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		mutate func(*domain.RunAgentFlowNode)
	}{
		{"hero revision", func(n *domain.RunAgentFlowNode) { n.HeroVersionID = "writer@v000004" }},
		{"goal", func(n *domain.RunAgentFlowNode) { n.GoalDigest = "goal-digest-2" }},
		{"budget", func(n *domain.RunAgentFlowNode) {
			n.BudgetJSON = json.RawMessage(`{"maxTotalTokens":90000,"maxModelCalls":4}`)
		}},
		{"acceptance", func(n *domain.RunAgentFlowNode) {
			n.Acceptance = []domain.FlowAcceptance{{File: "out.csv", Check: "csv-columns"}}
		}},
		{"skill content", func(n *domain.RunAgentFlowNode) {
			n.FrozenSkills = domain.FrozenSkillRefs{{ID: "go-dev", Digest: "sha256:bbb"}}
		}},
		{"writes content", func(n *domain.RunAgentFlowNode) { n.Writes = []string{"src/**"} }},
		{"scheduler class", func(n *domain.RunAgentFlowNode) { n.ReadOnly = true }},
		{"optional", func(n *domain.RunAgentFlowNode) { n.Optional = true }},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			freeze, node := identityFixture()
			testCase.mutate(node)
			assert.False(t, sameIdentity(freeze, node), "%s must change the identity", testCase.name)
		})
	}
}

// Order is not part of a set: skills and writes are sets of pinned content and
// declared scopes, so reordering them must not force a re-run.
func TestIdentityIgnoresSetOrder(t *testing.T) {
	freeze, node := identityFixture()
	node.Writes = []string{"docs/**", "src/**"}
	node.FrozenSkills = domain.FrozenSkillRefs{
		{ID: "go-dev", Digest: "sha256:aaa"}, {ID: "bio", Digest: "sha256:bbb"},
	}
	freeze.Skills = domain.FrozenSkillRefs{
		{ID: "bio", Digest: "sha256:bbb"}, {ID: "go-dev", Digest: "sha256:aaa"},
	}
	assert.True(t, sameIdentity(freeze, node), "set order is not execution identity")
}

// A clause-free task freezes as `[]`, and a persisted nil slice must canonicalize
// the same way — otherwise every task without acceptance would look changed.
func TestIdentityTreatsNoAcceptanceAsEmptyList(t *testing.T) {
	freeze, node := identityFixture()
	freeze.AcceptanceJSON = json.RawMessage(`[]`)
	node.Acceptance = nil
	assert.True(t, sameIdentity(freeze, node), "no clause and an empty list are the same identity")
}

func TestIdentityDetectsFanOutCountChange(t *testing.T) {
	freeze, node := identityFixture()
	node.FanOutInstances = []domain.FlowFanOutInstance{
		{State: domain.FlowNodeCompleted}, {State: domain.FlowNodeCompleted},
	}
	assert.False(t, sameIdentity(freeze, node), "two ran instances cannot fill a zero-instance declaration")
	assert.True(t, store.IdentityOfFreeze(freeze, 2).SameAs(store.IdentityOfCheckpoint(node)))
}

// A component that cannot be parsed must not compare equal to a parsed one, and
// must only match an identical blob. Failing safe means re-running.
func TestIdentityUnparseableComponentOnlyMatchesItself(t *testing.T) {
	freeze, node := identityFixture()
	node.BudgetJSON = json.RawMessage(`{not json`)
	assert.False(t, sameIdentity(freeze, node))

	freeze.BudgetJSON = json.RawMessage(`{not json`)
	assert.True(t, sameIdentity(freeze, node), "an identical unparseable blob is determinately equal")

	freeze.BudgetJSON = json.RawMessage(`{also not json`)
	assert.False(t, sameIdentity(freeze, node))
}

// Handle and task index name the task; they are not what it ran under, and a new
// revision may renumber them.
func TestIdentityIgnoresHandleAndIndex(t *testing.T) {
	freeze, node := identityFixture()
	freeze.TaskIndex, node.TaskIndex = 7, 2
	freeze.Handle, node.Handle = "writer-renamed", "writer-renamed"
	assert.True(t, sameIdentity(freeze, node))
}
