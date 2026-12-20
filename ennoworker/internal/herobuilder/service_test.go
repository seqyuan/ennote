package herobuilder

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validDocument(handle string) *heroesource.Document {
	return &heroesource.Document{
		SchemaVersion: 1, Handle: handle, Name: "Reviewer", Description: "Reviews a change",
		Icon: "bot", Color: "neutral",
		Model:             heroesource.ModelBinding{Ref: "provider/model", ThinkingEffort: domain.ThinkingDefault, Fallbacks: []string{}},
		Skills:            []heroesource.SkillBinding{},
		Authority:         heroesource.AuthorityReadOnly,
		PermissionCeiling: domain.PermissionDiscuss,
		AllowedTools:      []string{"read"},
		Context: heroesource.ContextPolicy{DefaultMode: domain.HeroContextRoom,
			AllowedModes: []domain.HeroContextMode{domain.HeroContextRoom}, OwnExecutionContinuity: domain.HeroContinuityNone},
		Delegation: heroesource.DelegationPolicy{Admission: domain.DelegationAutoWithinBudget,
			AllowedCallerKinds: []string{"host"}, AllowedStrategies: []string{"single"},
			MaxInvocationsPerParentRun: 1, MaxConcurrentInstances: 1,
			BudgetCeiling: heroesource.DelegationBudgetCeiling{MaxModelCalls: 1, MaxToolCalls: 1, MaxTotalTokens: 1000, MaxOutputTokens: 1000, MaxWallTimeMS: 1000}},
		OutputContract: "text-v1", MaxLoopIterations: 8, Prompt: "Do the work.",
	}
}

// stubResponse marshals the {message, document} shape the SKILL prompt forces.
func stubResponse(t *testing.T, message string, document *heroesource.Document) string {
	t.Helper()
	encoded, err := json.Marshal(struct {
		Message  string                `json:"message"`
		Document *heroesource.Document `json:"document,omitempty"`
	}{Message: message, Document: document})
	require.NoError(t, err)
	return string(encoded)
}

func newService(t *testing.T, response string) (*Service, *globalsource.Store) {
	t.Helper()
	store := &globalsource.Store{HomeDir: t.TempDir()}
	service := &Service{
		Sources: store,
		Completer: CompleteFunc(func(context.Context, string, string, string) (string, error) {
			return response, nil
		}),
	}
	return service, store
}

func codes(diagnostics []Diagnostic) []string {
	out := make([]string, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		out = append(out, diagnostic.Code)
	}
	return out
}

func TestSendProducesPendingProposalAndSupersedesOnRefine(t *testing.T) {
	service, _ := newService(t, stubResponse(t, "Drafted a reviewer.", validDocument("reviewer")))
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)

	thread, err = service.Send(context.Background(), thread.ID, "model-1", "make a reviewer", nil)
	require.NoError(t, err)
	require.NotNil(t, thread.Proposal)
	assert.Equal(t, "pending", thread.Proposal.Status)
	assert.Equal(t, "reviewer", thread.Proposal.Document.Handle)
	assert.Empty(t, thread.Proposal.Diagnostics)
	require.Len(t, thread.Messages, 2)
	assert.Equal(t, 1, thread.Messages[0].Ordinal)
	assert.Equal(t, "user", thread.Messages[0].Role)
	assert.Equal(t, 2, thread.Messages[1].Ordinal)
	assert.Equal(t, "assistant", thread.Messages[1].Role)
	firstProposal := thread.Proposal.ID

	thread, err = service.Send(context.Background(), thread.ID, "model-1", "make it stricter", nil)
	require.NoError(t, err)
	require.NotNil(t, thread.Proposal)
	assert.NotEqual(t, firstProposal, thread.Proposal.ID)
	assert.Len(t, thread.Messages, 4)
}

func TestSendInvalidJSONKeepsUserMessageAndPriorProposal(t *testing.T) {
	store := &globalsource.Store{HomeDir: t.TempDir()}
	responses := []string{stubResponse(t, "First draft.", validDocument("reviewer")), "this is not json"}
	call := 0
	service := &Service{Sources: store, Completer: CompleteFunc(func(context.Context, string, string, string) (string, error) {
		response := responses[call]
		call++
		return response, nil
	})}
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "first", nil)
	require.NoError(t, err)
	goodProposal := thread.Proposal.ID

	_, err = service.Send(context.Background(), thread.ID, "model-1", "second", nil)
	require.Error(t, err)

	// The failed turn's user message is persisted; the last good proposal survives.
	thread, err = service.GetThread(context.Background(), thread.ID)
	require.NoError(t, err)
	assert.Len(t, thread.Messages, 3)
	require.NotNil(t, thread.Proposal)
	assert.Equal(t, goodProposal, thread.Proposal.ID)
}

func TestSendMessageOnlyReplyHasNoProposal(t *testing.T) {
	service, _ := newService(t, stubResponse(t, "What should it review?", nil))
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "make a hero", nil)
	require.NoError(t, err)
	assert.Nil(t, thread.Proposal)
	assert.Len(t, thread.Messages, 2)
}

func TestClarifyingTurnKeepsTheLastDraft(t *testing.T) {
	store := &globalsource.Store{HomeDir: t.TempDir()}
	responses := []string{stubResponse(t, "Draft.", validDocument("reviewer")), stubResponse(t, "What should it review?", nil)}
	call := 0
	service := &Service{Sources: store, Completer: CompleteFunc(func(context.Context, string, string, string) (string, error) {
		response := responses[call]
		call++
		return response, nil
	})}
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "first", nil)
	require.NoError(t, err)
	require.NotNil(t, thread.Proposal)
	draftID := thread.Proposal.ID

	// A clarifying question advances the conversation but must not wipe the draft.
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "clarify", nil)
	require.NoError(t, err)
	require.NotNil(t, thread.Proposal, "a clarifying turn keeps the last good draft visible")
	assert.Equal(t, draftID, thread.Proposal.ID)
	assert.Len(t, thread.Messages, 4)
}

func TestSendInvalidDocumentBlocksContinue(t *testing.T) {
	document := validDocument("reviewer")
	document.Prompt = "" // ValidateForWrite rejects an empty prompt
	service, _ := newService(t, stubResponse(t, "Draft.", document))
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "go", nil)
	require.NoError(t, err)
	require.NotNil(t, thread.Proposal)
	assert.Contains(t, codes(thread.Proposal.Diagnostics), "document_invalid")
}

func TestSendEmptyAllowlistBlocksContinue(t *testing.T) {
	document := validDocument("reviewer")
	document.AllowedTools = []string{}
	service, _ := newService(t, stubResponse(t, "Draft.", document))
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "go", nil)
	require.NoError(t, err)
	assert.Contains(t, codes(thread.Proposal.Diagnostics), "tools_empty")
}

func TestSendActiveHandleCollisionIsSuffixed(t *testing.T) {
	service, store := newService(t, stubResponse(t, "Draft.", validDocument("reviewer")))
	_, _, err := store.CreateHero(validDocument("reviewer"))
	require.NoError(t, err)

	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "go", nil)
	require.NoError(t, err)
	assert.Equal(t, "reviewer-2", thread.Proposal.Document.Handle)
	assert.Contains(t, codes(thread.Proposal.ReportedDiagnostics), "handle_suffixed")
	assert.Empty(t, thread.Proposal.Diagnostics)
}

func TestSendArchivedHandleCollisionKeepsHandleAndWarns(t *testing.T) {
	service, store := newService(t, stubResponse(t, "Draft.", validDocument("reviewer")))
	_, _, err := store.CreateHero(validDocument("reviewer"))
	require.NoError(t, err)
	require.NoError(t, store.ArchiveHero("reviewer"))

	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "go", nil)
	require.NoError(t, err)
	assert.Equal(t, "reviewer", thread.Proposal.Document.Handle)
	assert.Contains(t, codes(thread.Proposal.ReportedDiagnostics), "handle_archived_collision")
}

func TestSendNonASCIINameBlocksHandleInvalid(t *testing.T) {
	document := validDocument("!!!")
	document.Name = "代码审查"
	document.Handle = "无效"
	service, _ := newService(t, stubResponse(t, "Draft.", document))
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "go", nil)
	require.NoError(t, err)
	assert.Contains(t, codes(thread.Proposal.Diagnostics), "handle_invalid")
}

func TestSendOverridesModelRef(t *testing.T) {
	service, _ := newService(t, stubResponse(t, "Draft.", validDocument("reviewer")))
	service.ResolveRef = func(context.Context, string) (string, error) { return "provider/the-model", nil }
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "go", nil)
	require.NoError(t, err)
	assert.Equal(t, "provider/the-model", thread.Proposal.Document.Model.Ref)
	assert.Contains(t, codes(thread.Proposal.ReportedDiagnostics), "model_ref_overridden")
}

func TestSendRaisesDiscussCeilingForAWritingHero(t *testing.T) {
	document := validDocument("implementer")
	document.Authority = heroesource.AuthorityWriteWorkspace
	document.PermissionCeiling = domain.PermissionDiscuss
	document.AllowedTools = []string{"read", "write"}
	service, _ := newService(t, stubResponse(t, "Draft.", document))
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "go", nil)
	require.NoError(t, err)
	// A write_workspace Hero under discuss could never write; the server raises
	// it to ask (never auto) and reports the adjustment.
	assert.Equal(t, domain.PermissionAsk, thread.Proposal.Document.PermissionCeiling)
	assert.Contains(t, codes(thread.Proposal.ReportedDiagnostics), "ceiling_adjusted")
	assert.Empty(t, thread.Proposal.Diagnostics)
}

func TestSendStripsUnsupportedFields(t *testing.T) {
	document := validDocument("reviewer")
	document.AcceptanceKinds = []string{"exists"}
	document.ReportContract = &domain.HeroReportContract{Version: domain.HeroReportContractV1, SummaryMaxBytes: 100}
	service, _ := newService(t, stubResponse(t, "Draft.", document))
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "go", nil)
	require.NoError(t, err)
	assert.Nil(t, thread.Proposal.Document.ReportContract)
	assert.Empty(t, thread.Proposal.Document.AcceptanceKinds)
	assert.Contains(t, codes(thread.Proposal.ReportedDiagnostics), "unsupported_field_stripped")
}

func TestSendCompletionTimeout(t *testing.T) {
	original := completionTimeout
	completionTimeout = 20 * time.Millisecond
	defer func() { completionTimeout = original }()
	store := &globalsource.Store{HomeDir: t.TempDir()}
	service := &Service{Sources: store, Completer: CompleteFunc(func(ctx context.Context, _, _, _ string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})}
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	_, err = service.Send(context.Background(), thread.ID, "model-1", "go", nil)
	require.Error(t, err)
	// The user message survives the timeout.
	thread, err = service.GetThread(context.Background(), thread.ID)
	require.NoError(t, err)
	assert.Len(t, thread.Messages, 1)
}

func TestSendPublishReportUnavailableWhenNil(t *testing.T) {
	service, _ := newService(t, stubResponse(t, "Draft.", validDocument("reviewer")))
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	thread, err = service.Send(context.Background(), thread.ID, "model-1", "go", nil)
	require.NoError(t, err)
	assert.NotEmpty(t, thread.Proposal.PublishDiagnosticsUnavailable)
	assert.Empty(t, thread.Proposal.PublishDiagnostics)
}

func TestThreadLifecycleAndMissingThread(t *testing.T) {
	service, _ := newService(t, stubResponse(t, "Draft.", validDocument("reviewer")))
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)

	loaded, err := service.GetThread(context.Background(), thread.ID)
	require.NoError(t, err)
	assert.Equal(t, thread.ID, loaded.ID)

	_, err = service.GetThread(context.Background(), "00000000-0000-0000-0000-000000000000")
	require.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, service.DeleteThread(context.Background(), thread.ID))
	// Delete is idempotent.
	require.NoError(t, service.DeleteThread(context.Background(), thread.ID))
	_, err = service.GetThread(context.Background(), thread.ID)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestBuilderThreadsAreNotHeroes(t *testing.T) {
	service, store := newService(t, stubResponse(t, "Draft.", validDocument("reviewer")))
	_, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	heroes, err := store.ListHeroes()
	require.NoError(t, err)
	assert.Empty(t, heroes)
}

func TestGCKeepsOnlyTheMostRecentThreads(t *testing.T) {
	service, _ := newService(t, stubResponse(t, "Draft.", validDocument("reviewer")))
	ids := make([]string, 0, maxThreads+3)
	for i := 0; i < maxThreads+3; i++ {
		thread, err := service.CreateThread(context.Background())
		require.NoError(t, err)
		ids = append(ids, thread.ID)
		// Distinct updatedAt so GC ordering is deterministic.
		time.Sleep(2 * time.Millisecond)
	}
	entries, err := os.ReadDir(service.builderRoot())
	require.NoError(t, err)
	assert.Len(t, entries, maxThreads)
	// The newest survives; the oldest was collected.
	_, err = service.GetThread(context.Background(), ids[len(ids)-1])
	require.NoError(t, err)
	_, err = service.GetThread(context.Background(), ids[0])
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestSlugifyHandle(t *testing.T) {
	assert.Equal(t, "code-reviewer", SlugifyHandle("Code Reviewer"))
	assert.Equal(t, "hero-123", SlugifyHandle("123"))
	assert.Equal(t, "", SlugifyHandle("代码审查"))
	assert.Equal(t, "", SlugifyHandle(""))
	assert.True(t, heroesource.ValidHandle(SlugifyHandle("A Very Long Name That Exceeds The Handle Limit For Sure")))
	assert.False(t, strings.Contains(SlugifyHandle("A Very Long Name That Exceeds The Handle Limit For Sure"), " "))
}

func TestConcurrentSendsDoNotCorruptTheThread(t *testing.T) {
	service, _ := newService(t, stubResponse(t, "Draft.", validDocument("reviewer")))
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	// Two tabs resuming one id, or a double-submit: without a per-thread lock both
	// append the same ordinal and the continuity check bricks the thread.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = service.Send(context.Background(), thread.ID, "model-1", "go", nil)
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	after, err := service.GetThread(context.Background(), thread.ID)
	require.NoError(t, err, "the thread must stay readable after concurrent sends")
	require.Len(t, after.Messages, 4)
	for i, message := range after.Messages {
		assert.Equal(t, i+1, message.Ordinal)
	}
}

func TestSendRequiresModelAndInstruction(t *testing.T) {
	service, _ := newService(t, stubResponse(t, "Draft.", validDocument("reviewer")))
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	_, err = service.Send(context.Background(), thread.ID, "", "go", nil)
	require.Error(t, err)
	_, err = service.Send(context.Background(), thread.ID, "model-1", "  ", nil)
	require.Error(t, err)
}

func TestSendUnavailableCompleter(t *testing.T) {
	store := &globalsource.Store{HomeDir: t.TempDir()}
	service := &Service{Sources: store}
	thread, err := service.CreateThread(context.Background())
	require.NoError(t, err)
	_, err = service.Send(context.Background(), thread.ID, "model-1", "go", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unavailable")
}
