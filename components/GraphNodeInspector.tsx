"use client";

import { useT } from "@/components/LocaleProvider";
import { formatNodeOutput } from "@/lib/graph-runs";
import { useFlowTaskAttempts } from "@/hooks/useFlowTaskAttempts";
import { diffText } from "@/lib/text-diff";
import styles from "./GraphNodeInspector.module.css";
import type { components } from "@/lib/worker-api.gen";

type RunAgentFlowNode = components["schemas"]["RunAgentFlowNode"];

function diffKind(line: string): "removed" | "added" | "context" {
  if (line.startsWith("- ")) return "removed";
  if (line.startsWith("+ ")) return "added";
  return "context";
}

/**
 * GraphNodeInspector is the read-only checkpoint detail of one task node, shown
 * when the reader expands a node row in the Graphs channel. The node row itself
 * only carries a state dot and a verdict badge; the output it produced and the
 * checks it was judged against live here. It reads the checkpoint already loaded
 * by the run detail poll — no fetch of its own.
 */
export function GraphNodeInspector({ node }: { node: RunAgentFlowNode }) {
  const t = useT();
  const output = formatNodeOutput(node.outputRef);
  const checks = node.acceptanceVerdict?.checks ?? [];
  const hasCheckpoint = output !== "" || checks.length > 0;
  // A fan-out task has many children per dispatch; per-instance attempt
  // comparison is deferred, so its history is not projected here.
  const fanOut = (node.childRunIds?.length ?? 0) > 0 || (node.fanOutInstances?.length ?? 0) > 0;
  const { attempts } = useFlowTaskAttempts(node.runId, node.handle, !fanOut);
  const previous = attempts.length >= 2 ? attempts[attempts.length - 2] : undefined;
  const latest = attempts.length >= 2 ? attempts[attempts.length - 1] : undefined;
  const diff = previous && latest
    ? diffText(formatNodeOutput(previous.result?.payload), formatNodeOutput(latest.result?.payload))
    : [];

  return (
    <div className={styles.inspector} data-testid="graph-node-inspector">
      {node.goalText ? <p className={styles.goal}>{node.goalText}</p> : null}
      <dl className={styles.facts}>
        <div className={styles.fact}>
          <dt>{t("graph.inspector.attempts")}</dt>
          <dd>{node.attempts ?? 0}</dd>
        </div>
        {node.childRunId ? (
          <div className={styles.fact}>
            <dt>{t("graph.inspector.childRun")}</dt>
            <dd className={styles.mono}>{node.childRunId}</dd>
          </div>
        ) : null}
      </dl>

      {checks.length > 0 ? (
        <div className={styles.section}>
          <span className={styles.sectionTitle}>{t("graph.inspector.checks")}</span>
          <ul className={styles.checks}>
            {checks.map((check, index) => (
              <li key={index} className={styles.check} data-check-verdict={check.verdict}>
                <span className={styles.checkName}>{check.check}</span>
                <span className={styles.checkVerdict}>{t(`graph.acceptance.${check.verdict}`)}</span>
                {check.code ? <span className={styles.checkCode}>{check.code}</span> : null}
                {check.detail ? <span className={styles.checkDetail}>{check.detail}</span> : null}
              </li>
            ))}
          </ul>
        </div>
      ) : null}

      {output !== "" ? (
        <div className={styles.section}>
          <span className={styles.sectionTitle}>{t("graph.inspector.output")}</span>
          <pre className={styles.output} data-testid="graph-node-output">{output}</pre>
        </div>
      ) : null}

      {attempts.length > 0 ? (
        <div className={styles.section}>
          <span className={styles.sectionTitle}>{t("graph.attempts.title")}</span>
          <ul className={styles.attempts} data-testid="graph-attempt-list">
            {attempts.map((attempt) => (
              <li key={attempt.groupId} className={styles.attempt}>
                <span className={styles.attemptLabel}>{t("graph.attempts.label", { n: String(attempt.ordinal) })}</span>
                <span className={styles.attemptStatus} data-attempt-status={attempt.status}>{attempt.status}</span>
                {attempt.errorCode ? <span className={styles.attemptError}>{attempt.errorCode}</span> : null}
              </li>
            ))}
          </ul>
          {diff.length > 0 ? (
            <div className={styles.diff}>
              <span className={styles.sectionTitle}>{t("graph.diff.title")}</span>
              <pre className={styles.diffBody} data-testid="graph-attempt-diff">
                {diff.map((line, index) => (
                  <span key={index} className={styles.diffLine} data-diff-kind={diffKind(line)}>{`${line}\n`}</span>
                ))}
              </pre>
            </div>
          ) : null}
        </div>
      ) : null}

      {!hasCheckpoint ? (
        <span className={styles.empty}>{t("graph.inspector.noCheckpoint")}</span>
      ) : null}
    </div>
  );
}