# 可隐藏迷你状态条（Mini Status Bar）设计（2026-12-21）

> 状态：**已实施并推送**（提交 `cd4539a`，后续 e2e 修正 `4ef6245`、`4db8497`）。提交时记录：
> 本机 typecheck/lint/unit/build:web 通过，e2e 已写未跑（Linux 验证主机当时不可达）。
> **2026-12-22 补验**：e2e 在 Linux 栈（node01）全套件跑绿；快捷键测试的 hydration 竞态
> （SSR 标记先可见、监听未注册时按键被丢，负载下可复现）已修——seeded hidden 偏好让
> client-only 的 restore 按钮成为确定性 hydration 信号。本文按 AGENTS.md「Repository
> Hygiene」随仓库提交（docs/plans/ 是设计记录）；实施偏离原设计之处见 §9。
> 来源：方案 §8.3，对应 Qoder「任务监控」可 ⌘⇧S 隐藏（截图「隐藏任务监控 ⌘+⇧+S」）。

## 0. 目标与定位

一条紧凑的「迷你状态条」，一行概括当前运行态，可用快捷键隐藏/显示。填补 ennote 现状缺口：关掉右侧面板后，运行态只能回 composer 或重开面板看。

**与现有表面的职责划分（避免重复）**：

| 表面 | 职责 | 本方案 |
|---|---|---|
| composer-status-line | prompt 展开/config 提示（policyUnavailable/expanding/expandDiag） | 不变 |
| **Mini Status Bar（新）** | 运行态概览：persona / run 状态 / graph 进度 / attention 计数 | 新增 |
| Run Monitor channel | 详细 run 进度 + 冻结上下文 | 不变 |
| delegation strip | delegation 明细（含 persona header） | 不变 |
| AttentionPanel | 跨 session attention 列表 | 不变（mini bar 只显计数 badge） |

## 1. 位置与形态

- **位置**：TopBar 内一个紧凑 status chip，置于 BranchControl 之后、ThemeControl/面板开关之前。TopBar 常显、不占额外垂直空间，且与右侧面板解耦（关面板仍可见）。
- **点击 drill-down**：点击 mini bar 直接展开右侧面板并定位 Run Monitor channel（`useRightPanel.openShell()` + `openChannel("monitor")`）。摘要 → 点击 → 详细，自然衔接。
- **形态**：一行分段，各段条件显示（轻量版，不自行 fetch graph 进度——详情交给点击后的 Run Monitor）：
  `[@hero] · [run 状态] · [attention badge]`
  - persona：已寻址 Hero `@handle`；无则 `Host`。
  - run 状态：running / waiting / idle（经 `runStatusText` copy 层）。
  - attention：`pendingCount > 0` 时显计数 badge。
  - graph 进度（可选增强）：若后续要在 bar 上显 `done/total`，仅活动 run 时轻量 fetch；本期靠点击 drill-down 看详情，bar 不 fetch。
- **窄屏**：medium/narrow 下缩为图标态（仅 run 状态点 + attention badge），避免挤占 TopBar。

## 2. 数据源（复用现有，不另起同步流）

- persona：`composer.selectedHeroId` + `composer.heroes`（ChatWindow 已派生 persona）。
- run 状态：`RunView.status` / `activeRun`。
- attention：`useAttention(projectId).pendingCount`（AttentionPanel 同源）。
- graph 进度：**本期不在 bar 上 fetch**——点击 drill-down 到 Run Monitor 看详情（零额外请求）。若后续增强要在 bar 显 `done/total`，仅活动 run 时轻量 fetch `/v1/sessions/{id}/graph-runs`，并抽共享 hook 避免与 MonitorChannel 双轮询。
- 点击 handler：`useRightPanel.openShell()` + `openChannel("monitor")`（AppShell 持有 panel，经 TopBar 传入）。

约束（AGENTS.md）：复用现有 fetch/事件基底，不新建进度通道；未来 Relay 可多路复用。

## 3. 隐藏与快捷键

- **快捷键**：⌘⇧S（mac）/ Ctrl+Shift+S（win/linux）切换隐藏。window keydown 监听（仿 AppShell 现有 focus-trap 监听模式）；输入框聚焦时不拦截普通输入（⌘⇧S 组合不与文本输入冲突）。
- **持久化**：独立 localStorage key `ennote:mini-status:v1:{projectId}` = `{ hidden: boolean }`，随 Project（复用 right-panel preferences 的 per-project 模式）。
- 隐藏后 TopBar 不渲染 chip；快捷键可恢复。提供一个显式 toggle（chip 上的收起按钮 + TopBar 恢复入口）供无快捷键场景。
- 快捷键冲突：注册前检测与现有绑定冲突（当前无全局快捷键系统，⌘⇧S 空闲）。

## 4. 组件与改动

| 文件 | 改动 |
|---|---|
| 新增 `components/MiniStatusBar.tsx` | 一行状态 chip；聚合 persona/run/graph/attention；条件分段；收起按钮 |
| 新增 `hooks/useMiniStatus.ts` | 聚合数据源 + 隐藏偏好读写 + 快捷键监听 |
| `components/TopBar.tsx` | 接入 MiniStatusBar（BranchControl 后）；传 run/persona/attention props |
| `components/AppShell.tsx` | 向 TopBar 传 run 状态/persona/attention（已有 state） |
| `lib/mini-status.ts`（可选） | 隐藏偏好 parse/serialize（纯函数，可测） |
| i18n | `topbar.miniStatus.*`（persona/run/graph/attention/隐藏/恢复 aria） |
| CSS | `.mini-status-bar` chip 样式 + 窄屏图标态 |

## 5. 测试

- unit：隐藏偏好 parse/serialize（per-project、malformed 兜底）；快捷键切换逻辑；分段条件渲染。
- e2e：① chip 显示运行态（persona/run/graph/attention）；② ⌘⇧S 隐藏/恢复 + reload 持久；③ 关右侧面板 chip 仍可见；④ attention badge 点击导航。
- 验证：typecheck/lint/unit/build:web 本机；e2e 在 106。

## 6. 分阶段提交

1. `feat(chat): mini status bar aggregating run state in the top bar`（组件 + 数据聚合 + TopBar 接入 + i18n）。
2. `feat(chat): hideable mini status bar with shortcut and per-project preference`（快捷键 + 持久化 + toggle）。
3. `test(e2e): cover the mini status bar`（unit + e2e）。

## 7. 风险与权衡

- graph progress fetch 增加请求：仅活动 run 时 fetch + 节流；与 MonitorChannel 共享 hook 避免双轮询。
- attention 与 AttentionPanel 重复：mini bar 只显计数 badge + 导航，不重复列表。
- TopBar 窄屏空间：图标态降级。
- 快捷键系统缺失：本方案引入首个全局快捷键，需建最小注册/冲突检测约定（后续快捷键可复用）。
- 收益：关面板仍瞥见运行态 + 快速收起；成本：新组件 + 首个全局快捷键 + 一处 graph fetch。

## 8. 决策状态

1. **位置**：✅ TopBar chip（常显、不占垂直空间）。
2. **graph 进度**：✅ 轻量版——bar 不 fetch graph 进度，点击 drill-down 到 Run Monitor 看详情（用户确认点击交互）。零额外请求；bar 上显 `done/total` 留作后续增强。
3. **快捷键** ⌘⇧S：✅ 已实施（`hooks/useMiniStatus.ts:38-47`，⌘⇧S / Ctrl+Shift+S；e2e 钉住隐藏/恢复）。
4. **隐藏偏好**：✅ 独立 per-project localStorage key（简单）。
5. **点击行为**：✅ 点击 mini bar 展开右侧面板并定位 Run Monitor channel。

## 9. 实施记录与偏离（2026-12-22 更正）

实际以**单个提交** `cd4539a` 落地（11 文件：组件 + hook + 偏好纯函数 + TopBar/AppShell 接线 +
i18n + CSS + unit + e2e 同 commit），未按 §6 拆三段；拆分与否的理由未记录。其后两个 e2e 修正：
`4ef6245`——mini bar 在 TopBar 渲染 run-status 文案，页面级 `getByText` 同时命中 bar 与 timeline，
断言收窄到 chat-messages；`4db8497`——idle 断言改为实际发布的小写文案。

与原设计的偏离：

- **窄屏图标态未实施**（§1/§7）：TopBar 无条件渲染 chip（`components/TopBar.tsx:125-132`），
  `app/globals.css:115-138` 无 mini-status 媒体查询。窄屏降级仍是缺口。
- **快捷键冲突检测未建**（§3）：实现为直接注册 window keydown（`hooks/useMiniStatus.ts:38-47`），
  无注册表/冲突检测。⌘⇧S 与现存全局绑定不冲突（设置页 ⌘K 聚焦搜索，
  `components/settings/SettingsPage.tsx:113-117`；ModelSelect 方向键与 AppShell Tab focus-trap
  属局部导航）。原 §3「当前无全局快捷键系统」的前提在写下时就不成立——⌘K 于 2026-12-16
  （`1a0e593`）已存在。
- **测试落点与 §5 不同**：unit 只覆盖偏好 parse/serialize（`tests/unit/mini-status.test.ts`）；
  快捷键与渲染的验证落在 e2e（`tests/e2e/mini-status.spec.ts` 两条：idle 运行态 + 点击
  drill-down，面板关闭时 chip 可见，覆盖计划 ① 的运行态部分与 ③；Ctrl+Shift+S 隐藏/恢复，
  覆盖计划 ② 的快捷键部分）。计划 ② 的 **reload 持久**与 ④ **attention badge 导航**无 e2e 覆盖
  （reload 的存储规则由 unit 间接钉住；mock 的 attention 列表恒为空）。