package goaleval

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/artifacts"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
)

const (
	defaultGoalRunes    = 800  // ~200 token
	defaultWindowRunes  = 4000 // ~1000 token per message, two messages ~2000 token
	defaultExcerptHead  = 2000 // bytes per artifact head
	defaultExcerptTotal = 6000 // ~1500 token total excerpts
)

// SessionAssembler is the real read-only evidence adapter. It reads terminal
// facts and a bounded session window from the Session database (SELECT only) and
// bounded, redacted artifact head excerpts from the workspace. It writes nothing.
type SessionAssembler struct {
	Sessions     *sessionstore.Manager
	GoalRunes    int
	WindowRunes  int
	ExcerptHead  int
	ExcerptTotal int
}

func (a *SessionAssembler) goalRunes() int {
	if a.GoalRunes > 0 {
		return a.GoalRunes
	}
	return defaultGoalRunes
}

func (a *SessionAssembler) windowRunes() int {
	if a.WindowRunes > 0 {
		return a.WindowRunes
	}
	return defaultWindowRunes
}

func (a *SessionAssembler) excerptHead() int {
	if a.ExcerptHead > 0 {
		return a.ExcerptHead
	}
	return defaultExcerptHead
}

func (a *SessionAssembler) excerptTotal() int {
	if a.ExcerptTotal > 0 {
		return a.ExcerptTotal
	}
	return defaultExcerptTotal
}

// Assemble builds the bounded evidence window for a Commitment's latest
// Assignment. Every read is SELECT-only; the settled Run supplies the frozen tool
// policy whose RedactPatterns sanitize content excerpts.
func (a *SessionAssembler) Assemble(ctx context.Context, run *domain.AgentRun, c domain.Commitment, asg domain.Assignment) (Evidence, error) {
	db, err := a.Sessions.OpenSession(ctx, asg.SessionID)
	if err != nil {
		return Evidence{}, err
	}
	ev := Evidence{
		GoalDigest: c.AcceptanceDigest,
		GoalText:   boundRunes(c.Acceptance, a.goalRunes()),
		Facts: domain.GoalEvalFacts{
			VerdictHandles:          map[string]domain.AcceptanceResult{},
			SubmitResultAssignments: map[string]bool{},
			ArtifactRefs:            map[string]bool{},
		},
	}
	redact := compileRedact(run.EffectiveConfig)

	var refs []domain.ArtifactReference
	switch asg.Target.Kind {
	case "flow":
		if err := a.flowFacts(ctx, db, asg.Target.ID, &ev); err != nil {
			return Evidence{}, err
		}
	case "run":
		repo := &store.RunRepo{DB: db}
		r, err := repo.Get(ctx, asg.Target.ID)
		if err != nil {
			return Evidence{}, err
		}
		ev.Terminal = r.Status.Terminal()
		errCode := ""
		if r.ErrorCode != nil {
			errCode = *r.ErrorCode
		}
		ev.TerminalFacts = fmt.Sprintf("run status=%s error_code=%s", r.Status, errCode)
	case "delegation":
		refs, err = a.delegationFacts(ctx, db, asg, &ev)
		if err != nil {
			return Evidence{}, err
		}
	default:
		return Evidence{}, store.ErrInvalidTarget
	}

	ev.SessionWindow = a.sessionWindow(ctx, db, asg.SessionID)
	ev.ContentExcerpts, ev.ArtifactContentDigests = a.excerpts(ctx, db, asg.SessionID, refs, redact)
	return ev, nil
}

func (a *SessionAssembler) flowFacts(ctx context.Context, db *sql.DB, runID string, ev *Evidence) error {
	repo := &store.AgentFlowRunRepo{DB: db}
	run, err := repo.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	nodes, err := repo.ListNodes(ctx, runID)
	if err != nil {
		return err
	}
	ev.Terminal = run.State.Terminal()
	var b strings.Builder
	if run.Acceptance != nil {
		fmt.Fprintf(&b, "acceptance summary: total=%d holds=%d doesNotHold=%d unverified=%d\n",
			run.Acceptance.Total, run.Acceptance.Holds, run.Acceptance.DoesNotHold, run.Acceptance.Unverified)
	}
	for _, n := range nodes {
		if n.ErrorCode != "" {
			fmt.Fprintf(&b, "node %s error_code=%s\n", n.Handle, n.ErrorCode)
		}
		if len(n.Acceptance) > 0 {
			verdict := domain.AcceptanceResultFromVerdict(n.AcceptanceVerdict)
			ev.Verdicts = append(ev.Verdicts, verdict)
			ev.Facts.VerdictHandles[n.Handle] = verdict
			if verdict == domain.AcceptanceDoesNotHold {
				ev.Facts.AnyDoesNotHold = true
			}
			fmt.Fprintf(&b, "node %s verdict=%s\n", n.Handle, verdict)
		}
	}
	ev.TerminalFacts = boundRunes(b.String(), 6000)
	return nil
}

func (a *SessionAssembler) delegationFacts(ctx context.Context, db *sql.DB, asg domain.Assignment, ev *Evidence) ([]domain.ArtifactReference, error) {
	repo := &store.DelegationRepo{DB: db}
	inspection, err := repo.Inspect(ctx, asg.Target.ID)
	if err != nil {
		return nil, err
	}
	var latest *domain.DelegationAttemptSummary
	for i := range inspection.Items {
		for j := range inspection.Items[i].Attempts {
			attempt := &inspection.Items[i].Attempts[j]
			if attempt.AttemptID == "" {
				continue
			}
			if latest == nil || attempt.Generation >= latest.Generation {
				latest = attempt
			}
		}
	}
	if latest == nil {
		return nil, nil
	}
	ev.Terminal = latest.Status.Terminal()
	if latest.Result == nil {
		ev.TerminalFacts = fmt.Sprintf("delegation status=%s (no submit_result)", latest.Status)
		return nil, nil
	}
	res := latest.Result
	ev.SubmitBlocker = string(res.Blocker)
	ev.Facts.SubmitResultAssignments[asg.ID] = true
	ev.TerminalFacts = boundRunes(fmt.Sprintf("submit_result status=%s blocker=%s summary=%s", res.Status, res.Blocker, res.Summary), 6000)
	for _, ref := range res.ArtifactRefs {
		ev.Facts.ArtifactRefs[ref.Name] = true
	}
	return res.ArtifactRefs, nil
}

func (a *SessionAssembler) sessionWindow(ctx context.Context, db *sql.DB, sessionID string) string {
	user := latestMessageText(ctx, db, sessionID, "user", a.windowRunes())
	assistant := latestMessageText(ctx, db, sessionID, "assistant", a.windowRunes())
	return "user: " + user + "\nassistant: " + assistant
}

func latestMessageText(ctx context.Context, db *sql.DB, sessionID, role string, maxRunes int) string {
	rows, err := db.QueryContext(ctx, `
		SELECT p.payload_json FROM messages m JOIN message_parts p ON p.message_id = m.id
		WHERE m.session_id = ? AND m.role = ? AND p.block_kind = 'text'
		ORDER BY m.created_at DESC, m.id DESC, p.ordinal ASC LIMIT 8`, sessionID, role)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var payload string
		if rows.Scan(&payload) != nil {
			continue
		}
		var block domain.ContentBlock
		if json.Unmarshal([]byte(payload), &block) == nil && block.Kind == domain.ContentText {
			b.WriteString(block.Text)
		}
	}
	return boundRunes(b.String(), maxRunes)
}

func (a *SessionAssembler) excerpts(ctx context.Context, db *sql.DB, sessionID string, refs []domain.ArtifactReference, redact []*regexp.Regexp) (string, []string) {
	if len(refs) == 0 {
		return "", nil
	}
	sessionPath, err := a.Sessions.SessionPath(sessionID)
	if err != nil {
		return "", nil
	}
	svc := &artifacts.Service{DB: db, Root: filepath.Join(sessionPath, "artifacts")}
	var b strings.Builder
	var digests []string
	total := 0
	for _, ref := range refs {
		if total >= a.excerptTotal() {
			break
		}
		_, data, err := svc.ReadForSession(ctx, ref.ArtifactID, sessionID)
		if err != nil {
			continue
		}
		head := data
		if len(head) > a.excerptHead() {
			head = head[:a.excerptHead()]
		}
		excerpt := boundRunes(redactText(string(head), redact), a.excerptTotal()-total)
		total += len([]rune(excerpt))
		fmt.Fprintf(&b, "artifact:%s\n%s\n", ref.Name, excerpt)
		sum := sha256.Sum256([]byte(excerpt))
		digests = append(digests, hex.EncodeToString(sum[:]))
	}
	return b.String(), digests
}

func compileRedact(effectiveConfig json.RawMessage) []*regexp.Regexp {
	var eff domain.EffectiveRunConfig
	if json.Unmarshal(effectiveConfig, &eff) != nil {
		return nil
	}
	var tp domain.ToolPolicyConfig
	if json.Unmarshal(eff.ToolPolicy.Config, &tp) != nil {
		return nil
	}
	var out []*regexp.Regexp
	for _, pattern := range tp.RedactPatterns {
		if re, err := regexp.Compile(pattern); err == nil {
			out = append(out, re)
		}
	}
	return out
}

func redactText(s string, res []*regexp.Regexp) string {
	for _, re := range res {
		s = re.ReplaceAllString(s, "[REDACTED]")
	}
	return s
}

func boundRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
