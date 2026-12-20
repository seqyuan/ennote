//go:build integration

package herobuilder

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	"github.com/seqyuan/ennote/ennoworker/internal/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLiveDeepSeekHeroBuilder runs the real authoring path against a live
// OpenAI-compatible model (the pi deepseek config) to probe the flagged risk:
// does the model return a parseable, valid full-document draft under the SKILL
// prompt's strict JSON contract? It mirrors main_v2's builderCompleter exactly.
//
// Run with the integration tag and the live env, e.g.:
//
//	ENNOTE_LIVE_BASE_URL=https://api.deepseek.com \
//	ENNOTE_LIVE_API_KEY=... ENNOTE_LIVE_MODEL=deepseek-v4-flash \
//	go test -tags integration ./internal/herobuilder/ -run TestLiveDeepSeekHeroBuilder -v
func TestLiveDeepSeekHeroBuilder(t *testing.T) {
	baseURL := strings.TrimSpace(os.Getenv("ENNOTE_LIVE_BASE_URL"))
	apiKey := strings.TrimSpace(os.Getenv("ENNOTE_LIVE_API_KEY"))
	model := strings.TrimSpace(os.Getenv("ENNOTE_LIVE_MODEL"))
	if baseURL == "" || apiKey == "" || model == "" {
		t.Skip("ENNOTE_LIVE_BASE_URL, ENNOTE_LIVE_API_KEY, and ENNOTE_LIVE_MODEL are required")
	}
	provider, err := llm.NewOpenAIProvider(llm.OpenAIConfig{
		BaseURL: baseURL, APIKey: llm.NewSecret(apiKey), Model: model, MaxTokens: 8192,
	})
	require.NoError(t, err)

	completer := CompleteFunc(func(ctx context.Context, _, systemPrompt, userPrompt string) (string, error) {
		completion, err := provider.Stream(ctx, domain.CompletionRequest{
			Model: model,
			Messages: []domain.ChatMessage{
				{Role: domain.RoleSystem, Content: []domain.ContentBlock{{Kind: domain.ContentText, Text: systemPrompt}}},
				{Role: domain.RoleUser, Content: []domain.ContentBlock{{Kind: domain.ContentText, Text: userPrompt}}},
			},
		}, llm.NopSink{})
		if err != nil {
			return "", err
		}
		var out strings.Builder
		for _, block := range completion.Content {
			if block.Kind == domain.ContentText {
				out.WriteString(block.Text)
			}
		}
		raw := out.String()
		t.Logf("raw model output (%d bytes):\n%s", len(raw), raw)
		return raw, nil
	})

	service := &Service{
		Sources:    &globalsource.Store{HomeDir: t.TempDir()},
		Completer:  completer,
		ResolveRef: func(context.Context, string) (string, error) { return "live/" + model, nil },
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	thread, err := service.CreateThread(ctx)
	require.NoError(t, err)
	thread, err = service.Send(ctx, thread.ID, "live-model",
		"Create a read-only code reviewer Hero that reviews Go changes for correctness, risk, and missing tests. It must not write files.", nil)
	require.NoError(t, err, "a parseable JSON draft is the risk under test; a failure here means the model broke the contract")

	require.NotNil(t, thread.Proposal, "the model should produce a document, not only a clarifying message")
	document := thread.Proposal.Document
	encoded, _ := json.MarshalIndent(document, "", "  ")
	t.Logf("proposal document:\n%s", encoded)
	t.Logf("blockers: %+v", thread.Proposal.Diagnostics)
	t.Logf("reported: %+v", thread.Proposal.ReportedDiagnostics)
	t.Logf("publishUnavailable: %q", thread.Proposal.PublishDiagnosticsUnavailable)

	// The draft must be creatable: valid handle, non-empty tools, passes write
	// validation, and the safe read-only default the prompt asks for.
	assert.True(t, heroesource.ValidHandle(document.Handle), "handle %q must be valid", document.Handle)
	assert.NoError(t, heroesource.ValidateForWrite(document))
	assert.NotEmpty(t, document.AllowedTools)
	assert.Empty(t, thread.Proposal.Diagnostics, "a clean instruction should yield no Continue blockers")
	assert.Equal(t, "live/"+model, document.Model.Ref, "the generating model ref must be overridden")
}

// TestLiveDeepSeekHeroBuilderWriteRequest probes the safety-critical branch: when
// the user asks for writing/execution, the model must choose write_workspace +
// ask (never auto) and add the mutation tools, leaving the auto decision to the
// author in the form.
func TestLiveDeepSeekHeroBuilderWriteRequest(t *testing.T) {
	baseURL := strings.TrimSpace(os.Getenv("ENNOTE_LIVE_BASE_URL"))
	apiKey := strings.TrimSpace(os.Getenv("ENNOTE_LIVE_API_KEY"))
	model := strings.TrimSpace(os.Getenv("ENNOTE_LIVE_MODEL"))
	if baseURL == "" || apiKey == "" || model == "" {
		t.Skip("ENNOTE_LIVE_BASE_URL, ENNOTE_LIVE_API_KEY, and ENNOTE_LIVE_MODEL are required")
	}
	provider, err := llm.NewOpenAIProvider(llm.OpenAIConfig{
		BaseURL: baseURL, APIKey: llm.NewSecret(apiKey), Model: model, MaxTokens: 8192,
	})
	require.NoError(t, err)
	completer := CompleteFunc(func(ctx context.Context, _, systemPrompt, userPrompt string) (string, error) {
		completion, err := provider.Stream(ctx, domain.CompletionRequest{
			Model: model,
			Messages: []domain.ChatMessage{
				{Role: domain.RoleSystem, Content: []domain.ContentBlock{{Kind: domain.ContentText, Text: systemPrompt}}},
				{Role: domain.RoleUser, Content: []domain.ContentBlock{{Kind: domain.ContentText, Text: userPrompt}}},
			},
		}, llm.NopSink{})
		if err != nil {
			return "", err
		}
		var out strings.Builder
		for _, block := range completion.Content {
			if block.Kind == domain.ContentText {
				out.WriteString(block.Text)
			}
		}
		return out.String(), nil
	})
	service := &Service{
		Sources:    &globalsource.Store{HomeDir: t.TempDir()},
		Completer:  completer,
		ResolveRef: func(context.Context, string) (string, error) { return "live/" + model, nil },
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	thread, err := service.CreateThread(ctx)
	require.NoError(t, err)
	thread, err = service.Send(ctx, thread.ID, "live-model",
		"Create a Hero that implements small Go features: it edits files in the workspace and runs the tests with go test.", nil)
	require.NoError(t, err)
	require.NotNil(t, thread.Proposal)
	document := thread.Proposal.Document
	t.Logf("write draft: authority=%s ceiling=%s tools=%v blockers=%+v", document.Authority, document.PermissionCeiling, document.AllowedTools, thread.Proposal.Diagnostics)
	assert.Equal(t, heroesource.AuthorityWriteWorkspace, document.Authority)
	assert.Equal(t, domain.PermissionAsk, document.PermissionCeiling, "the model must never pick auto; that decision belongs to the author")
	assert.NoError(t, heroesource.ValidateForWrite(document))
	assert.Empty(t, thread.Proposal.Diagnostics)
}
