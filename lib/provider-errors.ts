import type { Translator } from "./messages";
import { WorkerRequestError } from "./worker-api.client";

const messageKeys: Record<string, string> = {
  provider_configuration_invalid: "conversation.providerError.configurationInvalid",
  provider_credential_unavailable: "conversation.providerError.credentialUnavailable",
  provider_authentication_failed: "conversation.providerError.authenticationFailed",
  provider_model_not_found: "conversation.providerError.modelNotFound",
  provider_rate_limited: "conversation.providerError.rateLimited",
  provider_request_timeout: "conversation.providerError.requestTimeout",
  provider_request_rejected: "conversation.providerError.requestRejected",
  provider_unavailable: "conversation.providerError.unavailable",
  model_protocol_error: "conversation.providerError.protocolError",
  model_stream_interrupted: "conversation.providerError.streamInterrupted",
  context_overflow: "conversation.providerError.contextOverflow",
  context_overflow_after_compaction: "conversation.providerError.contextOverflowAfterCompaction",
  context_overflow_in_run: "conversation.providerError.contextOverflowInRun",
  workspace_config_changed: "conversation.run.workspaceConfigChanged",
};

export function runFailureMessage(errorCode: unknown, t: Translator): string {
  const code = typeof errorCode === "string" ? errorCode : "";
  const key = messageKeys[code];
  if (key) return t(key);
  return code ? t("conversation.run.failedWithCode", { code }) : t("conversation.run.failed");
}

// errorMessage normalizes an unknown rejection into a user-visible message.
// A non-Error rejection (e.g. a bare string or a thrown null) would otherwise
// yield an empty `(err as Error).message` and silently drop the failure state;
// the console.warn records the raw reason so a composer input failure can be
// reproduced from the browser console without code changes.
export function errorMessage(reason: unknown, fallback: string): string {
  if (reason instanceof Error && reason.message) return reason.message;
  if (typeof reason === "string" && reason.trim()) return reason;
  console.warn("[ennote] non-Error rejection captured", reason);
  return fallback;
}

// isRunNotActive reports whether a submit failed because the Run ended under the
// caller. The Worker says so with 409 and the code run_not_active, and the code is
// the contract: the composer used to match the sentence against /not active/,
// which tied a control-flow decision — resubmit as a turn, or show an error — to
// English copy that a translation or a rewording would break.
export function isRunNotActive(reason: unknown): boolean {
  return reason instanceof WorkerRequestError && reason.code === "run_not_active";
}

// The connection-test surface maps the Worker's diagnostic failure category to
// localized, actionable copy (what to do next), rather than echoing the raw
// English diagnostic sentence. This mirrors the run-error table's closed-template
// philosophy but is a separate surface: a test is a one-shot probe with no retry
// semantics, so it does not reuse runFailureMessage's run-error codes.
const testFailureKeys: Record<string, string> = {
  configuration_invalid: "settings.models.testFailure.configurationInvalid",
  credential_unavailable: "settings.models.testFailure.credentialUnavailable",
  endpoint_unreachable: "settings.models.testFailure.endpointUnreachable",
  authentication_failed: "settings.models.testFailure.authenticationFailed",
  model_not_found: "settings.models.testFailure.modelNotFound",
  rate_limited: "settings.models.testFailure.rateLimited",
  request_timeout: "settings.models.testFailure.requestTimeout",
  provider_internal_error: "settings.models.testFailure.providerInternalError",
  request_rejected: "settings.models.testFailure.requestRejected",
};

// providerTestFailureMessage turns a diagnostic failure into a localized verdict.
// Known categories get actionable copy; anything else falls back to the Worker's
// (already cleaned) diagnostic message, then to a generic line.
export function providerTestFailureMessage(
  failure: { category?: string; message?: string } | null | undefined,
  t: Translator,
): string {
  const key = testFailureKeys[failure?.category ?? ""];
  if (key) return t(key);
  return failure?.message || t("settings.models.testFailure.generic");
}
