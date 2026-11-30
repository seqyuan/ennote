package agentflow

// Infrastructure-failure hold: classifying a failed child's durable error code
// into a delayable infra kind. The hold runtime (holdTask, the dispatch gate and
// the bounded caps) lives alongside this classifier; this file is the shared
// vocabulary both the runtime and its tests speak.

import "github.com/seqyuan/ennote/ennoworker/internal/domain"

// Infra hold kinds. rate_limited is a transient provider condition that clears
// on its own (back off and retry); auth_required needs the user to fix a
// credential, so it raises an actionable Attention item.
const (
	infraHoldRateLimited  = "rate_limited"
	infraHoldAuthRequired = "auth_required"
)

// infraHoldKind maps a child Run's durable failure code (agent_runs.error_code)
// to the infra kind that may be held, or "" when the failure is not a delayable
// infrastructure condition.
//
// Only codes that name a transient provider condition are held. The ambiguous
// provider_unavailable bucket is deliberately NOT held: it also collapses
// product-side failures (configuration_invalid, context_overflow,
// malformed_response), and delaying those would hide a real problem behind a
// retry that can never succeed. credential_unavailable is held as auth_required
// because the modelErrorCode mapping now preserves it precisely.
func infraHoldKind(code string) string {
	switch domain.ErrorCode(code) {
	case domain.ErrorProviderRateLimited, domain.ErrorProviderTimeout:
		return infraHoldRateLimited
	case domain.ErrorProviderAuthentication, domain.ErrorProviderCredentialUnavailable:
		return infraHoldAuthRequired
	default:
		return ""
	}
}
