"use client";

import { useT } from "@/components/LocaleProvider";
import { ShieldCheck } from "lucide-react";
import { useState } from "react";
import { trustProjectWorkspace } from "@/lib/project-files";

type TrustState =
  | { status: "idle" }
  | { status: "pending" }
  | { status: "done"; digest: string }
  | { status: "error"; message: string };

/**
 * The only affordance that re-approves a workspace config. The run-time guard
 * fails closed when `.ennote/config.json` drifts from the pinned digest, and
 * this button is the action that re-pins it — including for legacy trust
 * records that predate pinning. The pinned digest prefix is echoed so the
 * operator can verify what was approved.
 */
export function WorkspaceTrustButton({ projectId }: { projectId: string | null }) {
  const t = useT();
  const [state, setState] = useState<TrustState>({ status: "idle" });

  const approve = async () => {
    if (!projectId || state.status === "pending") return;
    setState({ status: "pending" });
    try {
      const trust = await trustProjectWorkspace(projectId);
      setState({ status: "done", digest: trust.approvedConfigDigest.slice(0, 8) });
    } catch (err) {
      setState({ status: "error", message: err instanceof Error ? err.message : String(err) });
    }
  };

  const label = t("fileTree.approveConfig");
  return (
    <>
      <button
        type="button"
        className="file-tree-action"
        aria-label={label}
        title={state.status === "done" ? t("fileTree.approvedDigest", { digest: state.digest }) : label}
        disabled={!projectId || state.status === "pending"}
        onClick={approve}
      >
        <ShieldCheck size={13} aria-hidden="true" />
      </button>
      {state.status === "done" && (
        <span className="file-tree-trust-status" role="status">
          {t("fileTree.approvedDigest", { digest: state.digest })}
        </span>
      )}
      {state.status === "error" && (
        <span className="file-tree-trust-status is-error" role="alert">
          {t("fileTree.approveFailed")} {state.message}
        </span>
      )}
    </>
  );
}