package llm

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
)

func TestClassifyProviderFailure(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		category  domain.ProviderFailureCategory
		retryable bool
	}{
		{"credential", fmtCredentialNotFound(), domain.ProviderFailureCredentialUnavailable, false},
		{"authentication", &ProviderError{StatusCode: 401, Code: "invalid_api_key"}, domain.ProviderFailureAuthentication, false},
		{"model", &ProviderError{StatusCode: 400, Code: "model_not_found"}, domain.ProviderFailureModelNotFound, false},
		{"model wrapped as retryable 5xx", &ProviderError{StatusCode: 503, Code: "model_not_found", Retryable: true}, domain.ProviderFailureModelNotFound, false},
		{"missing endpoint", &ProviderError{StatusCode: 404, Code: "http_error", Message: "page not found"}, domain.ProviderFailureEndpointUnreachable, false},
		{"rate limit", &ProviderError{StatusCode: 429, Code: "rate_limit", Retryable: true}, domain.ProviderFailureRateLimited, true},
		{"provider timeout", &ProviderError{StatusCode: 408, Code: "timeout"}, domain.ProviderFailureTimeout, true},
		{"deadline", context.DeadlineExceeded, domain.ProviderFailureTimeout, true},
		{"overflow", &ProviderError{StatusCode: 400, Code: "context_length_exceeded"}, domain.ProviderFailureContextOverflow, false},
		{"internal", &ProviderError{StatusCode: 503, Code: "busy", Retryable: true}, domain.ProviderFailureInternal, true},
		{"transport", &ProviderError{Code: "transport_error", Cause: &net.DNSError{Name: "provider.test", Err: "not found"}, Retryable: true}, domain.ProviderFailureEndpointUnreachable, true},
		{"transport timeout", &ProviderError{Code: "transport_error", Cause: &net.DNSError{Name: "provider.test", Err: "timeout", IsTimeout: true}, Retryable: true}, domain.ProviderFailureTimeout, true},
		// Precedence: the code the provider chose outranks the sentence it sent
		// with it. The word "timeout" in a rejection does not make it a timeout,
		// and a rejection that mentions a model does not make it a missing model.
		{"specific code outranks timeout prose", &ProviderError{StatusCode: 400, Code: "invalid_tools", Message: "the tool schema has a timeout field"}, domain.ProviderFailureRequestRejected, false},
		{"specific code outranks model prose", &ProviderError{StatusCode: 400, Code: "invalid_parameter", Message: "model_not_found is not a valid parameter"}, domain.ProviderFailureRequestRejected, false},
		// A provider that names only a category leaves the message as the evidence.
		{"category code, model prose", &ProviderError{StatusCode: 400, Code: "invalid_request_error", Message: "The model does not exist: gpt-x"}, domain.ProviderFailureModelNotFound, false},
		{"category code, no marker", &ProviderError{StatusCode: 400, Code: "http_error", Message: "bad request"}, domain.ProviderFailureRequestRejected, false},
		{"anthropic not_found_error is a missing model", &ProviderError{StatusCode: 404, Code: "not_found_error", Message: "model: claude-x"}, domain.ProviderFailureModelNotFound, false},
		{"protocol", &ProtocolError{Message: "invalid event"}, domain.ProviderFailureMalformedResponse, false},
		{"cancelled", ErrCancelled, domain.ProviderFailureCancelled, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			failure := ClassifyProviderFailure(test.err)
			assert.Equal(t, test.category, failure.Category)
			assert.Equal(t, test.retryable, failure.Retryable)
			assert.NotEmpty(t, failure.Message)
		})
	}
}

func TestClassifyProviderFailureCarriesRequestIDWithoutRawMessage(t *testing.T) {
	failure := ClassifyProviderFailure(&ProviderError{StatusCode: 403, Code: "forbidden", Message: "secret provider detail", RequestID: "req-123"})
	assert.Equal(t, "req-123", failure.RequestID)
	assert.NotContains(t, failure.Message, "secret provider detail")
}

func fmtCredentialNotFound() error {
	return errors.Join(ErrCredentialNotFound, errors.New("environment variable PROVIDER_KEY"))
}

func TestIsContextOverflow(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		expect bool
	}{
		{"openai code", &ProviderError{StatusCode: 400, Code: "context_length_exceeded"}, true},
		{"openai-compatible code", &ProviderError{StatusCode: 400, Code: "context_window_exceeded", Message: "unrelated"}, true},
		{"anthropic prose only", &ProviderError{StatusCode: 400, Code: "invalid_request_error", Message: "prompt is too long: 210000 tokens > 200000 maximum"}, true},
		{"payload too large", &ProviderError{StatusCode: 413, Code: "http_error"}, true},
		// The same phrase next to a cause the provider did name is not evidence:
		// a parameter rejection that happens to mention "maximum context" is a bad
		// parameter, and compacting the conversation would not fix it.
		{"specific code outranks the phrase", &ProviderError{StatusCode: 400, Code: "invalid_parameter", Message: "maximum context is not a valid parameter"}, false},
		{"unrelated rejection", &ProviderError{StatusCode: 400, Code: "invalid_parameter", Message: "max_tokens must be positive"}, false},
		{"not a provider error", errors.New("boom"), false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.expect, IsContextOverflow(test.err))
		})
	}
}
