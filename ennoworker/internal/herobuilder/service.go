// Package herobuilder is the conversational authoring surface for creating a
// Worker-global Hero. It mirrors the Graph Builder's synchronous authoring RPC
// (one POST = one model round trip + one validated proposal), with two
// differences that follow from creating a brand-new object rather than editing
// an existing one:
//
//   - A thread is keyed by a creation-thread id, not a handle: the Hero does not
//     exist yet and its handle is mutable and collision-prone during drafting.
//   - A proposal is a full PortableHeroDocument draft, and there is no apply
//     endpoint. "Continue configuration" is a client-side handoff that seeds the
//     Hero editor's unsaved-draft flow; the author still presses Create, so the
//     one existing creation authority (POST /v1/global-heroes) is never bypassed.
//
// Threads are file-backed under agents/heroes/.builder/<threadID>/. The leading
// dot keeps them out of the Hero catalog (objectIDPattern rejects dot-names),
// the same isolation the .archive directory uses. No SQL, no migration.
package herobuilder

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
)

//go:embed skill/SKILL.md
var skillPrompt string

// Completer is the same single-shot completion contract the Graph Builder uses.
// The production implementation resolves a local model profile + provider and
// streams text; nothing here depends on a cloud service.
type Completer interface {
	Complete(ctx context.Context, modelProfileID, systemPrompt, userPrompt string) (string, error)
}

// CompleteFunc adapts a function to Completer.
type CompleteFunc func(ctx context.Context, modelProfileID, systemPrompt, userPrompt string) (string, error)

func (f CompleteFunc) Complete(ctx context.Context, modelProfileID, systemPrompt, userPrompt string) (string, error) {
	return f(ctx, modelProfileID, systemPrompt, userPrompt)
}

// Diagnostic is one reader-facing finding. Code is a stable machine key the UI
// wraps in translated copy; Message is the detail (often a field path from
// ValidateForWrite) appended after it.
type Diagnostic struct {
	Code    string `json:"code"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

type Message struct {
	ID        string    `json:"id"`
	ThreadID  string    `json:"threadId"`
	Ordinal   int       `json:"ordinal"`
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"createdAt"`
}

// Proposal is a full Hero draft. Diagnostics block "Continue configuration";
// ReportedDiagnostics and the publish report never block — they inform. This is
// the same two-tier split the Graph Builder uses for Apply vs. publish.
type Proposal struct {
	ID                            string                `json:"id"`
	ThreadID                      string                `json:"threadId"`
	Document                      *heroesource.Document `json:"document"`
	Summary                       string                `json:"summary"`
	Status                        string                `json:"status"`
	Diagnostics                   []Diagnostic          `json:"diagnostics"`
	ReportedDiagnostics           []Diagnostic          `json:"reportedDiagnostics,omitempty"`
	PublishDiagnostics            []Diagnostic          `json:"publishDiagnostics,omitempty"`
	PublishDiagnosticsUnavailable string                `json:"publishDiagnosticsUnavailable,omitempty"`
	CreatedAt                     time.Time             `json:"createdAt"`
}

type Thread struct {
	ID             string    `json:"id"`
	ModelProfileID string    `json:"modelProfileId,omitempty"`
	Messages       []Message `json:"messages"`
	Proposal       *Proposal `json:"proposal,omitempty"`
}

// Service is file-backed only. ResolveRef maps the generating model profile to
// the portable ref the editor's catalog uses (providerId/modelName); the model
// must not choose the author's model. PublishReport reports the publish verdict
// without gating Continue; nil leaves every proposal's publish report
// "unavailable" rather than silently claiming the draft is publishable.
type Service struct {
	Sources       *globalsource.Store
	Completer     Completer
	ResolveRef    func(ctx context.Context, modelProfileID string) (string, error)
	PublishReport func(ctx context.Context, document *heroesource.Document) ([]Diagnostic, string)
	// threadLocks serializes read-modify-write per thread. Without it, two
	// concurrent Sends (two tabs resuming one id, or a double-submit) both append
	// the same ordinal, and readMessages' continuity check then rejects the thread
	// forever. The UI busy gate hides this from one panel but does not prevent it.
	threadLocks sync.Map // threadID -> *sync.Mutex
	// gcLock serializes CreateThread's create+GC so two creates cannot collect
	// against each other's half-written state.
	gcLock sync.Mutex
}

// lockThread takes the per-thread mutex and returns its unlock.
func (s *Service) lockThread(id string) func() {
	value, _ := s.threadLocks.LoadOrStore(id, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// completionTimeout bounds one model round trip. The Graph Builder does not wrap
// its completion; a full-document draft is a larger ask, so a hung provider must
// not pin the request forever. A package variable so tests can shorten it.
var completionTimeout = 120 * time.Second

// maxThreads caps retained creation threads (mirrors Qoder's <=8 drafts). GC ran
// at CreateThread keeps the oldest from accumulating; no background task.
const maxThreads = 8

// CreateThread opens a new empty creation thread and GCs the oldest beyond the
// cap. The id is an authoring artifact id, never a business entity id.
func (s *Service) CreateThread(ctx context.Context) (*Thread, error) {
	if s.Sources == nil {
		return nil, fmt.Errorf("Hero source store is unavailable")
	}
	s.gcLock.Lock()
	defer s.gcLock.Unlock()
	id := uuid.NewString()
	if err := s.ensureThreadDir(id); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if err := s.writeThreadMetadata(id, threadMetadata{SchemaVersion: 1, ID: id, CreatedAt: now, UpdatedAt: now}); err != nil {
		return nil, err
	}
	if err := s.gcThreads(id); err != nil {
		return nil, err
	}
	return &Thread{ID: id, Messages: []Message{}}, nil
}

// GetThread reads a thread; a missing thread answers os.ErrNotExist so the API
// layer can map it to 404.
func (s *Service) GetThread(ctx context.Context, id string) (*Thread, error) {
	if s.Sources == nil {
		return nil, fmt.Errorf("Hero source store is unavailable")
	}
	return s.readThread(id)
}

// DeleteThread removes a thread and its proposals. Idempotent: a missing thread
// is not an error.
func (s *Service) DeleteThread(ctx context.Context, id string) error {
	if s.Sources == nil {
		return fmt.Errorf("Hero source store is unavailable")
	}
	unlock := s.lockThread(id)
	defer unlock()
	return s.removeThreadDir(id)
}

// Send appends the user's instruction, asks the model for a full draft, and
// records a validated proposal. On a parse/completion failure the user message
// is already persisted and the previous pending proposal is left intact, so the
// conversation and the last good draft survive a failed turn.
func (s *Service) Send(ctx context.Context, id, modelProfileID, instruction string, currentDocument *heroesource.Document) (*Thread, error) {
	instruction = strings.TrimSpace(instruction)
	modelProfileID = strings.TrimSpace(modelProfileID)
	if instruction == "" || modelProfileID == "" {
		return nil, fmt.Errorf("modelProfileId and instruction are required")
	}
	if s.Completer == nil {
		return nil, fmt.Errorf("Hero Builder model service is unavailable")
	}
	unlock := s.lockThread(id)
	defer unlock()
	thread, err := s.readThread(id)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	metadata := threadMetadata{SchemaVersion: 1, ID: id, ModelProfileID: modelProfileID, CreatedAt: now, UpdatedAt: now}
	if existing, readErr := s.readThreadMetadata(id); readErr == nil {
		metadata.CreatedAt = existing.CreatedAt
	}
	if err := s.writeThreadMetadata(id, metadata); err != nil {
		return nil, err
	}

	// The draft the author may have hand-edited takes precedence as context; a
	// half-edited document must not block asking the model for help, so an
	// invalid currentDocument is ignored rather than refused.
	contextDoc := currentDocument
	if contextDoc != nil && heroesource.ValidateForWrite(contextDoc) != nil {
		contextDoc = nil
	}
	if contextDoc == nil && thread.Proposal != nil {
		contextDoc = thread.Proposal.Document
	}
	userPrompt := buildUserPrompt(thread.Messages, contextDoc, instruction)

	if err := s.appendMessage(id, Message{ID: uuid.NewString(), ThreadID: id, Ordinal: len(thread.Messages) + 1, Role: "user", Content: instruction, CreatedAt: now}); err != nil {
		return nil, err
	}

	completeCtx, cancel := context.WithTimeout(ctx, completionTimeout)
	defer cancel()
	response, err := s.Completer.Complete(completeCtx, modelProfileID, skillPrompt, userPrompt)
	if err != nil {
		return nil, err
	}
	var output struct {
		Message  string                `json:"message"`
		Document *heroesource.Document `json:"document"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(response)), &output); err != nil {
		return nil, fmt.Errorf("Hero Builder returned invalid JSON: %w", err)
	}
	if strings.TrimSpace(output.Message) == "" {
		return nil, fmt.Errorf("Hero Builder response requires a message")
	}
	if err := s.appendMessage(id, Message{ID: uuid.NewString(), ThreadID: id, Ordinal: len(thread.Messages) + 2, Role: "assistant", Content: output.Message, CreatedAt: time.Now().UTC()}); err != nil {
		return nil, err
	}
	// A message-only reply (the model is clarifying) keeps the last good draft
	// visible while the conversation continues; only a new document supersedes it.
	if output.Document != nil {
		if err := s.supersedePending(id); err != nil {
			return nil, err
		}
		proposal := s.buildProposal(ctx, id, modelProfileID, output.Document, output.Message)
		if err := s.writeProposal(id, proposal); err != nil {
			return nil, err
		}
	}
	return s.readThread(id)
}

// buildProposal normalises the model's draft into something the editor can seed:
// strip fields the form cannot represent, derive/repair the handle, override the
// model ref with the generating model, then validate. Blockers gate Continue;
// everything else is reported.
func (s *Service) buildProposal(ctx context.Context, id, modelProfileID string, document *heroesource.Document, summary string) *Proposal {
	proposal := &Proposal{
		ID: uuid.NewString(), ThreadID: id, Document: document, Summary: summary,
		Status: "pending", Diagnostics: []Diagnostic{}, CreatedAt: time.Now().UTC(),
	}
	report := func(code, field, message string) {
		proposal.ReportedDiagnostics = append(proposal.ReportedDiagnostics, Diagnostic{Code: code, Field: field, Message: message})
	}
	block := func(code, field, message string) {
		proposal.Diagnostics = append(proposal.Diagnostics, Diagnostic{Code: code, Field: field, Message: message})
	}

	// The TS HeroDocument has no acceptanceKinds/reportContract; dropping them
	// silently would violate the "never silently hidden" rule, so report it.
	if len(document.AcceptanceKinds) > 0 {
		document.AcceptanceKinds = nil
		report("unsupported_field_stripped", "acceptanceKinds", "acceptanceKinds is not editable in the Hero form and was removed")
	}
	if document.ReportContract != nil {
		document.ReportContract = nil
		report("unsupported_field_stripped", "reportContract", "reportContract is not editable in the Hero form and was removed")
	}

	// Handle: derive from the name when the model's is invalid, then resolve
	// collisions. An active collision is suffixed deterministically; an archived
	// collision keeps the handle (Create only checks active objects) but warns
	// that restoring the archived Hero would conflict.
	if !heroesource.ValidHandle(document.Handle) {
		derived := SlugifyHandle(document.Name)
		if derived != "" {
			report("handle_derived", "handle", fmt.Sprintf("handle derived from the name: %s", derived))
			document.Handle = derived
		}
	}
	if heroesource.ValidHandle(document.Handle) {
		if active, archived := s.handleCollisions(document.Handle); active {
			suffixed := s.suffixHandle(document.Handle)
			report("handle_suffixed", "handle", fmt.Sprintf("an active Hero already uses %q; renamed to %q", document.Handle, suffixed))
			document.Handle = suffixed
		} else if archived {
			report("handle_archived_collision", "handle", fmt.Sprintf("an archived Hero uses %q; creating is fine, but restoring that archive would conflict", document.Handle))
		}
	} else {
		block("handle_invalid", "handle", "no valid handle could be derived from the name; provide an English name or set the handle, then send again")
	}

	// The model must not pick the author's model: override with the generating
	// profile's portable ref, exactly as the editor's modelOptions spells it.
	if s.ResolveRef != nil {
		if ref, err := s.ResolveRef(ctx, modelProfileID); err == nil && ref != "" {
			if document.Model.Ref != ref {
				report("model_ref_overridden", "model.ref", fmt.Sprintf("model set to the generating model %q", ref))
			}
			document.Model.Ref = ref
		}
	}

	// A write_workspace Hero under the read-only discuss ceiling could never write
	// (discuss refuses mutation tools), so the pairing is self-defeating. Raise it
	// to ask — never auto; that decision stays with the author in the form. The
	// model usually pairs these correctly; this guarantees the invariant even when
	// it does not.
	if document.Authority == heroesource.AuthorityWriteWorkspace && document.PermissionCeiling == domain.PermissionDiscuss {
		document.PermissionCeiling = domain.PermissionAsk
		report("ceiling_adjusted", "permissionCeiling", "a write_workspace Hero cannot run under the read-only discuss ceiling; raised to ask")
	}

	if len(proposal.Diagnostics) == 0 {
		if err := heroesource.ValidateForWrite(document); err != nil {
			block("document_invalid", "", err.Error())
		} else if len(document.AllowedTools) == 0 {
			// An empty allowlist means every tool is allowed (agent.allowsToolName);
			// the form requires at least one, and the Builder must not open a back door.
			block("tools_empty", "allowedTools", "allowedTools is empty, which the Worker reads as every tool allowed; list at least one tool")
		}
	}

	if s.PublishReport != nil {
		publishCtx, cancel := context.WithTimeout(ctx, publishReportTimeout)
		diagnostics, unavailable := s.PublishReport(publishCtx, document)
		cancel()
		proposal.PublishDiagnostics = diagnostics
		proposal.PublishDiagnosticsUnavailable = unavailable
	} else {
		proposal.PublishDiagnosticsUnavailable = "this Worker does not run the publish validator for the Hero Builder, so the draft was not checked against the publish rules"
	}
	return proposal
}

const publishReportTimeout = 5 * time.Second

// handleCollisions reports whether an active and/or archived Hero uses handle.
func (s *Service) handleCollisions(handle string) (active, archived bool) {
	if entries, err := s.Sources.ListHeroes(); err == nil {
		for _, entry := range entries {
			if entry.ID == handle {
				active = true
				break
			}
		}
	}
	if entries, err := s.Sources.ListArchivedHeroes(); err == nil {
		for _, entry := range entries {
			if entry.ID == handle {
				archived = true
				break
			}
		}
	}
	return active, archived
}

// suffixHandle finds the first free <base>-N handle, keeping it within the
// 32-character handle limit.
func (s *Service) suffixHandle(base string) string {
	for n := 2; n < 1000; n++ {
		suffix := fmt.Sprintf("-%d", n)
		stem := base
		if len(stem)+len(suffix) > 32 {
			stem = strings.TrimRight(stem[:32-len(suffix)], "-")
		}
		candidate := stem + suffix
		if !heroesource.ValidHandle(candidate) {
			continue
		}
		if active, _ := s.handleCollisions(candidate); !active {
			return candidate
		}
	}
	return base
}

// buildUserPrompt carries the accumulated context the Graph Builder gets for free
// from graph.yaml: the current draft and the conversation so far. Without it a
// refine turn would lose the author's manual edits and the prior intent.
func buildUserPrompt(messages []Message, currentDoc *heroesource.Document, instruction string) string {
	var builder strings.Builder
	builder.WriteString("Current draft (the author may have edited it by hand):\n")
	if currentDoc != nil {
		encoded, _ := json.MarshalIndent(currentDoc, "", "  ")
		builder.Write(encoded)
	} else {
		builder.WriteString("(none)")
	}
	builder.WriteString("\n\nConversation so far:\n")
	for _, message := range transcriptWindow(messages) {
		builder.WriteString(message.Role)
		builder.WriteString(": ")
		builder.WriteString(message.Content)
		builder.WriteString("\n")
	}
	builder.WriteString("\nUser instruction:\n")
	builder.WriteString(instruction)
	return builder.String()
}

// transcriptWindow keeps the first message (the original intent) plus the most
// recent turns when a conversation grows long, bounding prompt cost.
func transcriptWindow(messages []Message) []Message {
	const limit = 40
	if len(messages) <= limit {
		return messages
	}
	window := make([]Message, 0, limit)
	window = append(window, messages[0])
	window = append(window, messages[len(messages)-(limit-1):]...)
	return window
}

// SlugifyHandle mirrors the editor's slugifyHandle (hero-model.ts): lowercase,
// non-alphanumerics collapsed to hyphens, trimmed, a leading digit prefixed,
// capped at 32. A name with no ASCII letters yields "" so the caller can report
// handle_invalid instead of inventing a handle.
func SlugifyHandle(name string) string {
	var builder strings.Builder
	lastHyphen := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			builder.WriteRune(r)
			lastHyphen = false
		} else if !lastHyphen && builder.Len() > 0 {
			builder.WriteByte('-')
			lastHyphen = true
		}
	}
	slug := strings.Trim(builder.String(), "-")
	if slug == "" {
		return ""
	}
	if slug[0] < 'a' || slug[0] > 'z' {
		slug = "hero-" + slug
	}
	if len(slug) > 32 {
		slug = slug[:32]
	}
	slug = strings.TrimRight(slug, "-")
	if len(slug) >= 2 && slug[0] >= 'a' && slug[0] <= 'z' {
		return slug
	}
	return ""
}
