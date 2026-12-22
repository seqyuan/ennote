# meta-Run 恢复语义与账本原子性设计（2026-12-21）

> 状态：**D1 / D2 / D4 / D5 / S7 已实施并推送**；D3 核实后**有意不做**；
> D2b 的账本幂等与「收敛轮次计数 + 节点重置同事务」**均已实施**；
> D4b 核实后**大部分不需要**（逐项理由见各节）。各节标注了自己的提交与验证结果。
> 本文是设计记录，按 AGENTS.md「Repository Hygiene」随仓库提交；实施偏离原设计之处逐条保留。
> 触发：本轮 review 发现 `docs/reviews/2026-12-21-graph-design-review-and-implementation.md:11`
> 「Graph 运行时与数据模型本就成熟」的判断与代码不符。下列缺陷全部在运行时，不在 UX。
> 依据：全部论断均已实读代码核对，引用为 `path:line`。

## 0. 一个根因，七个症状

meta-Run 缺两样东西：**一个 generation 令牌**（谁有权写这个 flow 的状态）和**一次原子提交边界**
（节点迁移 + 账本 + 输出要么一起成立，要么一起不成立）。现有代码把这两件事拆散在多个
非原子步骤里，于是恢复、并发、预算、审计四个面同时漏。

| # | 症状 | 证据 |
|---|------|------|
| S1 | 编排器 goroutine 无 recover；`GetRun` 失败直接 return → flow 永久 `running`，无日志/事件/Attention | `internal/agentflow/orchestrator.go:121`、`:137-140`、`:237-240`；对比 `internal/runs/coordinator.go:315-321` 有 recover |
| S2 | 无单飞：`Start` 每次调用都新起 goroutine，无注册表/无 epoch | `orchestrator.go:110-122`（全文件无 active map/mutex） |
| S3 | `UpdateFlowState` 无状态守卫 → cancelled 可被 completed 覆盖；同文件 `TerminateAnchor` 却有守卫 | `internal/store/agent_flow_runs.go:350-353` vs `:405-406` |
| S4 | 账本非原子（UPDATE 后另起 SELECT）；记账在 CAS **之前**；错误被丢弃 → DB 故障时 total=0，**预算检查静默跳过** | `agent_flow_runs.go:363-378`；`orchestrator.go:532-533`（`usage, _` / `total, _`）vs `:602` 的 CAS |
| S5 | flow 级预算只在子 Run 终态后比较，派发前无预留 → 并行批次/fan-out 期间可超支一整批在飞 child | `orchestrator.go:534`、派发路径 `:460-519` |
| S6 | 声明输出端口无同名 task 时，静默绑定「按 handle 排序最后一个完成任务」的 payload；发布校验不检查端口↔handle | `orchestrator.go:1127-1152`（`_ = port` 丢弃声明）；`internal/agentflow/validate.go` 只校验 `terminal.Output`（`:164`） |
| S7 | 收敛重置的 CAS 错误被吞，轮次计数与重置不同事务；fan-out 恢复把 `Attempt=0` | `orchestrator_convergence.go:79-89`；`orchestrator_fanout_retry.go:59-67` |

**附带的事实更正**：`orchestrator.go:220-221` 注释声称 reconcile「每轮重跑作为 double-start 安全网」，
实际 `reconcileCrashedNodes` 只在 `for` 循环**外**调用一次（`:222`）。注释与代码不符，属
「状态词必须与事实一致」同一类缺陷，本设计一并修正。

**可观测性现状**：`agentflow`/`graphrun`/`runs`/`events`/`projection` 五个包 `slog.` 命中数均为 **0**。
`events/hub.go:66-85` 丢弃 live 事件无计数；`events/writer.go:96,166` 的 `LiveSeq` 以 `UnixNano`
为基，不是单调连接序列，也无 connection epoch。这解释了为什么「可观测性」是重点却无从下手。

## 1. 设计决策

### D1 单飞编排器：run epoch 作为写权限令牌（解 S2/S3）

> **实施状态（2026-12-21）**：**D1 已实施并提交 `1e2e3af`**。106 linux-amd64 验证：gofmt 干净、
> `go build ./...`、`go test -race ./...` 45 包 ok / 0 FAIL；本地与已验证树逐字节一致。
> D2–D5 未实施。迁移 `0020_flow_orchestrator_epoch.sql`；令牌经 `domain.WithOrchestratorEpoch`
> 走 context，在**唯一持久化边界**（SQL）强制，而非改 53 个写入点的签名。
> 实施中有三处偏离本设计，记录如下。

- 迁移新增 `run_agent_flow.orchestrator_epoch INTEGER NOT NULL DEFAULT 0`。
- `Start` 先取号：`UPDATE run_agent_flow SET orchestrator_epoch = orchestrator_epoch + 1
  WHERE run_id = ? RETURNING orchestrator_epoch`。取号失败即不启动。
- 编排器携带该 epoch；**所有** flow 状态写入附带 `AND orchestrator_epoch = ?`。
  旧 goroutine 的下一次写入 CAS 失败 → 立即退出，不再依赖「观察到 terminal 才退」
  （`orchestrator.go:241-244`）。
- `UpdateFlowState` 补状态守卫，与 `TerminateAnchor:405-406` 对齐：terminal 状态不可被非 terminal 覆盖。
- ~~进程内注册表只作为快路径去重~~ **未做，且不需要**：DB epoch 单独已足够，进程内注册表是
  多余抽象。循环顶部读一次当前 epoch 并比对，就是让旧 goroutine 离开的那个机制；
  SQL 守卫只是两次迭代之间写入的兜底。

**实施中发现并一并修掉的同类漏洞**：`SetAnchorRunning` 只挡 `status <> 'succeeded'`，
被取代的编排器能把 **cancelled/failed 的 anchor 翻回 running**。不能收紧成「非终态」——
resume 正依赖 cancelled→running。正解是给它加 epoch 守卫（经 `agent_runs.id` 关联）。
零匹配行仍返回 nil，保持原语义：否则调用方会把「anchor 已 succeeded」变成一条多余的
`flow_failed` 事件。

**另一处**：`SetConvergenceRounds` 原本不检查 `RowsAffected`，被守卫拒绝时返回 nil，
调用方会以为轮次已持久化。改为零匹配行返回 `sql.ErrNoRows`，与 `UpdateFlowState` 一致。

**终态定义收敛**：新增 `domain.TerminalFlowStates` + `FlowStateListSQL`，`Terminal()` 改为读同一
列表，照 `RunStatusListSQL` 的既有范式——避免 SQL 与状态机各自拼一份子集而漂移。

**文件尺寸棘轮**：`agent_flow_runs.go` 加到 620 行，超过记录的 561 天花板。**没有抬高天花板**
（那正是本轮 review 批评的棘轮倒退），而是按仓库既有做法拆分：anchor 生命周期移到
`agent_flow_runs_anchor.go`，epoch 方法并入 `flow_epoch.go`，回落到 539 行。

为什么不用进程内锁：resume 与 crash recovery 跨越进程生命周期，进程内锁无法表达「上一世的
编排器已失效」。epoch 与 AGENTS.md 要求的 connection generation 同构，未来 Relay 可直接复用。

### D2 一次原子提交边界（解 S4/S7）

> **实施状态（2026-12-21）**：**D2 已实施并提交 `b134f80`**（账本原子化 + fail loud +
> 重置 CAS surfacing + fake 保真度修正）。106 linux-amd64：gofmt 干净、`go build ./...`、
> `go test -race ./...` 45 包 ok / 0 FAIL；本地与已验证树 20 文件逐字节一致。
> **单事务 fold 拆出为 D2b，未做**，理由见下。

原设计：fold 一个 child 的结论 = 单事务内 ① 节点状态 CAS → ② 账本增量 → ③ 输出 ref，
**先 CAS 后记账**，CAS 输了什么都不写。

**本次已做**：

- `AddTokenUsage` 改 `UPDATE ... RETURNING total_tokens_used`，去掉随后那条 SELECT。
  返回值现在是**本次增量产生的**总数，不再可能读到并发写者的增量。
- 新增 `foldChildUsage` / `ledgerTotal` 两个助手，把「读用量 + 记账」的错误统一上抛。
  4 个站点改为 fail loud：`foldHeroChild`、`runFanOutTask` 的 round 计费、
  `waitAndFoldAny` 的超时结算、`reconcileCrashedNodes` 的恢复计费与账本读取。
- 重置 CAS 不再 `_ =` 吞掉：收敛回边重置、崩溃恢复的 attempt 重置、恢复路径的完成 CAS。
  统一规则——`ErrCheckpointConflict` 视为良性（已被他人结算），其他错误上抛。
  `orchestrator_settle.go` 那句「the counter cannot be lost or applied twice」的注释
  在错误被吞时并不成立，已改写。

**两处有意不改**（改了会更糟，不是遗漏）：

- `accountCancelUsage`：注释明写「losing a token count is not as bad as leaving the
  stop unrecorded」。让账本错误失败掉取消，等于用记账问题惩罚用户的停止操作。
- `foldCompletedCancelTarget`：同为取消路径，注释明写多项豁免「the user already
  stopped the flow」。

两者由新测试 `TestCancelStillRecordsWhenTheLedgerFails` 钉住：账本失败时取消**仍须**落为
cancelled。变异验证显示，把错误改回吞掉后，另两个测试立刻看到 flow 变成 `completed`
——正是「账本不可用却静默通过」的原缺陷。

**顺带修掉一个 fake 保真度缺口**：生产适配器 `OrchestratorStore.UpdateNode` 把 store 的
`ErrFlowNodeStateConflict` 映射成 `agentflow.ErrCheckpointConflict`，但 `fakeStore` 的
CAS 失败返回的是无关哨兵 `errFakeConflict`（`conflictError` 无 `Is` 方法）。于是任何
按 `ErrCheckpointConflict` 分支的生产代码，在 fake 下都会把「已被结算」的良性冲突读成硬失败
——`TestConvergenceIndependentCounters` 正是这样被暴露的（两条同 From 的规则重置同一节点，
第二条的 CAS 必然输）。给 `conflictError` 加 `Is` 使其匹配 `ErrCheckpointConflict`，
让 fake 与适配器一致。**教训：让生产代码开始按某个哨兵分支时，必须核对 fake 是否建模了它。**

**D2b：记账幂等 + 收敛同事务（均已实施）**

> 实施状态：账本幂等**已实施并提交 `da5b8d8`**。106 linux-amd64：
> gofmt 干净、`go build ./...`、`go test -race ./...` 45 包 ok / 0 FAIL；
> 8 个文件与已验证树逐字节一致。
> 「收敛轮次计数 + 节点重置同事务」**已实施**（2026-12-22），与记账不耦合，
> 走独立事务型 store 方法 `CommitConvergenceRound`（实施记录见本节末）。

原方案是「单事务内先 CAS 后记账」。**实施时改成了按 child 幂等**，理由是这样既更简单也更正确：

- `total` 被穿进 4 条失败路径（`holdInfraFailure` / `settleAttemptFailure` /
  `foldBlockedHeroChild` / 超时结算），重排会同时改变它们的语义。
- 更根本的是：**child 花了那些 token，与谁赢 CAS 无关**。记账不该以赢 CAS 为条件；
  该保证的是「只记一次」。幂等键直接给出这个保证，且不动任何失败路径。

做法：新表 `flow_child_usage(flow_run_id, child_run_id, tokens, folded_at)`，
PK `(flow_run_id, child_run_id)`（迁移 0021）。`FoldChildUsage` 在**一个事务**内
`INSERT ... ON CONFLICT DO NOTHING` 认领 + 增量：

- 重放发现行已存在 → 加零，返回持久总额。
- 增量被拒（epoch 守卫）→ 整个事务回滚，**认领也撤销**，child 仍可被记账。
- 键按 (flow, child)，所以同一 child id 在另一个 flow 里是各自独立的计费。

**载体选择改过一次，值得记**：最初照抄根账本 `root_reconciled_at`，把键做成
`run_budgets.flow_reconciled_at` 列。理由是 `createChildRunTx` 总会插入该行——
生产确实如此，但**child provider 是一个 seam**，orchestration 的 E2E provider
根本不写任何数据库行。三个 graphrun E2E 测试因此以「read child budget row: no rows」失败。
把记账耦合到委派 substrate 的行是否存在，是错的设计。改成自包含表、**无外键**：
它记录的是「账本做过什么」，不是「child substrate 恰好持有什么」。

两条取消路径也改用它——它们的注释原本就声称「exactly once」，现在才成真。
`AddTokenUsage` 保留为原始增量，仅供零增量读总额，并在接口注释里写明。

**一个窄升级窗口，选择记录而非猜测**：node 已 completed 的 child 永不被重 fold，
所以不会重复计费；node 仍 running 的 child 可能已被旧路径记过账，而该状态与「尚未记账」
不可区分。升级时恰好落在此窗口的 run 可能被多记一次。回填等于猜测，而猜测正是重复计费的成因。
已写进迁移注释。

**变异验证**：去掉幂等键后，重放记账 **2400 而非 1200**。

**又一次 fake 保真度缺口**：取消路径改用 `FoldChildUsage` 后，
`TestCancelLedgerWriteKeepsAConcurrentIncrement` 失败——fake 的新方法没建模
`AddTokenUsage` 里的 `concurrentUsage`（竞争写者增量）旋钮。生产用 `RETURNING` 读总额，
并发增量**会**被计入，所以该测试钉住的行为是对的，是 fake 少了建模。已补。
与 D2 的 `conflictError.Is` 同一类：**新增 store 方法时，fake 必须把它替代的方法所建模的
行为一并搬过来**，否则既有测试会以「产品回归」的面目失败。

**D2b 后半：收敛轮次计数 + 节点重置同事务（2026-12-22 实施）**

原缺陷：`applyConvergence` 把节点重置（逐节点 `UpdateNode`）与轮次持久化
（`SetConvergenceRounds`）拆成两次独立写。崩溃落在两者之间有两个方向的错：重置已落、
计数未落 → 恢复后从节点 pending 重跑、计数从旧值再增，等于**崩溃免费重授一轮**（与 S7
fan-out 同族）；计数已落、某节点重置报错 → 计数前进而循环路径仍 terminal，flow 空转到
`convergence_exceeded` 却没重跑它计数的循环。

做法：新增事务型 `CommitConvergenceRound(ctx, runID, rounds, resets)`，在**一个事务**内
持久化计数 + 应用全部 loop-path 重置，带 epoch 守卫。`execNodeUpdate` 从 `UpdateNode`
抽出（接受 `sqlExecer`，DB/Tx 通用），节点 CAS 逻辑零漂移；0 行节点匹配仍是良性（已被
重置），被取代 owner 的计数写 0 行 → 整个事务回滚。`applyConvergence` 改为收集重置后
一次提交；exceeded 路径在终结前提交计数（含更早规则的重置），保持原「计数先于终结」顺序。
与原方案「单事务内先 CAS 后记账」不同：这里原子化的对象是**计数 + 重置**，记账幂等
（`FoldChildUsage`）早已独立成立，两者不耦合。

fake 抽出 `applyNodeUpdateLocked` 共享 CAS 核心，`CommitConvergenceRound` 复用它并把
良性冲突跳过——独立计数器测试（两条规则重置同一节点，第二条 CAS 必输）仍按生产语义通过。

**原子性用真实 store 钉住**（`agent_flow_convergence_atomic_test.go`）：计数+重置同落；
被取代 owner 两者都不写；用 SQLite 触发器让节点重置中途 ABORT，断言**计数也回滚**
（这正是两写版本留下的窗口）；CAS 输时计数仍落。node01 linux-amd64：gofmt 干净、
`go build ./...`、`go test -race ./...` 45 包 ok / 0 FAIL；7 个文件与已验证树逐字节一致。

### D3 预算派发前预留（解 S5）——**有意不做（2026-12-21 用户决定）**

原方案：复用根账本的多维 CAS 预留范式（`internal/store/delegation_budget.go:60-86`，
回收以 `root_reconciled_at` 做幂等键，`:92-103`），派发前按 task ceiling 预留，
child 终态后结算差额。

**不做的理由**（核实后成立，不是省事）：

- **每个实际花钱的点已经被事前硬约束**。`internal/agent/loop.go:760` 每次模型调用**前**
  走 `AdmitModelCall` 预检，所以单个子 Run 的花费是事前硬上界，不是事后统计。
- 其余上界也已存在：`retry.max` 约束自动重试、`max_rounds` 约束收敛回边、
  `parallelism.max ≤ 16`（`domain/agentflow.go:501`）约束在飞数量、每 task 自己的 ceiling
  （来自 Hero 的 `DelegationPolicy.BudgetCeiling`，`graphrun/freeze.go:137-141`）。
- 所以 flow 级 `max_total_tokens` 只是**跨任务兜底**，最坏情况原则上可在发布时算出。
- **这是用户自己的 API 账单**：Ennote 本地优先、用用户自己的 Provider key，无平台计费。
  该预算防的是无人值守时的失控，而那些失控路径各自都已有上界。
- D3 要新增预留/结算/回收状态机，并处理崩溃、取消、infra hold 时的预留释放——
  **新增的失败面大于它堵的缺口**（缺口只是「一个并行批次在飞期间可能超出总额」，
  且每个 child 仍被自己的 ceiling 硬拦）。

「S5 是缺陷」与「S5 值得修」是两件事：`budget` 这个词与它实际做的事确有落差，
但优先级判断成立。手册现有措辞准确（「累计超过 Graph 预算，以 budget_exceeded 终结，
并停掉未完成的任务」），未夸大为事前约束，无需更正。

**替代方案：发布时最坏情况估算（已实施并提交 `adb3e81`，warning 通道）**

> 106 linux-amd64：gofmt 干净、`go build ./...`、`go test -race ./...` 45 包 ok / 0 FAIL；
> 全部代码文件与已验证树逐字节一致（两个手册文件在推送后编辑，由本地 lint/链接检查覆盖）。

成本更正：本轮曾称其「几乎零成本」，**不准确**。`ValidationDiagnostic` 原无 severity，
所有 diagnostic 都是失败，所以「警告不门禁」需要新增 warning 通道 → 契约 schema +
生成 TS + UI + i18n。用户选定按 warning 通道做。

实际做法：

- `ValidationResult.Warnings []ValidationDiagnostic`（`warnings,omitempty`）。
  `Valid = len(Diagnostics) == 0` 不变，警告永不影响可发布性。
- `validate_budget.go`：Σ(ceiling × (1+retry.max) × fan_out 上界 × 收敛轮数上界)。
  ceiling 取 task 覆盖，否则 Hero 的 `DelegationPolicy.BudgetCeiling.MaxTotalTokens`；
  fan_out 上界直接复用 `heroAdmissionFacts.fanOutInstances`（校验器已算好）。
  乘法/加法**饱和**于 MaxInt64——回绕会变成小数从而静默通过比较，与最坏情况上界的目的相反。
- **只在无阻塞性 diagnostic 时估算**：无效图的估算是噪音，且此时每个 Hero ceiling 必 ≥ 1
  （`hero_ceiling_invalid` 已拦 0），所以不需要「无法界定」分支。
  实施中曾写过该分支，核实后发现不可达，已删——不为不可能的情况加代码。
- 契约 `FlowValidationResult` 加 `warnings`；样本无需改（可选字段，142 个样本仍 current）。
- UI：`GraphPublishCheck` 在「可发布」下以 `--warning` 色、正常字重列出提示，
  与阻塞性 diagnostic 视觉区分。手册双语说明「事后检查而非派发闸门」+ 估算口径。

### D4 失败必须可见（解 S1）

> **实施状态（2026-12-21）**：**D4 已实施并提交 `0900b9a`**（recover + 静默退出留痕 +
> live 丢弃计数 + 注释更正）。106 linux-amd64：gofmt 干净、`go build ./...`、
> `go test -race ./...` 45 包 ok / 0 FAIL；本地与已验证树 23 文件逐字节一致。
> 覆盖 `agentflow` 与 `events` 两个包；`graphrun`/`runs`/`projection` 的日志面拆为 D4b。

**已做**：

- `runGuarded` 包住编排 goroutine：panic → `slog.Error` + `o.fail`（落 `flow_failed`
  事件 + anchor failed），用 `WithoutCancel` 保证失败仍能落到持久记录。
- 三处静默 return 留痕：初次 `GetRun` 失败、`UpdateFlowState(running)` 被拒、
  循环内 `GetRun` 失败。被取代退出补 `slog.Info`（带 epoch 与当前所有者）。
- 日志级别约定：**Error = 运行时本身故障**（panic、读不到状态）；
  **Warn = 流程正常地以坏结果结束**（flow failed、预算超限）；Info = 被取代。
  这样运维扫 Error 看到的是机器故障，不是任务结果。
- `Hub.liveDropped` 计数 + `LiveDropped()` 读取器：满 channel 时排掉的那条与
  最终丢弃的那条分别计数。无订阅者时不计——它度量的是「活读者的损失」。
- `orchestrator.go` 那句「Idempotent: the loop re-runs it each iteration」更正为
  「runs ONCE, here」：double-start 由 D1 的 epoch 处理，不是每轮重跑。

**变异验证的意外发现（比原判断更严重）**：去掉 recover 后，panic **崩掉整个测试进程**
——不是「flow 卡在 running」，而是整个 Worker 死掉。这正是 `coordinator.runExecutor`
注释早就写明的后果（"kills the goroutine and the whole process with it"），
编排 goroutine 一直没有同等保护。

**两处偏离原设计**：

- 原设计要「瞬时重试有界次，致命落 flow_failed」。实施选择**读失败一律不终结 flow**，
  只留痕退出：一次瞬时读失败就终结一个可能健康的 flow，比留在 `running` 更糟；
  非终态 run 会被下次启动的 `Recover` 接走。有界重试属 D4b。
- 原设计要 panic 同时 raise Attention。未做：`flow_failed` 事件 + anchor failed
  已经让 UI 可见，而 panic 不是可操作的 hold，Attention 的语义是「需要人处理」。

**D4b：核实后不做（2026-12-22，用户确认跳过）**

原列三项，逐项核实后两项前提不成立、一项无消费者：

- **三包补日志：不需要。** `graphrun`/`runs`/`projection` **没有静默失败路径**——错误全部上抛。
  projection 的调用方 `cmd/ennoworker/main_v2.go:229` **已在 `slog.Warn`**；graphrun 把错误
  返回给 API handler 写成错误响应；两包都无裸 goroutine。少数 `_ =` 是有意 best-effort
  （`freeze.go:202,206,220` 的 digest、`service.go:223` 的 json copy）。
  **本轮 review 的事实陈述「五个包零 slog」为真，但推论错了**：零 slog 不等于隐藏失败。
  真正的静默失败集中在 `agentflow`，D4 已修。往这三包加日志是冗余噪音。
- **有界读重试：价值很弱。** `store/db.go` 的 `db.SetMaxOpenConns(1)` + WAL 意味着进程内
  无竞争，读极少瞬时失败；失败后 flow 保持非终态，下次启动 `Recover` 接走。
  （附带核实：`_busy_timeout` DSN 确实无效，注释自认，需 `_pragma=busy_timeout(5000)`；
  但单连接下它不是当前瓶颈。）
- **`LiveDropped` 可查询表面：真实但无消费者。** `/v1/runtime` 是自然归属，但
  `RuntimeInfo` 为 `additionalProperties: false`，需改 schema + handler + 把 Hub 接进
  Server + 样本。为当前没人读的计数器做这些，性价比低。留作有消费者时再做。

**顺带核实到一个更值得做的真问题（未排期）**：启动时 `rebuilder.Rebuild()`
（`main_v2.go:135-138`）**全量重建投影**，且 `run_events` **无任何保留策略**
（`store/events.go`、`projection/*.go` 无 DELETE/retention）。重度用户启动会越来越慢。
比 D4b 三项都更值得做，需决定保留窗口与增量重建语义，应单独设计。

### D5 输出端口显式绑定（解 S6）

> **实施状态（2026-12-21）**：**D5 已实施并提交 `3620381`**。106 linux-amd64：gofmt 干净、
> `go build ./...`、`go test -race ./...` 45 包 ok / 0 FAIL；本地与已验证树 36 文件逐字节一致。
> **原设计被证伪，实际方案见下。**

**原设计错在哪**：本节原写「每个声明的输出端口必须对应一个 task handle」。核对代码后不成立——
`threeTaskDef` 声明 `report` 端口但没有 `report` task，靠 terminal 的依赖绑定，约 17 个 fixture
都是这个合法形态。按原设计实现会打破它们。

**核对后发现的真实缺陷（比 review 说的更重）**：**两个 resolver 都在用，规则不同**——
terminal 退出（`orchestrator.go:426`）按「同名 dep，否则 `Depends[0]`」绑定；
全完成退出（`:491`）按「同名 task，否则字母序最后一个完成任务」绑定。terminal 任务是可选的，
两条路径都可达，所以**同一张图、同一个端口，会因退出路径不同而绑到不同 task 的产出**。

**实际方案**：

- 新增 `FlowPort.From` **与** `FlowTerminal.From`。后者是必需的：分支流的同一端口在不同分支
  由不同 task 产出，单个 flow 级生产者表达不了（`branchFlowDef` 的 acceptPass/acceptFail 即如此）。
- 新增 `domain.FlowOutputProducer(def, port, terminal)` 作为**唯一绑定定义**，
  校验与两条运行时退出共用——发布时的绑定就是运行时的绑定。
  顺序：terminal.From → port.From → 同名 task → **唯一**依赖 → 否则不确定。
- 删掉两个任意回退：多依赖时的「第一个」、以及「字母序最后一个」。
  保留「唯一依赖」——一个依赖不是猜，是无歧义。
- 发布校验：生产者不存在、生产者不是 hero 任务（check 提交裁决、terminal 不跑子 Run）、
  端口无法确定生产者、`from` 出现在 input 或 task output 上——全部拒绝。

**实施中修正的一个语义错误**：我最初让「生产者无产出」直接失败 flow，结果打破了
optional 任务的测试。正解是**省略该端口**：`optional` 的存在意义就是 flow 可以在该任务失败后
仍然完成，此时端口缺席是诚实的，拿别的 task 顶替才是原缺陷。fail loud 只适用于
「无法确定生产者」，而那已由发布校验拦住。

**Fixture 更新**：canonical `validDefYAML`（3 处）、`makerCheckerDef`、optional-gate def、
`parallelDefYAML`、以及 store 的 `parallelFlowYAML` 各自补上显式 `from`——把原先被隐式猜测的
选择写明。两个 parallel def 的 terminal 都有三个依赖，正是该被拒的歧义形态。
另两个 store def（`designGraphYAML`、`flow_test_helpers`）的 terminal 是单一 hero 依赖，
本就无歧义，无需改动。

**只有跑全套件才抓得到**：agentflow 包全绿之后，`internal/store` 的 4 个并行派发测试才暴露出
`parallelFlowYAML` 同样依赖旧的隐式猜测——它们走真实 publish 路径，所以被新校验拦下。

**文件尺寸棘轮**：`orchestrator.go` 涨到 1225 行超过 1223 天花板，未抬高天花板，
把输出绑定拆到 `orchestrator_outputs.go`（回落到 1168 行）。

**契约无需改动**：`contracts/openapi.yaml` 不建模 FlowDefinition/FlowPort（图定义按不透明
JSON 传输），所以无 schema/样本/生成 TS churn。手写 TS `FlowPort`/`FlowTerminal` 补 `from`
以保证 PATCH 往返不丢字段。手册双语新增「输出端口由谁产出」。

## 2. S7 后半：fan-out retry 预算（已决策并实施）

> **决策（2026-12-21，用户选定 A）**：attempt 跨崩溃持久化，崩溃不重授自动重试预算。
> **实施状态**：**已实施并提交 `2fafbb7`**。106 linux-amd64：gofmt 干净、`go build ./...`、
> `go test -race ./...` 45 包 ok / 0 FAIL；本地与已验证树 37 文件逐字节一致。

`orchestrator_fanout_retry.go` 的 `Attempt=0` 注释称「fresh dispatch from attempt 0 …
bounds the automatic retries within this invocation」，后果是崩溃循环下预算被全额重授。

**同一子系统已经就此事做过决定**：hero 路径 `orchestrator_settle.go:877-885` 的注释明写
「A crash consumed the attempt it was running: the reset SPENDS it, so retry.max stays an upper
bound on dispatches instead of a budget a crash loop re-grants for free」，并以
`IncrementAttempts: true` 落实。fan-out 路径与之直接矛盾。选 A 不是新决策，而是把已有决策补齐。

**实施中纠正了 A 的一个错误理解（重要）**：A 最初被写成「删掉 `Attempt = 0` 一行」，
但那样**比 hero 更严**，会造成可用性回归——

- hero 的**派发闸门根本不检查 `Attempts`**，只有自动 retry 闸门检查（`orchestrator_settle.go:268`）。
  所以 hero 在显式 resume 后总会再派发一次，即使没有 retry 预算。
- fan-out 的派发闸门**就是** retry 闸门（`Attempt <= retryMax`）。只删那一行，会让
  `retryMax=0` 的 fan-out 实例在 resume 后永远不再跑。既有测试
  `TestFanOutOverRedispatchRepeatsTheSameInstanceGoals` 正是这样失败的。

**真正的不变量**：`retry.max` 约束的是**自动重试**；崩溃不得重授自动重试预算；
但**恢复本身要派发一次**（恢复不是重试）。所以实际改法是两处：

1. resume 分支保留持久化的 `Attempt`（不再归零）。
2. 派发闸门改为 `round == 0 || Attempt <= retryMax`——第 0 轮是恢复派发，之后才是自动重试。

**另一处必须区分的语义**：infra hold 的 resume 是**有意重授**预算的（限流不是产品失败，
不该消耗产品 retry）。它与崩溃恢复走同一分支，而 `HoldReason` 在 hold 解决后仍存活，
不能用作判别。正解是把重授变成 **infra hold 处的显式局部决定**：hold 前把非完成实例的
`Attempt` 归零并持久化，resume 分支则只有一条统一规则。

**变异验证**：恢复 `Attempt = 0` 后，耗尽预算的实例在恢复后跑 **2 次**而非 1 次
——正是「崩溃重授预算」的原缺陷。

**同类缺陷**：`orchestrator_settle.go:882` 也是 `_ = o.Store.UpdateNode(...)`，而其注释声称
「The CAS is the same one that states `interrupted`, so the counter cannot be lost or applied
twice」。CAS 错误被吞时计数**恰恰可能丢失**——注释与代码不符，D2 已修正。

## 3. 不做什么

- 不动 worktree 并行写 stage 2（roadmap Deferred；且在 D1/D2 落地前谈并行写隔离是漏地基上加楼）。
- 不引入 metrics/trace 后端；本期只补 slog 与丢弃计数，指标面另议。
- 不改 `LiveSeq` 的传输语义（属同步基底收敛，与前端 `lastSeq` 无消费者一并另设计）。
- 不做事件保留策略/增量投影（`projection/rebuild.go:27-98` 启动全量重建是 O(全历史)，
  重度用户启动会越来越慢）——独立性能项，不混入本设计。

## 4. 分阶段提交

1. `fix(worker): guard flow state transitions and carry an orchestrator epoch`（D1 + 迁移 + S3）
2. `fix(worker): fold a child conclusion in one transaction with an atomic ledger`（D2 + S4/S7）
3. `fix(worker): reserve flow budget before dispatch`（D3 + S5）
4. `fix(worker): surface orchestrator failures instead of returning silently`（D4 + recover + slog + 注释更正）
5. `fix(worker): reject an output port with no producing task`（D5 + 发布校验 + 契约样本）
6. `test(worker): pin crash-recovery and double-start semantics`（贯穿，见 §5）

每个提交自带其测试与契约样本（AGENTS.md：改了 sampled response 形状就要
`ENNOTE_UPDATE_CONTRACT_SAMPLES=1 go test ./internal/api/ -run TestContractSamples`
再 `npm run generate:contract-samples`，并登记 `scripts/contract-coverage.json`）。

## 5. 测试计划（wiring 测试，不是纯函数单测）

- **双编排器**：起 A，取号后模拟 resume 取新号，断言 A 的下一次状态写入 CAS 失败且 A 退出；
  断言 cancelled 不被 completed 覆盖。
- **账本原子性**：注入 CAS 失败，断言账本**未**增量（当前代码会先记账）。
- **预算 fail loud**：注入账本读错误，断言 flow 失败而非「预算检查通过」。
- **派发前预留**：并行批次在飞时断言总预留不超 `max_total_tokens`。
- **崩溃恢复幂等**：child 已 terminal 时恢复不重复计费、不重复派发；收敛轮次不因 CAS 失败免费重置。
- **输出端口**：声明一个无同名 task 的端口，断言发布被拒（而非运行时静默错绑）。
- 全部在 106 Linux 跑 `go test -race ./...`；本机 macOS 无 Go，不能编译/gofmt/测试。

## 6. 风险与权衡

- epoch 迁移触及 `run_agent_flow` 热表；旧行 epoch=0，首个 `Start` 取号即 1，无需回填。
- 先 CAS 后记账改变了失败方向：原本「计费但状态没迁」变成「状态没迁就不计费」，
  失败方向更安全，但会让历史账本与新账本在崩溃点上有差异——需在发布说明里讲清。
- D5 是**收紧**校验：已发布但端口名与 task handle 不符的旧 revision 会在重新发布时被拒。
  按 AGENTS.md「GA 前不保留兼容」处理，但需先扫一遍内置模板与 `skills/bio-workspace` 示例。
- D3 预留会让「预算刚好用尽」的 flow 更早失败；这是正确行为，但属可观察的行为变化。

## 7. 核对备注

- 本设计不声称修复宿主侧 git 硬化（已另行实施，见 `internal/workspace/worktree.go` 的
  `hostGitOverrides`）；其残留缺口（attribute 驱动的 filter/merge driver）属沙箱边界项，
  与 `domain/agentflow.go:510-511` 声称「降级回退独占 lane」而
  `orchestrator_ready.go:111-148` 从不检查 isolation 的矛盾，一并另设计。
- `docs/graph-status-review-2026-12-21.md:65`「两 publish handler 已就地注释」不成立：
  只有 `internal/api/hero_sources.go:245-248`，其指向的 `publishGlobalGraph` 并无该注释。

## 8. 新发现的缺口：断供/换模型后的续跑（2026-12-21，用户提出，已核实）

场景：跑到一半因为超出 token plan 或余额不足被断，然后充值或换模型，任务能否接着跑。

**充值后 resume：可行。** 断供 → provider 错误 → `infraHoldKind` 分类
（`provider_rate_limited`/`provider_timeout` → rate_limited；
`provider_authentication`/`provider_credential_unavailable` → auth_required）→ 带退避 hold，
auth_required 发可操作 Attention。hold 有上限：**8 次或 30 分钟**
（`infra_hold.go:33-34`），先到者 `exhaustInfraHold` → task 失败 → flow 失败。
充值晚于该窗口时 flow 已失败，但 `ResumeFlowRun` 接受 failed，所以仍能续跑，
已完成 checkpoint 不重放。

**换模型后继续：不支持（真缺口）。**

- resume 只重置状态 + 重启编排器，**不重解析配置**（`api/graph_runs.go:176-197`）。
- fork 的 body **只有 `fromTask`**，注释明写「a fork is replay/what-if, not a parameter
  override (vars/inputs are deliberately frozen)」，冻结计划逐字复用。
- 模型绑在**冻结的 Hero revision** 上（`graphrun/freeze.go:137-141` 取 Hero 的
  DelegationPolicy；`CreateTaskChild` 用 HeroVersionID + HeroDefinitionJSON）。

所以换模型 = 换 Hero revision = 换 graph revision = 新 run，**已完成 checkpoint 全部丢失**。

三个方向：

1. **让 fork 能指向新 revision**（checkpoint 照旧重放）。真正解决问题，但需决定：
   旧配置下产出的 checkpoint 混进新 revision 的 run，溯源如何标注。触及冻结配置的
   审计保证，应单独写设计，不该顺手改。**未做。**
2. **hold 上限做成 per-graph 可配**。**已实施并提交 `e36a2b6`**（见下）。
3. **把限制写进手册**。**已实施，同提交 `e36a2b6`**：双语新增「断供之后：充值可以续跑，
   换模型不行」，明写 resume 不重解析配置、fork 只接受 `fromTask`、模型绑在冻结 Hero
   revision 上，所以换模型 = 新 run + 丢失已完成 checkpoint。

> ②+③ 验证：106 linux-amd64 gofmt 干净、`go build ./...`、`go test -race ./...`
> 45 包 ok / 0 FAIL；48 个文件与已验证树逐字节一致。本地 typecheck/lint 四守卫/手册链接全绿。

**② 的实施方案**：

- `domain.FlowInfraHold{MaxCount, MaxWallClockMinutes}` + `FlowDefinition.InfraHold`
  （yaml `infra_hold`）。默认 8 次 / 30 分钟不变；发布上限 64 次 / 7 天
  （`MaxFlowInfraHoldCount`、`MaxFlowInfraHoldWallClock`）。0 = 保留该字段默认，
  所以可以只抬一个界。
- 一个 Orchestrator 并发服务多个 run，per-graph 界**不能放字段**，走 run 的 context
  （与 epoch 同一手法）。cap 助手优先级：ctx 声明 > 编排器字段 > 默认。
- **实施中踩的坑**：最初把 `flowInfraHoldCaps` 解析出的**默认值**也注入 ctx，
  于是覆盖了测试/接线设置的编排器字段，打破两个既有 count-cap 测试。
  正解是**只在图真的声明时注入**，且未声明的字段留 0 以继续回退。
  已删掉那个助手，改为在 `run` 里条件注入。
- 校验独立成 `validate_infra_hold.go`（validate.go 已在 1197/1200 边缘，不再塞）。