// Package goaleval is the goal evaluator shadow slice: a read-only management-plane
// judgment that runs after a Run settles. It reads bounded evidence, makes one
// zero-tool, non-thinking model call, and writes only the Commitment's last_eval
// column. It never writes session.db execution facts, never rewrites a verdict,
// never dispatches, and never injects a continuation (that is Stage 2, gated on
// the evidence this slice generates).
package goaleval

import (
	"context"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/llm"
)

// ProviderFactory builds a provider from a resolved management-plane runtime,
// the same shape compaction uses (compaction.Service.Providers).
type ProviderFactory func(domain.ModelRuntimeSnapshot) (llm.Provider, error)

// Evidence is the bounded, redacted input window plus the resolvable facts the
// validator checks citations against. Every field is read-only; assembling it
// writes nothing.
type Evidence struct {
	Terminal               bool
	GoalDigest             string
	GoalText               string
	TerminalFacts          string
	SessionWindow          string
	ContentExcerpts        string
	Verdicts               []domain.AcceptanceResult
	SubmitBlocker          string
	ArtifactContentDigests []string
	Facts                  domain.GoalEvalFacts
}

// Assembler reads the bounded evidence for a Commitment's Assignment from its
// Session database (SELECT only) and the workspace (read only). The settled Run
// supplies the frozen tool policy used to redact content excerpts. The real
// adapter is wired at startup; tests inject a fake.
type Assembler interface {
	Assemble(ctx context.Context, run *domain.AgentRun, c domain.Commitment, a domain.Assignment) (Evidence, error)
}

// RuntimeResolver resolves the management-plane model runtime for an evaluation,
// reusing the configured compaction model profile (falling back to the settled
// Run's initial runtime). No project data-label gate is fabricated here.
type RuntimeResolver interface {
	Resolve(ctx context.Context, run *domain.AgentRun) (domain.ModelRuntimeSnapshot, error)
}
