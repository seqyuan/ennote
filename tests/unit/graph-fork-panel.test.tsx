import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { GraphForkPanel, revisionId } from "@/components/graphs/GraphForkPanel";
import { translate } from "@/lib/messages";

function render(handles: string[] = ["inspect", "report"]) {
  return renderToStaticMarkup(
    <GraphForkPanel
      sessionId="session-1"
      runId="run-1"
      flowVersionId="qc@v000001"
      handles={handles}
    />,
  );
}

describe("graph fork panel", () => {
  // The safety property: a fork spends as soon as it is created, so the confirm
  // button must not exist until a preview has been read. Rendering the panel must
  // offer the preview, not the fork.
  it("offers a preview and no confirm before anything is previewed", () => {
    const html = render();
    expect(html).toContain(translate("en", "graph.fork.preview"));
    expect(html).not.toContain(translate("en", "graph.fork.confirm"));
    expect(html).not.toContain("graph-fork-report");
  });

  it("lists the run's tasks as replay origins", () => {
    const html = render(["inspect", "stats", "report"]);
    expect(html).toContain(">inspect<");
    expect(html).toContain(">stats<");
    expect(html).toContain(">report<");
  });

  it("offers the source revision as the default target", () => {
    const html = render();
    expect(html).toContain(translate("en", "graph.fork.sameRevision", { revision: "v000001" }));
  });

  it("renders nothing without a graph revision or tasks", () => {
    expect(renderToStaticMarkup(
      <GraphForkPanel sessionId="s" runId="r" flowVersionId="" handles={["a"]} />,
    )).toBe("");
    expect(renderToStaticMarkup(
      <GraphForkPanel sessionId="s" runId="r" flowVersionId="qc@v000001" handles={[]} />,
    )).toBe("");
  });
});

describe("revisionId", () => {
  // The picker must send the portable ref the Worker parses, v%06d, not the bare
  // number the versions endpoint returns.
  it("mirrors the Worker's v%06d revision ref", () => {
    expect(revisionId(1)).toBe("v000001");
    expect(revisionId(42)).toBe("v000042");
    expect(revisionId(123456)).toBe("v123456");
  });
});