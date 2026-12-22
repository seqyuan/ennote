package store

// A fork's inheritance gate: which completed checkpoints a run frozen under another
// revision may carry. Kept apart from agent_flow_fork.go so the comparison can be
// tested without a database.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// FrozenTaskIdentity is what a task's checkpoint was produced under: the Hero
// revision, its full frozen definition (which carries the model binding), the
// pinned Skill content, the resolved goal, the budget ceiling, the acceptance
// clauses, and the scheduler class.
//
// A fork may carry a completed checkpoint into a run frozen under a different
// revision only when this identity is unchanged. Carrying it across a change would
// make the new run claim work it did not do under its own configuration — the same
// reason fork already refuses vars/inputs overrides.
//
// Comparison is semantic, not byte-wise: the JSON components contain maps whose
// serialization order is not stable, so each is canonicalized before digesting.
// A component that cannot be parsed is digested as raw bytes under a distinct
// prefix, so it can only ever match an identical blob — never a parsed one. When
// equality cannot be established the answer is "different", which re-runs the task:
// re-running is wasteful, carrying wrong provenance is not recoverable.
type FrozenTaskIdentity struct {
	HeroVersionID    string
	SkillsDigest     string
	HeroDigest       string
	GoalDigest       string
	BudgetDigest     string
	AcceptanceDigest string
	ReadOnly         bool
	Optional         bool
	Writes           []string
	FanOutCount      int
}

// IdentityOfCheckpoint reads the identity a persisted checkpoint was produced
// under. Its fan-out count is the number of instances it actually ran.
func IdentityOfCheckpoint(node *domain.RunAgentFlowNode) FrozenTaskIdentity {
	// freeze writes `[]` for no acceptance clause, never null; a nil slice here
	// must canonicalize the same way or every clause-free task would look changed.
	acceptance := node.Acceptance
	if len(acceptance) == 0 {
		acceptance = []domain.FlowAcceptance{}
	}
	acceptanceJSON, err := json.Marshal(acceptance)
	if err != nil {
		acceptanceJSON = nil
	}
	return FrozenTaskIdentity{
		HeroVersionID:    node.HeroVersionID,
		SkillsDigest:     skillsDigest(node.FrozenSkills),
		HeroDigest:       canonicalJSONDigest(node.HeroDefinitionJSON),
		GoalDigest:       node.GoalDigest,
		BudgetDigest:     canonicalJSONDigest(node.BudgetJSON),
		AcceptanceDigest: canonicalJSONDigest(acceptanceJSON),
		ReadOnly:         node.ReadOnly,
		Optional:         node.Optional,
		Writes:           sortedCopy(node.Writes),
		FanOutCount:      len(node.FanOutInstances),
	}
}

// IdentityOfFreeze reads the identity a fresh freeze declares. fanOutCount comes
// from the definition plus the frozen inputs: freeze does not populate per-instance
// state, so the caller resolves it.
func IdentityOfFreeze(f FlowNodeFreeze, fanOutCount int) FrozenTaskIdentity {
	return FrozenTaskIdentity{
		HeroVersionID:    f.HeroVersionID,
		SkillsDigest:     skillsDigest(f.Skills),
		HeroDigest:       canonicalJSONDigest(f.HeroDefinitionJSON),
		GoalDigest:       f.GoalDigest,
		BudgetDigest:     canonicalJSONDigest(f.BudgetJSON),
		AcceptanceDigest: canonicalJSONDigest(f.AcceptanceJSON),
		ReadOnly:         f.ReadOnly,
		Optional:         f.Optional,
		Writes:           sortedCopy(f.Writes),
		FanOutCount:      fanOutCount,
	}
}

// SameAs reports whether two identities are equal in every component. Handle and
// task index are deliberately absent: they name the task, they are not what it ran
// under, and a new revision may renumber them.
func (a FrozenTaskIdentity) SameAs(b FrozenTaskIdentity) bool {
	if a.HeroVersionID != b.HeroVersionID ||
		a.SkillsDigest != b.SkillsDigest ||
		a.HeroDigest != b.HeroDigest ||
		a.GoalDigest != b.GoalDigest ||
		a.BudgetDigest != b.BudgetDigest ||
		a.AcceptanceDigest != b.AcceptanceDigest ||
		a.ReadOnly != b.ReadOnly ||
		a.Optional != b.Optional ||
		a.FanOutCount != b.FanOutCount {
		return false
	}
	if len(a.Writes) != len(b.Writes) {
		return false
	}
	for i := range a.Writes {
		if a.Writes[i] != b.Writes[i] {
			return false
		}
	}
	return true
}

// skillsDigest canonicalizes the pinned Skill set. NormalizeFrozenSkills dedupes
// but preserves order, and a set's order is not part of what the task ran under.
func skillsDigest(refs domain.FrozenSkillRefs) string {
	normalized, err := domain.NormalizeFrozenSkills(refs)
	if err != nil {
		return "invalid:" + string(mustJSON(refs))
	}
	pairs := make([]string, 0, len(normalized))
	for _, ref := range normalized {
		pairs = append(pairs, ref.ID+"@"+ref.Digest)
	}
	sort.Strings(pairs)
	return digestBytes(mustJSON(pairs))
}

// canonicalJSONDigest re-marshals through a generic value, which sorts object keys,
// so two encodings of the same document digest identically.
func canonicalJSONDigest(raw json.RawMessage) string {
	if len(raw) == 0 {
		return digestBytes([]byte("null"))
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return "raw:" + digestBytes(raw)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "raw:" + digestBytes(raw)
	}
	return digestBytes(encoded)
}

func digestBytes(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func mustJSON(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		return []byte("unencodable")
	}
	return encoded
}

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}
