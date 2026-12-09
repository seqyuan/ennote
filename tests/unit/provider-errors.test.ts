import { describe, expect, it } from "vitest";

import { errorMessage, isRunNotActive, runFailureMessage } from "../../lib/provider-errors";
import { WorkerRequestError } from "../../lib/worker-api.client";
import { translate } from "../../lib/messages";

const t = (key: string, params?: Record<string, string | number>) => translate("en", key, params);

describe("Provider run errors", () => {
  it("maps stable Provider codes to safe user-facing messages", () => {
    expect(runFailureMessage("provider_authentication_failed", t)).toBe("The provider rejected the configured credential.");
    expect(runFailureMessage("provider_credential_unavailable", t)).toBe("The configured credential could not be resolved.");
    expect(runFailureMessage("provider_rate_limited", t)).not.toContain("429");
  });

  it("does not reuse a raw backend error message for unknown failures", () => {
    expect(runFailureMessage("new_failure", t)).toBe("The run failed (new_failure).");
    expect(runFailureMessage(undefined, t)).toBe("The run failed.");
  });
});

describe("errorMessage", () => {
  it("returns a real Error message", () => {
    expect(errorMessage(new Error("boom"), "fallback")).toBe("boom");
  });

  it("normalizes a bare string rejection", () => {
    expect(errorMessage("network down", "fallback")).toBe("network down");
  });

  it("falls back for a non-Error, non-string rejection instead of an empty state", () => {
    expect(errorMessage(undefined, "fallback")).toBe("fallback");
    expect(errorMessage(null, "fallback")).toBe("fallback");
    expect(errorMessage({ code: 500 }, "fallback")).toBe("fallback");
  });

  it("ignores an empty Error message and uses the fallback", () => {
    expect(errorMessage(new Error(""), "fallback")).toBe("fallback");
  });
});

describe("isRunNotActive", () => {
  it("reads the Worker's code, not its sentence", () => {
    expect(isRunNotActive(new WorkerRequestError("Run is not active", 409, "run_not_active"))).toBe(true);
    // The same sentence with a different code is not this outcome: the browser is
    // deciding whether to resubmit a turn, and the code is the decision's source.
    expect(isRunNotActive(new WorkerRequestError("Run is not active", 409, "conflict"))).toBe(false);
    expect(isRunNotActive(new WorkerRequestError("Run is not active", 500))).toBe(false);
    expect(isRunNotActive(new Error("run_not_active"))).toBe(false);
    expect(isRunNotActive("run_not_active")).toBe(false);
  });
});
