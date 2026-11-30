"use client";

import { useT } from "@/components/LocaleProvider";
import { formatNodeOutput } from "@/lib/graph-runs";
import styles from "./GraphNodeInspector.module.css";
import type { components } from "@/lib/worker-api.gen";

type RunAgentFlowNode = components["schemas"]["RunAgentFlowNode"];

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

      {!hasCheckpoint ? (
        <span className={styles.empty}>{t("graph.inspector.noCheckpoint")}</span>
      ) : null}
    </div>
  );
}