# 投影增量重建与事件保留设计（2026-12-22）

> 状态：**设计草案，未实施**。触发于交接待办 2（D4b 核实时顺带发现的比 D4b 三项更值得做的真问题）。
> 本文按 AGENTS.md「Repository Hygiene」随仓库提交（docs/plans/ 是设计记录）。**§7 列出需用户拍板的
> 决策点**——含保留窗口取值与两条重建路线的取舍，未经确认前不实施。
> 依据：全部论断均已实读代码核对，引用为 `path:line`。本机无 Go，成本数字为待测项（见 §5）。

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
要么用**按 session 的水位线**让 Rebuild 只重导变化的 session。§2 给两条路线。

## 2. 设计决策

### D1 按 session 水位线的增量重建

- catalog.db 新增表 `projection_build_marks(session_id PRIMARY KEY, owner_mark, attention_mark, usage_mark, built_at, source_schema_version)`。
  水位线取自每张源表的 `MAX(rowid)`（`agent_runs`/`messages`/…/`model_calls`/`attention_items` 的 rowid 单调）。
- `Rebuild` 改为逐 session 一个事务：
  - 读该 session 库当前各源表 `MAX(rowid)`（O(1)，走 rowid/索引，不扫数据）；
  - **全部等于** 存的 mark → **整个 session 跳过**（不 open 全表、不 GROUP BY）；
  - 任一不等 → 只重导该 session 的 owner/attention（删它自己的行再插），usage 走 **delta 聚合**：
    只 `model_calls WHERE rowid > usage_mark` 做 GROUP BY 并 `ON CONFLICT DO UPDATE SET input_tokens=input_tokens+…`
    （`projector.go:197-200` 已是这套 additive upsert 语义）；
  - 同事务写 `projection_build_marks`，与投影变更原子提交：崩在提交前则下次整体重导该 session（幂等），
    崩在提交后则下次跳过。
- 不再无条件清空投影表；清空只在「无 mark 表 / 首启 / schema 迁移」时发生。
- 失效开关：`source_schema_version`（= `ManifestSchemaVersion`，`manager.go:148` 写入处）不等于当前 →
  该 session 强制重导；投影侧 schema 迁移 → 整表重建一次。

为什么用水位线而非「补 outbox 生产者」（D2 会对比）：水位线不动任何写路径、不给热循环加 outbox 写，
把冷启动从 O(全历史) 降到 O(变化 session 的新行)。AGENTS.md「单一同步基底」要求别为投影再造传输通道，
outbox 已是内部投影队列；再往 model_calls 每次调用发 outbox 事件是给它加重载。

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

### D4 游标断档契约（现状缺失，必须补，否则保留会静默吞事件）

- 客户端 `lib/session-store.ts:355` 重连带 `Last-Event-ID`；`api/events.go:28` 从 `event_id > cursor` 续读。
  若保留策略把 cursor 之下的事件删了，服务端只会少发，**客户端不会察觉、不会回退去 reload canonical**
  → 窗口静默缺一段（这是「状态词与事实一致」要防的那类静默错误）。
- 设计：session 库记 `projection`/事件保留的 `min_retained_event_id`（每 session 单调下界）。
  当请求的 `Last-Event-ID < min_retained_event_id`，SSE 首帧发一个显式 **`resync`** 信号（带 floor），
  客户端收到即触发 canonical 重载（复用 `session-store.ts` 现有的整窗重载路径，如 `windowRefresh.replaceWindow()`
  `session-store.ts:341`）。
- 不变式：客户端**永远**要么从游标增量重放、要么被明确告知回退全量。不存在「悄悄少一段」。

### D5 projection_outbox 与 applied_projection_events 保留

- `projection_outbox`：删 `projected_at IS NOT NULL AND projected_at < now-grace` 的行。它们在 `projector.go:82`
  的 `projected_at IS NULL` 过滤下永不再被读到，删除无重放风险。grace 给「投影已提交但 projected_at 更新前崩溃」
  留一次重放余地（重放靠 D5 的 ledger 幂等）。
- `applied_projection_events`：删 `applied_at < now-grace` 的行。**保留期必须 >= 未投影 outbox 行的寿命**，
  否则一条崩溃后仍未置 `projected_at` 的 usage.add 被重新 drain 时，ledger 已无记录 → additive upsert **双计**。
  因此 ledger 与 outbox 用同一 grace 一起收，且 ledger 只删「对应 outbox 行已确证投影」的那些。
- owner/session_summaries 的 drain 是 `ON CONFLICT DO UPDATE`（幂等），双计只伤 usage；但为一致，ledger 保留期统一取严。

## 3. 不做什么

- 不删 `agent_runs` / `messages` / `model_calls` / 产物：审计链与 canonical 事实要长存，保留只针对**事件流与投影队列**。
- 不改 `run_events` 的写入形态、不改 LiveSeq 传输语义（属同步基底收敛，plan §3 另议，AGENTS.md 单一基底）。
- 不引入后台常驻 GC 线程：沿用 `worktree_gc` 的「启动一次、本进程不持锁竞争」范式（D3）。若窗口内需要更及时，
  另议周期性 pass，但那是新增失败面，先不做。
- 不在本版做分区/归档到新库（如按月分库）：先水位线 + 行级保留，测过再决定是否需要更大的结构改动。

## 4. 分阶段提交建议

1. `feat(worker): record per-session projection build marks and skip unchanged sessions`（D1，含 usage delta 聚合 + 逐 session 事务）
2. `feat(worker): retain a run-events window collected at startup`（D3，镜像 worktree_gc 门禁）
3. `fix(worker): signal a resync when a durable cursor predates the retained floor`（D4，服务端 + `session-store.ts` 客户端）
4. `feat(worker): collect spent projection outbox and applied-ledger rows`（D5，与 D3 同一启动 pass 或紧随）
5. `docs: …` 本文件状态词随各阶段实施结果更新。

每阶段自带 wiring 测试；改到 sampled response（如 events 端点新增 resync 帧/头）按 AGENTS.md 更新契约样本。

## 5. 测试计划（wiring，非纯函数；全部 node01 Linux `go test -race`）

- **增量跳过**：建 3 个 session 各写入若干，跑 Rebuild 全量 → 断言各 `projection_build_marks` 落；无新写入再跑 Rebuild
  → 断言 session 未被重扫（用现有 `openCountingDB` 计数法，`agent_flow_acceptance_summary_test.go:210` 同款），
  statement 数与 session 数成正比而非与历史行数成正比。
- **变化只重导该 session**：改一个 session 的 model_calls，Rebuild → 只有它的 usage_mark 前进、数值正确（delta 之和 == 全量）。
- **崩溃幂等**：只写投影不写 mark（回滚），重跑 → 结果与一次成功重导逐字节一致，usage 无双计。
- **schema 失效**：`source_schema_version` 落后 → 强制重导。
- **run_events 保留**：终态旧 run 被收、非终态/最新/状态读不出三种情形都不删；一个 pass 内 session 游标仍单调。
- **resync 契约**：cursor < floor 时首帧为 resync；客户端走整窗重载（`session-store.ts` 层测试 + 一条 e2e 走 live 栈）。
- **outbox/ledger 保留**：已投影行过宽限删除后不再被 drain；ledger 先于未投影行被删会双计——用反例钉住「保留期 >= 寿命」。
- **成本数字（先测后做）**：构造大历史 fixture，量 Rebuild 现全量 vs 增量跳过后，给决策提供依据。

## 6. 风险与权衡

- **近实时 vs 强实时**：走 D2-A 会让 owner/usage 视图仍是「启动刷新」，与今日一致——不新增回归，但也不改善。
  若产品要进程内 usage 增长，必须上 D2-B（补生产者），D1 的水位线与 B 可共存。
- **水位线正确性**：依赖源表 rowid 单调。UPDATE（非 INSERT）不改 rowid → 改了旧行不触发重导。
  对 owner/attention 这类以 `updated_at` 排序的投影，UPDATE 旧行的可见变化会被水位线漏掉。
  需评估：这些表是否「只追加」，还是「可就地改」。这是本设计**最大的正确性风险**，实施前必须逐表核实（见 §7-Q3）。
- **保留窗口过短**：断了很久再回来的客户端会频繁 resync（整窗重载），体验成本；窗口要够覆盖正常离线间隔。
- **删事件与 FK/审计**：只删 `run_events` 行不删 run 行，`model_calls`/`messages` 留全；但「从事件流重建某旧 run 全貌」
  的能力随之受限——需确认没有依赖旧 run_events 的重放路径（§7-Q4）。

## 7. 待用户确认的决策点

1. **保留窗口取值**：run_events 保留多久（建议默认 30 天 + 每 session 最新 run 永久，可配）？grace 期多长？
2. **usage 新鲜度**：走 D2-A（近实时、启动对账，改动小、符合现状语义）还是 D2-B（补 outbox 生产者、进程内实时，
   热路径加写）？这是产品语义选择，不是纯技术选择。
3. **源表可变性核实**：`owner_index`/`attention_summaries` 的源表（`agent_runs`、`attention_items` 等）是否存在
   「只改不改 rowid 的 UPDATE」使水位线漏更新？若有，改用 `MAX(_rowid_)` + `updated_at` 复合水位，或对可改表退回全量重导。
4. **旧 run_events 是否有重放依赖**：除 SSE 实时续读外，是否有 fork/resume/审计导出读旧 run_events？决定能否安全剪。
5. **resync 粒度**：整窗重载（简单、现状有路径）还是从 floor 起的部分重放（省流量、客户端复杂）？

> 本文不含实施。请就 §7 给方向，尤其 D2 的产品语义选择与 §6 的水位线正确性风险（Q3）——
> 这两点决定 D1 是纯收益还是需先补 D2-B。
