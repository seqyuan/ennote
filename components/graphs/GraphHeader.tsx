"use client";

import { Check, Loader2 } from "lucide-react";
import { GraphIdentityRows } from "@/components/graphs/GraphIdentityRows";
import { GraphPublishCheck } from "@/components/graphs/GraphPublishCheck";
import type { FlowDefinition } from "@/components/graphs/types";
import type { GraphIdentity } from "@/lib/graph-identity";
import { useT } from "@/components/LocaleProvider";

/**
 * The Graph editor's header: which Graph this is, the four identity facts, and the
 * save/publish controls.
 *
 * Presentational on purpose — the save state, the identity and the publish handler
 * all come from the editor's save session, and keeping the markup here is what
 * lets that session read top-to-bottom in one file.
 */
export function GraphHeader({ definition, identity, saveState, publishing, publishDisabled, onPublish, onArchive }: {
  definition: FlowDefinition;
  identity: GraphIdentity;
  saveState: "saving" | "unsaved" | "saved";
  publishing: boolean;
  publishDisabled: boolean;
  onPublish: () => void;
  onArchive: () => void;
}) {
  const t = useT();
  return (
    <header className="graph-document-header">
      <div><span>{t("graph.header.graph")}</span><h2>{definition.name ?? definition.id}</h2><code>{definition.id}</code></div>
      <GraphIdentityRows identity={identity} />
      <GraphPublishCheck graphId={definition.id} digest={identity.draftDigest} />
      <div className="graph-document-actions">
        <div className={`graph-save-state is-${saveState}`} role="status">{saveState === "saving"
          ? <><Loader2 className="spin" size={14} /> {t("graph.header.saving")}</>
          : saveState === "unsaved"
            ? <>{t("graph.header.unsaved")}</>
            : <><Check size={14} /> {t("graph.header.draftSaved")}</>}</div>
        <button type="button" className="graph-archive-button" onClick={onArchive}>{t("graph.archive.button")}</button>
        <button type="button" onClick={onPublish} disabled={publishDisabled}>{publishing ? t("graph.header.publishing") : t("graph.header.publish")}</button>
      </div>
    </header>
  );
}
