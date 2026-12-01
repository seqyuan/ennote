import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";

import { GraphParallelism } from "@/components/graphs/GraphParallelism";
import { translate } from "@/lib/messages";

const t = (key: string) => translate("en", key);
const noop = () => {};

describe("GraphParallelism", () => {
  it("renders the isolation toggle unchecked, with the fallback hint, when isolation is off", () => {
    const html = renderToStaticMarkup(
      <GraphParallelism parallelism={{ max: 6 }} busy={false} onChange={noop} />,
    );
    expect(html).toContain(t("graph.parallelism.heading"));
    expect(html).toContain(t("graph.parallelism.isolation"));
    expect(html).toContain(t("graph.parallelism.nonGitHint"));
    expect(html).not.toContain("checked");
  });

  it("checks the toggle when worktree isolation is on", () => {
    const html = renderToStaticMarkup(
      <GraphParallelism parallelism={{ max: 6, isolation: "worktree" }} busy={false} onChange={noop} />,
    );
    expect(html).toContain("checked");
  });

  it("disables the toggle while a save or publish is busy", () => {
    const html = renderToStaticMarkup(
      <GraphParallelism parallelism={undefined} busy={true} onChange={noop} />,
    );
    expect(html).toContain("disabled");
  });
});