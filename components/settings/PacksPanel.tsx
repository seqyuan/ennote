"use client";

import { useEffect, useState } from "react";
import { Package, RefreshCw, Trash2 } from "lucide-react";

import {
  installPack,
  inspectPack,
  listPacks,
  packIssues,
  packSlug,
  removePack,
  type PackInstallPlan,
  type PackInspectResult,
  type PackStateSummary,
} from "@/lib/packs";
import { confirmAction } from "@/components/ui/confirm";
import { useT } from "@/components/LocaleProvider";
import { SettingsSection } from "@/components/settings/SettingsPrimitives";
import styles from "./PacksPanel.module.css";

/**
 * Agent Packs: what is installed, and what a pack would do before it is
 * installed.
 *
 * The panel never decides whether a pack is acceptable — it shows the Worker's
 * own answer. A real install is only offered after a dry run comes back without
 * blockers, because the Worker refuses an install that still has any.
 */
export function PacksPanel({ setError }: { setError: (value: string | null) => void }) {
  const t = useT();
  const [installed, setInstalled] = useState<PackStateSummary[]>([]);
  const [loading, setLoading] = useState(true);
  const [path, setPath] = useState("");
  const [busy, setBusy] = useState(false);
  const [inspected, setInspected] = useState<PackInspectResult | null>(null);
  const [plan, setPlan] = useState<PackInstallPlan | null>(null);
  const [approvedPath, setApprovedPath] = useState<string | null>(null);
  const [removing, setRemoving] = useState<string | null>(null);
  const [forceOffer, setForceOffer] = useState<string | null>(null);

  const load = async () => {
    try {
      setInstalled(await listPacks());
      setError(null);
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setLoading(false);
    }
  };

  // One read per open, deferred so the panel paints before the request lands.
  useEffect(() => {
    const timer = window.setTimeout(() => void load(), 0);
    return () => window.clearTimeout(timer);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const run = async (work: () => Promise<void>) => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await work();
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(false);
    }
  };

  // Any edit to the path voids what was approved for the previous one: an
  // approved plan must never be applied to a different pack.
  const changePath = (next: string) => {
    setPath(next);
    setPlan(null);
    setApprovedPath(null);
    setInspected(null);
    setForceOffer(null);
  };

  const inspect = () => run(async () => {
    setPlan(null);
    setApprovedPath(null);
    setInspected(await inspectPack(path.trim()));
  });

  const dryRun = () => run(async () => {
    setPlan(await installPack(path.trim(), { dryRun: true }));
    setApprovedPath(path.trim());
  });

  const apply = async () => {
    if (!plan || approvedPath !== path.trim()) return;
    const approved = await confirmAction({
      title: t("settings.packs.installConfirm.title", { name: plan.pack.name, version: plan.pack.version }),
      description: t("settings.packs.installConfirm.description"),
      confirmLabel: t("settings.packs.installConfirm.confirm"),
    });
    if (!approved) return;
    await run(async () => {
      // Approve the exact bytes that were planned, not whatever sits there now.
      await installPack(path.trim(), { dryRun: false, expectedDigest: plan.packDigest });
      setPlan(null);
      setApprovedPath(null);
      setInspected(null);
      changePath("");
      await load();
    });
  };

  const uninstall = async (pack: PackStateSummary, force: boolean) => {
    const slug = packSlug(pack.pack.id);
    if (!slug) {
      setError(t("settings.packs.error.badId", { id: pack.pack.id }));
      return;
    }
    const approved = await confirmAction({
      title: force ? t("settings.packs.forceRemoveConfirm.title", { name: pack.pack.name }) : t("settings.packs.removeConfirm.title", { name: pack.pack.name }),
      description: force
        ? t("settings.packs.forceRemoveConfirm.description")
        : t("settings.packs.removeConfirm.description"),
      confirmLabel: force ? t("settings.packs.forceRemoveConfirm.confirm") : t("settings.packs.removeConfirm.confirm"),
      tone: "danger",
    });
    if (!approved) return;
    await run(async () => {
      setRemoving(pack.pack.id);
      try {
        await removePack(slug.publisher, slug.name, force);
        setForceOffer(null);
        await load();
      } catch (reason) {
        // A refusal here is usually "still referenced" or "edited locally": both
        // are what force exists for, so offer it instead of only printing.
        setForceOffer(pack.pack.id);
        throw reason;
      } finally {
        setRemoving(null);
      }
    });
  };

  const planApplies = plan !== null && approvedPath === path.trim();
  const blocked = !planApplies || plan.blockers.length > 0;

  return (
    <section className="settings-tab-section" aria-labelledby="settings-packs-heading">
      <header>
        <h2 id="settings-packs-heading">{t("settings.packs.title")}</h2>
        <p>{t("settings.packs.desc")}</p>
      </header>

      <div className={styles.installer}>
        <label className={styles.pathLabel}>
          <span>{t("settings.packs.pathLabel")}</span>
          <input
            className={styles.pathInput}
            value={path}
            placeholder="/home/me/packs/example.enpack"
            onChange={(event) => changePath(event.target.value)}
          />
        </label>
        <div className={styles.actions}>
          <button type="button" className="settings-btn" disabled={busy || path.trim() === ""} onClick={inspect}>
            {t("settings.packs.inspect")}
          </button>
          <button type="button" className="settings-btn" disabled={busy || path.trim() === ""} onClick={dryRun}>
            {t("settings.packs.checkInstall")}
          </button>
          <button
            type="button"
            className="settings-btn primary"
            disabled={busy || path.trim() === "" || blocked}
            onClick={apply}
          >
            {t("settings.packs.install")}
          </button>
        </div>
      </div>

      {inspected && (
        <div className={styles.card} data-testid="pack-inspect">
          <div className={styles.cardHead}>
            <Package size={14} aria-hidden="true" />
            <span className={styles.cardName}>{inspected.pack.name}</span>
            <span className={styles.badge}>{inspected.pack.version}</span>
            <span className={styles.badge}>{inspected.pack.id}</span>
            {!inspected.signed && <span className={styles.badge}>{t("settings.packs.unsigned")}</span>}
          </div>
          <div className={styles.counts}>
            {t("settings.packs.counts", {
              flows: inspected.flows.length,
              heroes: inspected.heroes.length,
              skills: inspected.skills.length,
              files: inspected.filesTotal,
            })}
          </div>
          <div className={styles.digest}>{t("settings.packs.digest", { digest: inspected.packDigest.slice(0, 16) })}</div>
          <IssueList issues={inspected.warnings} />
        </div>
      )}

      {plan && (
        <div className={styles.card} data-testid="pack-plan" data-blocked={blocked || undefined}>
          <div className={styles.cardHead}>
            <span className={styles.cardName}>{t("settings.packs.installPlan")}</span>
            <span className={styles.badge}>{t("settings.packs.actionsCount", { count: plan.actions.length })}</span>
          </div>
          <ul className={styles.actionList}>
            {plan.actions.map((action) => (
              <li key={`${action.kind}:${action.storeId}`} className={styles.actionRow}>
                <span className={styles.badge}>{action.kind}</span>
                <span className={styles.actionId}>{action.storeId}</span>
                <span className={styles.actionVerb} data-action={action.action}>{action.action}</span>
              </li>
            ))}
          </ul>
          <IssueList issues={packIssues(plan)} />
        </div>
      )}

      <SettingsSection
        title={<>{t("settings.packs.installed")} <span className={styles.sectionCount}>{installed.length}</span></>}
        actions={(
          <button type="button" className={styles.iconButton} aria-label={t("settings.packs.refreshAria")} onClick={() => void load()}>
            <RefreshCw size={13} aria-hidden="true" />
          </button>
        )}
      >
      {loading ? (
        <div className={styles.empty}>{t("settings.common.loading")}</div>
      ) : installed.length === 0 ? (
        <div className={styles.empty}>{t("settings.packs.empty")}</div>
      ) : (
        <div className={styles.stack}>
          {installed.map((pack) => (
            <div key={pack.pack.id} className={styles.row} data-testid="pack-row">
              <div className={styles.identity}>
                <div className={styles.titleRow}>
                  <span className={styles.name}>{pack.pack.name}</span>
                  <span className={styles.badge}>{pack.pack.version}</span>
                </div>
                <div className={styles.meta}>
                  {t("settings.packs.installedMeta", { flows: pack.flowCount, heroes: pack.heroCount, skills: pack.skillCount })}
                </div>
              </div>
              {forceOffer === pack.pack.id && (
                <button
                  type="button"
                  className="settings-btn"
                  disabled={busy || removing === pack.pack.id}
                  onClick={() => void uninstall(pack, true)}
                >
                  {t("settings.packs.forceRemove")}
                </button>
              )}
              <button
                type="button"
                className={styles.iconButton}
                aria-label={t("settings.packs.removeAria", { name: pack.pack.name })}
                disabled={busy || removing === pack.pack.id}
                onClick={() => void uninstall(pack, false)}
              >
                <Trash2 size={13} aria-hidden="true" />
              </button>
            </div>
          ))}
        </div>
      )}
      </SettingsSection>
    </section>
  );
}

function IssueList({ issues }: { issues: { code: string; severity?: string; message: string }[] }) {
  if (issues.length === 0) return null;
  return (
    <ul className={styles.issueList}>
      {issues.map((issue) => (
        <li key={`${issue.code}:${issue.message}`} className={styles.issueRow} data-severity={issue.severity ?? "warning"}>
          <span className={styles.badge}>{issue.code}</span>
          <span>{issue.message}</span>
        </li>
      ))}
    </ul>
  );
}
