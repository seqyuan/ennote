package llm

import "strings"

// Provider failures are classified from machine-readable facts first — the HTTP
// status, then the provider's own error code (OpenAI `error.code`, Anthropic
// `error.type`) — and from message text only when the provider named no cause of
// its own.
//
// The text is still needed, and pretending otherwise would be the wrong fix: an
// OpenAI-compatible server may answer with a bare {"error":{"message":"..."}}
// and no code at all, and Anthropic puts the reason in the message while `type`
// stays the generic invalid_request_error. What changed is precedence. The
// classification used to search `code + " " + message` as one string, so a
// sentence that merely mentioned a word — "timeout" inside a rejected tool
// argument — decided the category and the retry budget, and a specific code had
// no more authority than prose next to it.

// genericProviderCodes name a category, not a cause. A provider that sends one of
// these has told us as little as a provider that sends nothing, so the message is
// the only remaining evidence. Everything else is a cause and outranks the text.
var genericProviderCodes = map[string]bool{
	"":                      true,
	"http_error":            true,
	"api_error":             true,
	"error":                 true,
	"invalid_request":       true,
	"invalid_request_error": true,
}

// providerModelNotFoundCodes say the model the request named does not exist at
// the provider. Anthropic answers an unknown model with 404 not_found_error on
// the messages route — the only resource that route can fail to find — so the
// code is specific enough to decide on its own.
var providerModelNotFoundCodes = map[string]bool{
	"model_not_found":     true,
	"unknown_model":       true,
	"model_not_supported": true,
	"not_found_error":     true,
}

// providerContextOverflowCodes say the input exceeded the model's context window.
// Both spellings are what OpenAI-compatible servers put in error.code; a
// provider that says it only in the message is handled by
// providerContextOverflowMarkers.
var providerContextOverflowCodes = map[string]bool{
	"context_length_exceeded": true,
	"context_window_exceeded": true,
}

// providerTimeoutCodes are the machine codes that name a timeout. Status 408 and
// a net.Error with Timeout() are the other two signals; the word "timeout" in a
// message is deliberately not one, because ordinary rejections mention it.
var providerTimeoutCodes = map[string]bool{
	"timeout":           true,
	"request_timeout":   true,
	"deadline_exceeded": true,
}

// The marker lists below are asserted against the message only for a generic
// code. Each entry is a phrase a real provider has been seen to send; a marker is
// not a substitute for a code, which is why it is never consulted when the
// provider named a cause.
var (
	providerModelNotFoundMarkers = []string{
		"model_not_found", "unknown_model", "unknown model", "model does not exist", "model not found",
	}
	providerContextOverflowMarkers = []string{
		"context_length_exceeded", "context window", "maximum context", "too many tokens",
		"prompt is too long", "request too large",
	}
)

func normalizeProviderCode(code string) string {
	return strings.ToLower(strings.TrimSpace(code))
}

// isGenericProviderCode reports whether the provider named a category instead of
// a cause, which is what licenses reading the message for one.
func isGenericProviderCode(code string) bool {
	return genericProviderCodes[code]
}
