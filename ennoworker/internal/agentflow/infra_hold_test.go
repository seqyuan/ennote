package agentflow

import (
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
)

// The infra classifier is the gate between "this attempt went wrong" (retry) and
// "the provider is unavailable" (hold without spending retry). Only codes that
// name a transient provider condition are held; the ambiguous provider_unavailable
// bucket and every product verdict are not.
func TestInfraHoldKind(t *testing.T) {
	held := map[string]string{
		string(domain.ErrorProviderRateLimited):           infraHoldRateLimited,
		string(domain.ErrorProviderTimeout):               infraHoldRateLimited,
		string(domain.ErrorProviderAuthentication):        infraHoldAuthRequired,
		string(domain.ErrorProviderCredentialUnavailable): infraHoldAuthRequired,
	}
	for code, kind := range held {
		assert.Equal(t, kind, infraHoldKind(code), "code %s", code)
	}
	notHeld := []string{
		string(domain.ErrorProviderUnavailable),
		string(domain.ErrorProviderConfigurationInvalid),
		string(domain.ErrorProviderModelNotFound),
		string(domain.ErrorProviderRequestRejected),
		string(domain.ErrorContextOverflow),
		string(domain.ErrorReportContractViolation),
		"task_failed", "task_timeout", "acceptance_failed", "",
	}
	for _, code := range notHeld {
		assert.Empty(t, infraHoldKind(code), "code %s must not be held", code)
	}
}
