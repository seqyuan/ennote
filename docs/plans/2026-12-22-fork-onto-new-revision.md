# Fork 指向新 revision：断供换模型后的续跑设计（2026-12-22）

> 状态：**五个阶段全部已实施并推送**（2026-12-22）。本文是设计记录，按 AGENTS.md
> 「Repository Hygiene」随仓库提交；实施偏离原设计之处（阶段 3 改为 dry-run 预览）保留在 §D4b。
> 提交：`8332ca5` 身份比较 → `44c15fa` toRevision 接线 → `41d58a8` dry-run 预览 →
> `9980fd9` 手册 → `61d8c52` 错误码清单补登 → `aab50d1` UI。
> 验证：106/node01 linux-amd64 gofmt 干净、`go build ./...`、`go test -race ./...` 45 包 ok / 0 FAIL；
> 本地 typecheck / lint 四守卫 / 契约样本 143 current / 覆盖棘轮 140/173 / hygiene / 单测 686-687。
> **浏览器端验证已补**（2026-12-22）：`tests/e2e/graph-fork-ui.spec.ts` 在 Linux 栈（node01）以真实
> Chromium + live Worker + scripted provider 跑绿——同 revision 与换模型 onto 新 revision 的
> 「预览 → 确认 → fork」，provider 调用计数钉住保留/重跑；全套件 e2e 绿。
> 触发：用户提出「超出 token plan 或没钱断了，充值或切模型之后任务怎么恢复」。
> 核实结论见 `2026-12-21-meta-run-recovery-semantics.md` §8。所有引用均已实读。

## 0. 先把「能承诺什么」说清楚

**充值后 resume 已经可用**，不需要新代码：hold 上限（默认 8 次 / 30 分钟，
`infra_hold.go:33-34`；已可 per-graph 声明）耗尽后 flow 失败，而 `ResumeFlowRun`
接受 failed（`store/agent_flow_runs.go` 的 `WHERE state IN ('cancelled','failed')`），
已完成 checkpoint 不重放。**这条路是通的。**

**换模型后继续：目前不行，且本设计也不能完全解决。** 原因是模型绑定的层级：

- 模型在 `HeroDefinition.ModelBinding.ModelProfileID`（`domain/hero.go:98-104`），
  即**绑在 Hero revision 上**。
- `OverridableFields` 虽已声明，但全仓恒为 `[]string{}`
  （`graphrun/service.go:305`、`store/hero_discovery.go:64`），是保留字段，**没有 run 级模型覆盖**。
- freeze 把整个 `hero.Definition` 冻进 `node.HeroDefinitionJSON`（`graphrun/freeze.go:148-152`）。

所以换模型 = 改 Hero = 新 Hero revision = 新 Graph revision。**该 Hero 对应的 task
执行身份必然变化，其 checkpoint 在新 revision 下不可携带**——携带就等于让新 run
声称一份不是在自己配置下产出的工作。

**本设计能买到的是「部分续跑」**：只改一个 Hero（比如贵的 writer）的模型时，
其余 task 的已完成工作全部保留，只重跑身份变化的那些。以及更一般的
「从新 revision 继续，只重跑真正变了的部分」。**不是「换模型后全部工作照旧」。**
这一点必须在 UI 与手册里明说，否则用户会以为换模型无损。

## 1. 今天为什么不行

`graphrun.Fork` 逐字复用源 run 的冻结计划（`graphrun/fork.go:60-64`：
`FlowVersionID`/`DefinitionJSON`/`ConfigDigest`/`InputsJSON` 全部取自 snapshot）。
API 的 body **只有 `fromTask`**（`api/graph_runs.go:216-218`）。

fork.go 的注释已经论证了为什么不接受参数覆盖：
「an ancestor's goal was resolved against the old vars, so changing them while
inheriting its completed state would break the very audit chain the fork exists to
preserve」。**同一论证适用于换 revision**——所以不能简单地「让 fork 接受新 revision
并照旧复制 checkpoint」，那正是它拒绝的事。

## 2. 设计：身份门控的继承（identity-gated inheritance）

核心规则：**只携带执行身份可证明未变的 checkpoint；其余重跑；携带的明确标注来源。**

### D1 目标 revision 可选

`POST /v1/sessions/{id}/graph-runs/{runId}/fork` 的 body 增加可选 `toRevision`：

- 缺省 = 源 run 的 revision → **今天的行为逐字不变**（回归风险局限在新分支）。
- 指定时必须是**同一 Graph id 的已发布 revision**，不是任意图。跨图 fork 不在范围内。
- `fromTask` 必须存在于**目标** revision（今天校验的是源 revision，`fork.go:56-59`）。

### D2 执行身份的定义与比较

对目标 revision 走一次正常 freeze，得到每个 task 的冻结节点。对源 run 中
`fromTask` 的**已完成传递祖先**（`transitiveAncestors`，`fork.go:86-101`），
逐 handle 比较身份：

| 身份分量 | 来源 |
|---|---|
| Hero revision | `node.HeroVersionID` |
| Skill 内容 digest | `node.FrozenSkills` |
| Hero 完整定义（**含模型绑定**、工具、authority） | `node.HeroDefinitionJSON` |
| 解析后的 goal | `node.GoalDigest` |
| 预算 ceiling | `node.BudgetJSON` |
| 验收条款 | `node.Acceptance` |
| 调度语义 | `ReadOnly` / `Writes` / `Optional` |
| fan_out 实例数 | 冻结输入解析出的 count |

**全部相等 → 携带**（state=completed、output_ref、inherited verdict，与今天一致）；
**任一不等 → seed pending**（重跑）。

比较必须**语义化而非字节化**：`HeroDefinitionJSON` 内含 map（如 modelOptions），
字节序不稳定。优先用既有 digest（`GoalDigest`、Skill digest、
`heroesource.SourceDigest`）；无 digest 的分量需 canonical JSON 后比较。
**这是本设计最容易出错的一处**，实现时必须先写一个「同一身份不同序列化顺序判等」的测试。

### D3 任务集可以不同

今天 `ForkFlowRun` 断言 `len(sourceNodes) == len(def.Tasks)`
（`store/agent_flow_fork.go:148-152`）。新 revision 可以增删 task，所以该断言必须
改成**按 handle 匹配**：

- 源有、目标无 → 丢弃（该 task 不再存在）。
- 目标有、源无 → pending。
- 两边都有 → 按 D2 判定。

`task_index` 以**目标** revision 为准（源的 index 可能与目标不同）。

### D4 溯源（大部分已存在，不新造）

现有机制已经处理了同 revision fork 的溯源，直接复用：

- `markInheritedVerdict` 给复制的验收裁决打 `inherited: true`，run 级摘要因此排除它
  （`store/agent_flow_fork.go:320-334`）。
- 复制节点 `child_run_id=NULL`、`child_run_ids_json='[]'`、`attempts=0`
  （`insertForkedNode` 的 INSERT）。
- `InheritedNodeUsage` 在 Inspector 时从源 run 派生继承用量，**不落库**
  （`agent_flow_fork.go:336-343`）。
- `forked_from_run_id` + `forked_from_task` 已记录来源；源 run 的 `flow_version_id`
  即可推出来源 revision，**无需新列**。

### D4b carried/rerun 清单：**改为 dry-run 预览（2026-12-22 用户确认）**

原设计写「清单在 fork 响应里返回」。**这与它自己的目的矛盾**：`Fork` 成功后立刻触发
`OnRunStarted`，run 已经开始跑，响应里的清单是**事后**告知，达不到「花钱前知情」。
且响应类型是共用的 `domain.RunAgentFlow`，加字段会污染领域类型。

改为独立的**只读预览端点**：
`GET /v1/sessions/{id}/graph-runs/{runId}/fork-preview?fromTask=&toRevision=`
→ `domain.ForkPreview{fromTask, toRevision, carried[], rerun[{task, reason}]}`，
**不创建任何 run**。

- 规划逻辑与 fork 共用 `planForkOnto`（它本来就不写库），所以预览与实际 fork
  **必然一致**，不会出现「预览说保留、实际重跑」。
- DTO 放 `domain`（可移植报告），api 用 func 字段接线，遵循既有解耦模式。
- reason 面向读者、不是稳定码：`execution identity changed in the target revision` /
  `no completed checkpoint in the source run` / `new in the target revision` /
  `replayed from fromTask` / `downstream of fromTask`。
- 阶段 4 的 UI 相应改为「预览 → 确认 → fork」两步。

### D5 幂等键必须含目标 revision

今天 `replayForkByKey(forkedFromRunID, fromTask, idempotencyKey)`
（`agent_flow_fork.go:154-160`）不含 revision。加了 `toRevision` 后，
**同一 key 换目标 revision 必须被拒**（与今天「同一 key 换 fromTask 被拒」同规则），
否则会返回一个目标不同的旧 fork。需要把 `toRevision` 纳入幂等唯一性判定。

## 3. 不做什么

- **不做 run 级模型覆盖**。那会绕过冻结配置的审计保证，是比本设计大得多的改动，
  且与 AGENTS.md 的不可变 revision 方向冲突。
- **不携带身份变化的 checkpoint**，即使「看起来差不多」。差一个分量就重跑。
- **不接受 vars/inputs 覆盖**，理由与今天完全相同（祖先 goal 已按旧 vars 解析）。
- **不做跨 Graph fork**。
- **不动 resume 的配置冻结语义**。充值后续跑走 resume，不走 fork。

## 4. 分阶段提交

1. `feat(worker): compare frozen task execution identity across revisions`
   （纯函数 + canonical 比较 + 「同身份不同序列化顺序判等」测试；不接线）
2. `feat(worker): let a fork target another published revision of the same Graph`
   （`toRevision` 解析 + 校验 + 按 handle 匹配 + 身份门控继承 + 幂等键含 revision）
3. `feat(worker): report which checkpoints a fork carried and which it re-ran`
   （响应清单；契约 schema + 样本 + 生成 TS）
4. `feat(settings): fork onto a newer revision from the run card`
   （UI 入口 + carried/rerun 说明 + i18n）
5. `docs: document continuing after a provider cutoff`（手册双语：充值走 resume、
   换模型走 fork 且只保留身份未变的工作）

每个提交自带测试；改 sampled response 形状要按 AGENTS.md 更新样本并登记 ratchet。

## 5. 测试计划（wiring，不是纯函数）

- **同 revision fork 行为逐字不变**（回归闸门：既有 fork 测试全绿）。
- 改一个 Hero 的模型 → 该 Hero 的 task 重跑，其余已完成祖先保留输出与继承用量。
- 只改预算/验收/goal → 对应 task 重跑，其余保留。
- 目标 revision 增删 task → 按 handle 匹配，index 以目标为准。
- 同一身份、不同 JSON 序列化顺序 → **判等**（D2 的核心风险）。
- 同一幂等 key 换 `toRevision` → 拒绝。
- `toRevision` 指向未发布/别的图 → 拒绝，错误码稳定。
- 源 run 保持只读，审计链不被污染。

## 6. 风险与权衡

- **最大风险是身份比较的假阴性/假阳性**：判等过松会把不同配置的工作当成可携带
  （审计失真），过严会让本可保留的工作重跑（浪费 token）。前者更糟，所以默认从严：
  任何分量无法确定相等即视为不等。
- 放宽 `len(sourceNodes) == len(def.Tasks)` 触及 fork 的核心不变量，需要既有 fork
  测试全部保持绿作为闸门。
- 用户预期管理：这不是「换模型无损续跑」。UI 必须显示哪些会重跑，否则用户会在
  不知情下花掉重跑的钱。
- 收益边界：若所有 task 共用同一个 Hero，换模型后**什么都保留不了**，本设计对该
  场景无收益。是否值得做，取决于实际图里 Hero 的分布——建议实施前先看内置模板
  （每 task 一个局部 Hero，所以模板场景收益明显）。

## 7. 决策记录（2026-12-22，用户确认）

1. **接受「部分续跑」边界**：明知换模型会重跑用到该 Hero 的 Task、整图共用一个 Hero 则
   什么都保留不了，仍选择实施。契约、手册、UI 三处都明写这个边界。
2. **`toRevision` 只允许同一 Graph 的已发布 revision**：采纳，跨图 fork 不在范围内。
3. **清单改为 dry-run 预览**（原问题「只在 fork 响应里返回够吗」被否决）：fork 成功即触发
   `OnRunStarted`，事后清单达不到「花钱前知情」。改为独立只读端点，见 §D4b。