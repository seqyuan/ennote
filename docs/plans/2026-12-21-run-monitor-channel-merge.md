# 运行监控 channel：graph + tools 合并设计（2026-12-21）

> 状态：**已实施并推送**（提交 `1e3c61a`，命名经用户选定）。提交时记录：本机
> typecheck/lint/unit/build:web 通过，Linux 栈 full e2e 204/204（channel 更名、monitor
> 进度+inspector、pin/close/launcher 机制）。本文按 AGENTS.md「Repository Hygiene」随仓库提交
> （docs/plans/ 是设计记录）；实施偏离原设计之处见 §9。
> 范围：右侧面板 `graph`（GraphActivityPanel）与 `tools`（StatusChannel）合并为单一 run 中心 channel；`files`、`canvas` 不动。

## 0. 决策

- **名称**：运行监控 / Run Monitor（用户选定）。channel id = `monitor`（新），移除 `graph` 与 `tools`。
  - 不叫「任务监控」：ennote 里 Task 特指 graph 节点，会误解为只监控 graph Task；合并面覆盖所有 run（graph + host/hero），用 Run 词汇更准。
  - 不保留 `graph` id：内容已含 host run，旧 id 误导；干净化为 `monitor`。
- **不新增后端端点**：复用 `inspectorRunId`（host/hero 当前 run）、`/v1/sessions/{id}/graph-runs`、run inspector 三个 fetch（composition/MCP/transcript）。符合 AGENTS.md 单一同步基底（durable events + live deltas），不另起进度通道。
- **非 graph run 不退化**：默认 inspect `inspectorRunId`；选中 graph run/node 时切换 inspect 目标到该 child run。
- 借鉴 Qoder「任务监控」（可隐藏、聚合环境/产出/预览/来源）的**监控面**理念；本期先合进度+上下文，产出聚合（run 卡片链 artifact）见 §6 后续。

## 1. 数据流与选择模型

```
MonitorChannel
├─ selectedRunId（默认 = inspectorRunId）
├─ RunInspectorBody(selectedRunId)   ← useRunPromptComposition/MCP/Transcript（null 时 no-op）
├─ GraphActivityPanel(graph runs)    ← 选中 node → onInspectRun(childRunId) → setSelectedRunId
└─ RightPanelSummary(session/run/status/permission)
```

- 默认 inspect 当前 host/hero run（覆盖原 tools 主用途）。
- 点 graph run 的 node → inspect 该 node `childRunId`（进度+上下文同屏，消除跳转）。
- 布局：summary 顶 + inspector（可折叠）+ graph runs 列表底；宽度走 per-channel `primaryWidths.monitor`。
- 窄面板（medium）inspector 折叠优先。

## 2. 组件改动

| 文件 | 改动 |
|---|---|
| 新增 `components/right-panel/MonitorChannel.tsx` | 组合 RunInspectorBody + GraphActivityPanel + RightPanelSummary；持 selectedRunId；接收原 StatusChannel props（inspectorRunId/selectedSession/sessionTitle/activeRun/status/permissionMode）+ sessionId |
| `components/GraphActivityPanel.tsx` | 加可选 `onInspectRun?(runId)`：node 展开回调 childRunId（内部 expandedNode + GraphNodeInspector 保留作快速预览）；不破坏独立用法 |
| `components/RunInspectorPanel.tsx` | `RunInspectorBody` 已纯 props，直接复用 |
| `components/right-panel/StatusChannel.tsx` | 删除；`RightPanelSummary` 移入 MonitorChannel（RightPanel re-export 跟着改） |
| `components/right-panel/GraphsChannel.tsx` | 删除（被 MonitorChannel 取代） |
| `components/RightPanel.tsx` | 移除 graph/tools 两分支，改 `monitor` 分支渲染 MonitorChannel；signals 把 tools attention 并入 monitor |

## 3. channel 模型与迁移

`lib/right-panel-channels.ts` + `components/right-panel/channel-tabs.ts`：

- `PanelChannel` = `"files" | "monitor" | "canvas"`；`PANEL_CHANNELS` = `["files","monitor","canvas"]`。
- `channel-tabs.ts`：移除 graph/tools 条目；monitor label key `rightPanel.monitor`，icon 复用 graph。
- `emptyPreferences`/`parsePreferences`：primaryWidths 改 files/monitor/canvas。
- **迁移**（parse 内加性，version 保持 1）：stored `pinnedChannels` 含 `graph` 或 `tools` → 映射 `monitor`（normalizeChannels 去重）；`primaryWidths.graph`/`tools` → monitor 兜底（取较大者或 graph 优先）。
- signals：`monitor` 承载 count badge（graph runs 数）+ attention dot（`statusNeedsHuman(status)`）。

## 4. i18n

- 新增 `rightPanel.monitor`（EN "Run Monitor" / ZH "运行监控"）。
- 复用现有 inspector/graph/status 键；移除仅 tools/graph channel 用的标签键（若无引用）。
- en/zh 对齐（messages-parity）；copy guard 零容忍。

## 5. 测试

- unit：`right-panel-channels` parse 迁移（graph/tools pin→monitor、width 兜底、去重）；channel-tabs 无 graph/tools；RightPanelSummary 渲染测试改 import。
- e2e：更新 `graph-tab.spec.ts`（channel 名/结构）；新增 monitor 用例——① graph run 选 node 同屏 inspector；② host run（无 graph）默认 inspector 可达；③ graph/tools pin 迁移后 monitor 仍 pinned。
- 验证：typecheck/lint（copy guard/file-sizes）/unit/build:web 本机；纯前端无 test:go；e2e 在 106。

## 6. 分阶段提交

1. `refactor(settings): extract MonitorChannel composing run inspector + graph activity`（新组件 + GraphActivityPanel onInspectRun；旧 channel 暂留）。
2. `refactor(settings): merge graph and tools channels into Run Monitor`（channel 模型移除 graph/tools + 迁移 + RightPanel 接线 + 删 StatusChannel/GraphsChannel + i18n）。
3. `test(e2e): cover the Run Monitor channel`（unit + e2e）。

## 7. 风险与权衡

- 非 graph run 检查可达性：靠 inspectorRunId 默认兜底；e2e ② 钉住。
- fetch 时机：inspector hooks 对 null no-op；GraphActivityPanel 仅挂载轮询；合并后 channel 激活才挂载，行为不变。
- 宽度：inspector + graph 列表同屏需空间；medium 折叠 inspector。
- 习惯 graph/tools 的用户：pin 迁移保留固定偏好；独立 tools 入口消失需适应。
- 收益：消除「进度→切 Status 看上下文」跳转。

## 8. 后续（不在本期）——实施后状态（2026-12-22 更正）

- run 卡片聚合本次产出（child `submit_result.artifactRefs`）+ 一键预览（复用 ArtifactCanvasTab）
  ——Qoder「产出」栏的对应。**已实施**（`cd69840`）：经既有 `GET /v1/runs/{metaRunId}/children`
  聚合去重（含 fan-out 实例），`onOpenArtifact` 线 RightPanel → MonitorChannel →
  GraphActivityPanel，复用 ArtifactCanvasTab；unit + Linux e2e。
- 进程条（BackgroundDelegationStrip）统一运行态摘要（@hero persona / active graph run / delegation）。
  **部分**：persona 头部已加（`6f51b03`），delegation 摘要本就存在；**active graph run 摘要未做**
  （`components/BackgroundDelegationStrip.tsx:34-37` 的 headline 只有 persona + delegation 计数）。
- 可隐藏迷你状态条（Qoder ⌘⇧S 的对应）。**已实施**（`cd4539a`，见
  `docs/plans/2026-12-21-mini-status-bar-design.md`）。

## 9. 实施记录与偏离（2026-12-22 更正）

实际以**单个提交** `1e3c61a` 落地（19 文件：MonitorChannel 新建 + GraphActivityPanel
`onInspectRun` + channel 模型/迁移 + RightPanel 接线 + StatusChannel/GraphsChannel 删除 +
i18n + unit + e2e 更新同 commit），未按 §6 拆三段；拆分与否的理由未记录。

与原设计的偏离：

- **布局顺序**（§1）：计划「summary 顶 + inspector（可折叠）+ graph runs 列表底」，实际为
  summary → graph → inspector，inspector 在底（`components/right-panel/MonitorChannel.tsx:50-74`、
  `app/globals.css:352-358`）；**inspector 整体折叠未做**（仅条目级 `<details>`），
  「窄面板 medium 折叠优先」也无对应媒体查询。
- **node 点击是双动作**（§2 只写了回调）：展开 node 行同时触发 `onInspectRun(childRunId)` 与
  行内检查点 inspector 展开（`components/GraphActivityPanel.tsx:296-299`）——行内快速预览与
  RunInspectorPanel 切到 child Run 并存，不是二选一。
- **测试落点与 §5 不同**：pin/width 迁移由 unit 钉住（`tests/unit/right-panel-channels.test.ts:649`
  起的迁移组）；e2e 覆盖 channel 更名/结构（`tests/e2e/graph-tab.spec.ts:52`）、tab/launcher/
  计数徽章/宽度隔离（`tests/e2e/right-panel-lanes.spec.ts`）、node 行内检查点 inspector
  （`tests/e2e/graph-node-inspector.spec.ts`）、host run 默认 inspector（`tests/e2e/run-inspector.spec.ts`）。
  计划 e2e ①「选 node → inspector 切到 child Run」的**切换断言**未见对应 spec（点击 graph node
  的 e2e 只断言行内 inspector）；③「迁移后 monitor 仍 pinned」由 unit 覆盖、无 e2e。
- i18n 与 §4 一致：`rightPanel.graphs`/`rightPanel.status` 删除、`rightPanel.monitor` 新增
  （EN "Run Monitor" / ZH "运行监控"）。