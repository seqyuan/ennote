# 投影增量重建与事件保留设计（2026-12-22）

> 状态：**D1/D3/D4/D5 已实施**（2026-12-22）。
> 触发于交接待办 2（D4b 核实时顺带发现的比 D4b 三项更值得做的真问题）。
> 本文按 AGENTS.md「Repository Hygiene」随仓库提交（docs/plans/ 是设计记录）。
> **决策已由用户确认（2026-12-22，见 §8）**：D1 修订 + D2-A、run_events 保留窗口 30 天。
> 依据：全部论断均已实读代码核对，引用为 `path:line`。

## 0. 问题定位（实测成本模型）

重度用户的冷启动越来越慢，根因是启动**无条件全量重建投影**，且三张表**只增不删**：

- 启动路径每次都跑 `rebuilder.Rebuild()`：`cmd/ennoworker/main_v2.go:136`，无前置条件、无跳过。
- `Rebuild` 先清空全部投影表再逐 session 全量重导：`internal/projection/rebuild.go:32-47`（清 catalog 6 张 + usage 2 张）。
  重导遍历 **active + archived** 每个 session（`rebuild.go:67`），每个 session：
  - `rebuildOwners` 扫 13 张 owner 表全表（`rebuild.go:121-146`）；
  - `rebuildAttention` 扫 `attention_items` 全表（`rebuild.go:148-168`）；
  - `rebuildUsage` 对 `model_calls` **整表 GROUP BY day/provider/model**（`rebuild.go:170-194`）——这是成本主导项，
    一个跑了很久、上万次模型调用的 session，仅它的 usage 重算就随历史线性增长。
- 三处无保留的无界增长（全仓 grep 无 `DELETE FROM run_events` / `projection_outbox` / `applied_projection_events`，
  仅 Rebuild 把后两者清空）：
  - `run_events` 只 INSERT：`internal/store/events.go:120`；
  - `projection_outbox` 已投影行不删：置 `projected_at` 后永不复用（`projector.go:82` 只读 `projected_at IS NULL`）；
  - `applied_projection_events` 去重账本（`projector.go:212`）只在 Rebuild 里被清（`rebuild.go:33/45`）。

## 1. 现状语义澄清（先纠正常见误读，避免照着错误前提设计）

**两条彼此独立的 feed，别混为一谈：**

- `projection_outbox`（session 库）→ `DrainSession` 消费 → 写 catalog.db / usage.db，**投影**的增量通道。
  `projector.go:70-116`。
- `run_events`（session 库）→ SSE 按 `event_id` 游标重放，**同步基底**（AGENTS.md 的单一 durable 事件 + 可重放游标）。
  `store/events.go:35/72`，`api/events.go`、`api/server.go:246`。
- 二者无读写关系：Rebuild 从 session 库的**业务表**（`agent_runs`/`messages`/`model_calls`/`attention_items` …）
  直接再推导，**不读 run_events**。故保留 run_events 与投影重建成本是两个正交问题。

**关键事实（实测）：`owner_index` / `usage_aggregates` / `attention_summaries` 没有 outbox 生产者，只有 Rebuild 写。**

- `projection_outbox` 的 INSERT 仅两处，都是 `session.upsert`：`internal/sessionstore/manager.go:186`、
  `internal/store/sessions.go:296`；无 `owner.upsert`、无 `usage.add` 生产端（grep 全仓，唯一命中是消费侧
  `projector.go:153/187` 的 switch 分支）。
- 后果：进程存活期间新建的 run/message 不会进 `owner_index`，模型调用不会进 `usage_aggregates`——
  这两张投影的新鲜度**被启动频率绑定**。这不是本次引入的缺陷，但它是「能否跳过 Rebuild」的前置约束：
  **若直接跳过 Rebuild，owner/usage 视图会永久停留在上次启动。**
- 缓解现状：全局 Attention **不依赖投影**，而是 fan-out 每个 session 的 `attention_items` 实时合并
  （`api/attention.go:16-24`），所以 attention 的实时性不受影响；`attention_summaries` 投影是另一条读路径。

**结论**：增量重建不是「把 Rebuild 加个 if 跳过」这么简单。要么补齐 owner/usage 的增量生产者让投影名副其实，
要么用**按 session 的变更检测**让 Rebuild 只重导变化的 session。§2 给两条路线。

## 2.0 Q3 源表可变性核实（2026-12-22，已实测，结论：否）

| 源表 | 变更形态 | 证据 | 对 rowid / 时间戳水位的影响 |
|---|---|---|---|
| `attention_items` | 原地 UPDATE status/resolved_at/dismissed_at；reopen 把后两者清 NULL | `store/attention.go:85/97/108`；schema **无 updated_at**（`0001_session.sql:52-69`） | rowid 不变；reopen 使 `COALESCE(resolved,dismissed,created)` 回落 → 时间戳水位也漏 |
| `model_calls` | token **后补** UPDATE（`status='started'` 时），不带任何时间戳 | `store/calls.go:330-332`；schema **无 updated_at**（`0001_session.sql:315-333`） | rowid 不变；`finished_at` 不随补 token 变 → delta 漏计；additive 重扫又双计 |
| `artifacts` | 非级联 DELETE | `artifacts/service.go:658` | 中段 DELETE 不改 `MAX(rowid)` → owner_index 留陈旧条目 |

**结论：纯 rowid 水位线（原 D1）与现成时间戳水位都不可靠；usage 的 additive delta 在可后补 token 的表上不安全。**
变更检测必须用「对任何列变更、任何 DELETE 都触发」的信号：触发器维护的 per-session 计数（D1 修订），
或 outbox 生产者（D2-B）。原 D1 的 rowid 方案据此**作废**。

## 2. 设计决策

### D1 按 session 变更计数的增量重建（Q3 核实后修订，替代原 rowid 方案）

- 一次迁移给喂投影的源表（13 张 owner 表 + `attention_items` + `model_calls`）加
  AFTER INSERT / UPDATE / DELETE 触发器，把该 session 库 `session_store_metadata` 单行的
  `projection_revision` +1。触发器对**任何列变更、任何 DELETE** 都触发，不依赖 updated_at，
  正好覆盖 §2.0 的三种漏更新形态。写路径零改动；每次写多一次同库同事务的单行 UPDATE。
- catalog.db 新增 `projection_build_marks(session_id PRIMARY KEY, revision, built_at, source_schema_version)`。
- `Rebuild` 逐 session 一个事务：
  - 读该 session 的 `projection_revision`（单行读）；与 mark 相等 → **整个 session 跳过**（不 open 全表、不 GROUP BY）；
  - 不等 → **幂等重导该 session**：删它自己的 owner/attention 行再插；usage **整 session 重算替换**
    （先删该 session 的 `usage_aggregates` 行，再对它的 `model_calls` GROUP BY 插入）。
    **不做 additive delta**——`model_calls` 可后补 token（§2.0），delta 会漏计，重扫 additive 会双计；
  - mark 与重导**同事务**提交：崩在提交前下次整体重导该 session（幂等），崩在提交后下次跳过。
- 不再无条件清空投影表；清空只在「无 mark 表 / 首启 / 投影 schema 迁移」时发生。
- 失效开关：`source_schema_version`（= `ManifestSchemaVersion`，`manager.go:148` 写入处）不等 → 强制重导该 session。

稳态启动 = O(session 数) 的单行读；只有变更 session 付重导成本。一个变更的大 session 仍 O(它的 model_calls)，
但不再拖累其它 session。**不解决进程内新鲜度**（仍 D2-A 语义）；要进程内 usage 实时须上 D2-B。

### D2 owner/usage 的进程内新鲜度（与 D1 正交，二选一或组合）

- 路线 A（推荐，随 D1）：接受「投影是**近实时**、以启动为对账点」的现状不变。owner/usage 视图本就
  只在启动刷新，D1 不改变这一点，只是让启动变便宜。若产品要求 usage 在进程内也随调用增长，才需要 B。
- 路线 B：给 `model_calls` 完成处补 `usage.add` outbox 生产者、给资源写入处补 `owner.upsert` 生产者，
  让投影名副其实；`projector.go` 的消费端已就位。代价：热写路径多一次同库 outbox 写（小），
  以及 projection_outbox 增长更快（靠 D5 回收）。
- 本文默认走 A，把 B 列为「若确有进程内 usage 实时需求再上」的可选项。**这是待用户确认的产品语义。**

### D3 run_events 保留（镜像 worktree_gc 的门禁形状）

复用 `cmd/ennoworker/worktree_gc.go` 已确立的启动回收范式：进程启动、本进程尚不拥有任何 run 时跑一次，
**只有全部门都成立才删**：

1. 该 run **已知且终态**（`agent_runs.status` 终态）；非终态的 run 一律不碰；
2. 该 run 不是其 session 的**最新** run（保住活跃会话的续读）；
3. 该 run 最新一条 `run_events.created_at` 早于 `retentionWindow`（§7 取值待定）；
4. **run 状态读不出来就整个 pass 失败关闭、一条不删**——与 `worktree_gc.go:52-53` 同一原则
   （凭部分活跃度知识行动正是误删活数据的方式）。

删的是 `run_events WHERE run_id=? AND event_id < ?`（保留每 run 末尾若干条可选，用于「翻旧 run 看到结局」）。
`model_calls` 不删（审计账，且 usage 聚合的源）。FK 级联（`0001_session.sql:433` `ON DELETE CASCADE`）只在删
`agent_runs` 时才动 run_events——本设计**不删 agent_runs**（消息/产物/审计链要留），只删事件行。

### D4 游标断档契约（已实施，做法与原 resync-帧方案不同）

- 缺陷：客户端重连带 `Last-Event-ID`（`session-store.ts:355`），服务端从 `event_id > cursor` 续读
  （`api/events.go:28`）。保留剪掉 cursor 之下的事件后服务端只会少发，客户端不会察觉 → 窗口静默缺一段。
- **实施（偏离原方案）**：原设计要服务端发 `resync` 帧 + 每 session floor 列。实际改为**客户端带游标
  重连即重读 canonical 窗**（`session-store.ts` `openStreamInternal`：`if (this.eventCursor) void this.refreshLatest()`）。
  理由：resync 帧的唯一作用是「告诉客户端去重载」，而重连本身就意味着游标可能落后于保留下界；
  无条件在恢复时重读同样闭合不变式，且零契约/schema/生成 TS churn、不需要 floor 列。重连罕见、重读幂等。
- run 级流**无需处理**：终态即清游标与流状态（`useAgentSession.ts:114-115`），不可能带旧游标恢复一个
  已被剪事件的终态 run；活跃 run 不被剪（D3 门禁）。
- 不变式：客户端**永远**要么从游标增量重放、要么在恢复时重读 canonical。不存在「悄悄少一段」。
- 测试：`tests/unit/session-store.test.ts`「re-reads the canonical window when a resumed stream reconnects」。

### D5 projection_outbox 与 applied_projection_events 保留

- `projection_outbox`：删 `projected_at IS NOT NULL AND projected_at < now-grace` 的行。它们在 `projector.go:82`
  的 `projected_at IS NULL` 过滤下永不再被读到，删除无重放风险。grace 给「投影已提交但 projected_at 更新前崩溃」
  留一次重放余地（重放靠 D5 的 ledger 幂等）。
- `applied_projection_events`：删 `applied_at < now-grace` 的行。**保留期必须 >= 未投影 outbox 行的寿命**，
  否则一条崩溃后仍未置 `projected_at` 的 usage.add 被重新 drain 时，ledger 已无记录 → additive upsert **双计**。
  因此 ledger 与 outbox 用同一 grace 一起收，且 ledger 只删「对应 outbox 行已确证投影」的那些。
- owner/session_summaries 的 drain 是 `ON CONFLICT DO UPDATE`（幂等），双计只伤 usage；但为一致，ledger 保留期统一取严。

**实施（2026-12-22）**：`projection/collect.go` `CollectSpentProjectionEvents`，grace = 24h
（`SpentProjectionGrace`），启动 Rebuild 后 best-effort 跑。ledger 与 outbox 跨库无法 join，故先读该
session 的**未投影** outbox event_id 集合，ledger 删除带 `event_id NOT IN (集合)`——崩溃遗留的可重放
事件无论多老都保留 ledger。测试钉住「spent 收掉、可重放保留」与「会话不可读则先失败、零删除」。

## 3. 不做什么

- 不删 `agent_runs` / `messages` / `model_calls` / 产物：审计链与 canonical 事实要长存，保留只针对**事件流与投影队列**。
- 不改 `run_events` 的写入形态、不改 LiveSeq 传输语义（属同步基底收敛，plan §3 另议，AGENTS.md 单一基底）。
- 不引入后台常驻 GC 线程：沿用 `worktree_gc` 的「启动一次、本进程不持锁竞争」范式（D3）。若窗口内需要更及时，
  另议周期性 pass，但那是新增失败面，先不做。
- 不在本版做分区/归档到新库（如按月分库）：先水位线 + 行级保留，测过再决定是否需要更大的结构改动。

## 4. 分阶段提交建议

1. `feat(worker): count per-session projection mutations and skip unchanged sessions`（D1 修订：触发器计数 + 幂等整 session 重算 + 逐 session 事务）——**已实施**（2026-12-22）
2. `feat(worker): retain a run-events window collected at startup`（D3，镜像 worktree_gc 门禁）——**已实施**（2026-12-22）
3. `fix(chat): re-read the canonical window when a resumed session stream reconnects`（D4，客户端；偏离原 resync-帧方案，见 D4）——**已实施**（2026-12-22）
4. `feat(worker): collect spent projection outbox and applied-ledger rows`（D5，与 D3 同一启动 pass 或紧随）——**已实施**（2026-12-22，grace 24h）
5. `docs: …` 本文件状态词随各阶段实施结果更新。

每阶段自带 wiring 测试；改到 sampled response（如 events 端点新增 resync 帧/头）按 AGENTS.md 更新契约样本。

## 5. 测试计划（wiring，非纯函数；全部 node01 Linux `go test -race`）

- **增量跳过**：建 3 个 session 各写入若干，跑 Rebuild 全量 → 断言各 `projection_build_marks` 落；无新写入再跑 Rebuild
  → 断言 session 未被重扫（用现有 `openCountingDB` 计数法，`agent_flow_acceptance_summary_test.go:210` 同款），
  statement 数与 session 数成正比而非与历史行数成正比。
- **变化只重导该 session**：改一个 session 的 model_calls（含后补 token 的 UPDATE），Rebuild → 只有它的 revision 前进、
  usage 替换后与全量重算逐字节一致；attention 原地 resolve/reopen、artifacts DELETE 同样被计数捕获。
- **触发器覆盖**：断言触发器清单 == `rebuild.go` ownerTables + `attention_items` + `model_calls`；漏挂即测试红。
- **崩溃幂等**：只写投影不写 mark（回滚），重跑 → 结果与一次成功重导逐字节一致，usage 无双计。
- **schema 失效**：`source_schema_version` 落后 → 强制重导。
- **run_events 保留**：终态旧 run 被收、非终态/最新/状态读不出三种情形都不删；一个 pass 内 session 游标仍单调。
- **重连重读**：带游标重连触发 canonical 重读（session-store 单测）；run 流终态清游标故无断档路径。
- **outbox/ledger 保留**：已投影行过宽限删除后不再被 drain；ledger 先于未投影行被删会双计——用反例钉住「保留期 >= 寿命」。
- **成本数字（已测，2026-12-22，node01 linux-amd64）**：12 session × 3000 model_calls（36000 行）fixture：
  全量 Rebuild **382.6ms**；增量（无变更）**80.0ms**（≈4.8×）；仅一个 session 变更 **115.1ms**
  （只重导该 session，+35ms）。未变更路径成本是 O(session 数)（开库 + 单行读 + 摘要 upsert），
  不再随历史行数增长。测量用临时测试跑过即删，不入库（计时断言会 flaky）。

## 6. 风险与权衡

- **近实时 vs 强实时**：走 D2-A 会让 owner/usage 视图仍是「启动刷新」，与今日一致——不新增回归，但也不改善。
  若产品要进程内 usage 增长，必须上 D2-B（补生产者），D1 的水位线与 B 可共存。
- **变更检测正确性（已核实并修订）**：原 rowid 水位线被 §2.0 证伪（attention 原地 UPDATE、model_calls 后补 token、
  artifacts DELETE）。D1 改用触发器计数 + 幂等整 session 重算，覆盖 UPDATE/DELETE。残留风险：触发器漏挂某张喂投影的表
  → 该表变更不计数。实施时以「触发器清单 == 投影源表清单」的测试钉住（`rebuild.go` ownerTables 为唯一清单来源）。
- **保留窗口过短**：断了很久再回来的客户端会频繁 resync（整窗重载），体验成本；窗口要够覆盖正常离线间隔。
- **删事件与 FK/审计**：只删 `run_events` 行不删 run 行，`model_calls`/`messages` 留全；但「从事件流重建某旧 run 全貌」
  的能力随之受限——需确认没有依赖旧 run_events 的重放路径（§7-Q4）。

## 7. 待用户确认的决策点

1. **保留窗口取值**：**已确认 30 天** + 每 session 最新 run 不剪（2026-12-22）。D5 的 outbox/ledger grace 定为 24h。
2. **usage 新鲜度**：**已确认 D2-A**（近实时、启动对账）；D2-B 留作日后需进程内实时再叠加。
3. ~~源表可变性核实~~ **已核实：否**（§2.0）。rowid/时间戳水位均不可靠，D1 已修订为触发器计数 + 幂等重算。
   剩一个实施期检查：触发器清单必须与 `rebuild.go` ownerTables + attention + model_calls 完全一致。
4. **旧 run_events 是否有重放依赖**：除 SSE 实时续读外，是否有 fork/resume/审计导出读旧 run_events？决定能否安全剪。
5. ~~resync 粒度~~ **已定：整窗重载**，且改为重连即重读（D4 偏离记录），不需要 floor 列/部分重放。

> D1 已实施。余下 D3/D4/D5 按 §4 阶段推进；grace 期与 resync 粒度在各自实施时定。

## 8. 决策记录（2026-12-22，用户确认）

1. **D1 修订 + D2-A**：触发器变更计数 + 幂等整 session 重算解决冷启动；不补 outbox 生产者，
   维持「投影近实时、启动对账」的现状语义。D2-B 与 D1 兼容，日后需进程内 usage 实时再叠加。
2. **run_events 保留窗口 30 天**，每 session 最新 run 不剪（D3 实施时落地）。
3. **Q3 已核实为否**（§2.0），原 rowid 水位线作废，D1 据此修订。
