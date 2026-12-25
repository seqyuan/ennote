# agentflow cancel/终态时序测试 flake：根因与确定性改造（2026-12-24）

> 状态：**已实施（2026-12-25）。** D1–D4 落地（D4 独立 commit）。实施记录见 §8。
> 触发：v0.41.0 发版期间 CI 反复红于 `internal/agentflow` 的时序测试；基线提交 `4e00f93`
> （实施前）的 CI 同一 job 亦红，确认为 pre-existing。本稿定位根因并给出确定性改造方案。
> 锚点：所有 `path:line` 均在 2026-12-24 工作树（`8545ab7`，v0.41.0）实读核实。

## 0. 结论摘要

| # | 根因 | 性质 | 方案 |
|---|------|------|------|
| RC1 | cancel 触发助手在「节点已 claim、子 Run 尚未记录」的中间态开火 | 测试侧观测竞态（fan-out 路径已完全证实） | D1：改用 fake 已有的 `onCreate` 钩子，在子 Run 存在的瞬间确定性触发 |
| RC2 | `waitTerminal` 只等终态三连写的第一写，测试随即断言第三写的结果 | 测试侧观测竞态（已本地复现） | D2：`waitTerminal` 等完整终态契约（flow state + anchor） |
| RC3 | 双 Start 测试的取代点完全由调度器决定；CI 负载下命中任意上限 | 机理**未完全定位**（诚实声明） | D3：同步取代点 + 超时强制诊断输出 |
| — | fake `UpdateNode` 缺生产 SQL 有的 epoch 守卫 | fake/生产保真度缺口 | D4：可选，单独裁决 |

**不改生产 orchestrator 逻辑。** cancel/epoch/终态写入逻辑本身正确；flake 全部是测试对
中间态的观测竞态。唯一涉及生产语义的是 D4（fake 保真度），单独列为可选项。

---

## 1. 观察到的失败（证据）

| 测试 | 观察处 | 失败模式 |
|------|--------|----------|
| `TestOrchestratorSecondStartSupersedesTheFirst`（`orchestrator_epoch_test.go:59`） | CI `7c1ef55`（5s 上限）、`89aa434` -race（20s）、`8545ab7`（30s） | `waitTerminal` 超时，`state=running`；**每次都恰好等于当时上限** |
| `TestCancelledFlowKeepsItsLedger`（`orchestrator_test.go:1230`） | CI `8545ab7` go-test(-count=1)；本地全包压测第 3 轮亦现同族 | 0.01s 断言失败（CI 日志已过期，确切断言未取回，见 §5.0） |
| `TestCancelAccountsTheUsageOfTheChildItStopped`（`orchestrator_test.go:1348`） | CI `8545ab7` go-test(-count=1) | 0.01s 断言失败（同上） |
| `TestTerminalGateRuntime`（`orchestrator_test.go:1861`） | **本地复现**（全包压测第 3 轮，0.02s） | `orchestrator_test.go:1884`：`anchorStatus` 期望 `failed` 实得 `running` |

本地复现条件：`go test ./internal/agentflow/ -count=1` 全包循环（单跑这些测试从不失败）。
`GOMAXPROCS=2 go test ./internal/agentflow/ ./internal/store/ -count=1` 并行压测 10 轮未复现
supersede 超时；`GOMAXPROCS=2 -race -count=8` 单包亦未复现。**CI 独有性与负载相关性成立，
但 supersede 的确切挂起机理静态分析未定位**——不冒充已解。

既有缓解（已实施，非本稿内容）：`waitTerminal` 上限 5s→30s（`8545ab7`）。上限抬高对
RC1/RC2 无效（0.01s 断言失败），对 RC3 也只是推迟超时——**抬上限不是修复**，本稿取代之。

---

## 2. 根因（逐条实读）

### RC1 — cancel 助手在 claim 中间态开火

**dispatch 是两段写，中间没有子 Run：**

- `dispatchHeroChild`（`orchestrator.go:549`）：先 CAS claim `pending→running`
  （`:553-557`，**不带 ChildRunID**）→ `CreateTaskChild`（`:573`）→ 第二次写才记录
  `ChildRunID`（`:590-595`）。
- `runFanOutTask`（`orchestrator_fanout_retry.go:24`）：同样先 claim（`:30-34`），
  然后实例循环；**每个实例 dispatch 前都查 cancel**（`:101`），轮次顶也查（`:77`），
  轮次结算后还查（`:163`）。

**助手只看节点状态：**

- `requestCancelWhenRunning`（`orchestrator_test.go:1036-1055`）：每 2ms 轮询
  `ListNodes`，一见 `TerminalState == FlowNodeRunning` 就 `SetCancelRequested`。
  claim 写落地即满足条件——**此时子 Run 可能尚未创建/记录**。

**cancel 执行按已记录的子 Run 计数：**

- `cancelRemaining`（`orchestrator.go:859`）对非终态节点取 `nodeChildIDs`
  （`orchestrator_settle.go:309-322`：`ChildRunID` + `ChildRunIDs`）；claim 中间态的
  节点 childIDs 为空 → 无可停之子 → `stopped` 计数与 token 折叠都少。

**fan-out 失败序列（完全证实，解释 `TestCancelledFlowKeepsItsLedger`）：**

1. `fanOutDef(2)`：scan-0/scan-1 均 blocked。
2. claim scan 节点（running，无实例）→ 助手 2ms 轮询命中 → 置 cancel 标志。
3. 实例循环在 dispatch scan-1 **之前**的 `:101` 检查命中标志 → `cancelRemaining`。
4. 只有 scan-0 被停：`stopped=1≠2`、`tokens=2000≠3000` → 断言即刻失败。

本地 claim→首实例窗口亚毫秒，2ms 轮询几乎抓不到；CI 负载下调度间隙放大，轮询稳赢。
**这是测试助手的触发条件错误，不是生产 bug**：生产中用户 cancel 落在 claim 窗口是合法
输入，orchestrator 的行为（停掉已存在的子、cancel 未 dispatch 的节点）正确；测试意图是
「cancel 落在子 Run 在飞时」，助手却允许落在「子 Run 存在前」。

单任务变体（`TestCancelAccountsTheUsageOfTheChildItStopped`）共用同一助手；cancel 经
结算循环 tick（`orchestrator_settle.go:87-96`）或主循环顶（`orchestrator.go:309`）观测。
确切失败断言未取回（CI 日志过期），**列为 §5.0 捕获项**，不预设结论。

### RC2 — waitTerminal 观测的是三连写的第一写

`failKeepingUsage`（`orchestrator_flow_state.go:33-40`）顺序三写：

```
:37  UpdateFlowState(failed)      ← waitTerminal 一见即返回
:38  PublishFlow(flow_failed)
:39  TerminateAnchor(RunFailed)   ← 测试断言的对象
```

`waitTerminal`（`orchestrator_test.go:777-790`）轮询 `run.State`，第一写落地即返回。
`TestTerminalGateRuntime` 在 `:1882-1884` 随即断言 `fake.anchorStatus == RunFailed`
（fake `TerminateAnchor`：`orchestrator_test.go:413-421`）——读在第一、三写之间。
**已本地复现**（0.02s，`running` vs `failed`）。

同形风险面：所有「`waitTerminal` 后立即断言 anchor/事件」的测试。已定位的 anchor 断言：
`orchestrator_test.go:816, 991, 1152, 1336, 1884`（实施时全量审计，见 D2）。

### RC3 — supersede 测试：未同步的双 Start（机理未完全定位）

测试（`orchestrator_epoch_test.go:59-78`）：`Start; Start; assert epoch==2; waitTerminal`。
两个 goroutine 的启动交错完全由调度器决定。已核实的 fake/生产差异：

- fake `UpdateFlowState` **有** epoch 守卫（`orchestrator_test.go:293-307`）；
- fake `UpdateNode` **没有** epoch 守卫（`:172-179`），生产 SQL 有（见 D4）。

静态分析未能构造出「flow 永远 running」的确定序列；观察特征是**命中任意上限**
（5/20/30s 皆然）而非「慢」——更像挂起/活锁，而非单纯调度慢。诚实结论：**未定位**。
因此 D3 不做「猜测性修复」，而是：(a) 把取代点变成确定性的，消除调度交错这个变量；
(b) 给 `waitTerminal` 超时加强制诊断，让下一次 CI 出现时产出证据而非裸超时。

---

## 3. 方案

### D1 — 事件驱动的 cancel 触发（替代 requestCancelWhenRunning）

fake 已有钩子：`onCreate`（`orchestrator_test.go:588-590`）在 `CreateTaskChild` 内、
子 Run 已注册时同步回调——「测试能在子 Run 存在的瞬间行动的唯一方式」（原注释）。

新助手：

```go
// cancelWhenChildExists 在第 n 个 handle 子 Run 创建的瞬间置 cancel 标志。
// 无轮询、无 sleep：触发点是 substrate 的同步钩子，不是对中间态的猜测。
func cancelWhenChildExists(t *testing.T, fake *fakeStore, children *fakeChildren,
    handle string, n int) {
    created := 0
    children.onCreate = func(h string) {
        if h != handle { return }
        created++
        if created == n {
            if err := fake.SetCancelRequested(context.Background(), "flow-run-1"); err != nil {
                t.Errorf("request cancel: %w", err)
            }
        }
    }
}
```

**为什么确定安全：** orchestrator 是单 goroutine；标志只在它的下一个检查点被观测，
而检查点都在「当前 dispatch 步骤完成之后」。fan-out 取 `n = 实例数`：第 n 个实例的
`onCreate` 置标志时，实例循环的下一个检查点是**下一轮轮次顶**（`:77`）——所有实例
已 dispatch。单任务取 `n=1`：标志在结算 tick/主循环顶被观测，此时 `ChildRunID` 已记录
（record 写与 dispatch 同 goroutine 顺序完成）。两类测试的 `stopped`/token 断言不变。

迁移全部 5 个调用点（`orchestrator_test.go:1091, 1131, 1240, 1357, 1528`）。
`requestCancelWhenRunning` 删除。保留一个兜底：若 `onCreate` 从未触发（dispatch 失败），
测试会由 `waitTerminal` 超时+诊断（D3）暴露，而不是助手的 5s 静默轮询。

**被否决的替代**：给轮询助手加「ChildRunID 非空」条件。只关上 claim 窗口，仍是轮询，
fan-out 仍可能在实例数不齐时开火——半截修复，否决。

### D2 — waitTerminal 等完整终态契约

orchestrator 的终态契约包含 anchor（每条终态路径都 `TerminateAnchor`）。`waitTerminal`
改为等到 **`run.State` 终态 且 `anchorStatus` 终态**：

```go
func waitTerminal(t *testing.T, fake *fakeStore) domain.FlowState {
    // 终态 = flow state 终态 + anchor 终态。只等第一写会让断言读在三连写中间。
    ...
    if run.State.Terminal() && fake.anchorStatus.Terminal() { return run.State }
    ...
}
```

**审计例外**：故意让 anchor 写失败/滞后的测试（`getRunFailFrom` 等故障注入）若存在，
提供 `waitFlowState`（旧语义）供其显式使用。实施时全量审计 §2 RC2 列出的断言点及
所有 `waitTerminal` 调用（163 处），确认没有「flow 终态但 anchor 故意不终态」的合法用例；
**若审计发现这样的生产路径，那是生产 bug，本稿升级为包含修复**——这是 D2 的附带价值。

**被否决的替代**：各测试自行轮询 anchor。分散、易漏、把同一个契约复制 163 份，否决。

### D3 — supersede 测试确定性化 + 超时诊断

1. **同步取代点**：保留双 Start 场景（recovery 真实产生它），但 Start2 之前先等 G1
   真正进入循环（观测 `flow_started` 事件或首个节点 claim，经 channel/钩子），再 Start2。
   取代发生在「G1 确在飞行中」这一确定前提下，断言不变（epoch==2、恰好一次
   `flow_completed`）。
2. **纯确定性变体**：用 fake 已有旋钮 `supersedeAfterEpochReads`
   （`orchestrator_test.go:64-67, 355-358`）新增单 Start 测试：epoch 在受控读取次数后
   前进，验证取代逻辑本身，零 goroutine 竞态。
3. **超时诊断（强制）**：`waitTerminal` 超时时 `t.Logf` 输出：当前 epoch、各节点
   state+childIDs、各子 Run status、事件类型序列；并 dump 相关 goroutine 栈
   （`runtime.Stack`）。下一次 CI 挂起将产出可分析的证据。诊断对全部 163 个调用点生效。

### D4 —（可选，单独裁决）fake UpdateNode 补 epoch 守卫

生产 SQL 的节点写有 epoch 守卫，fake `UpdateNode`（`:172-179`）没有。补齐使 fake 诚实，
但可能改变依赖「被取代的写仍落地」的测试行为——**若审计发现有测试依赖该行为，那个依赖
本身是发现**。建议与 D1–D3 同 PR 但独立 commit，评审可单独否决。

### D5 —（否决，仅备案）CI 降载

对 agentflow 包 `-p 1` / 钉 GOMAXPROCS。掩盖而非消除竞态；仅当 D1–D3 落地后诊断仍证明
是纯调度饥饿时再议。不作为本稿方案。

---

## 4. 不做

- 不改生产 orchestrator 的 cancel/epoch/终态逻辑（正确性未被任何证据挑战）。
- 不重写 fake 基底（只用已有钩子；D4 是唯一的保真度改动且可选）。
- 不继续抬 `waitTerminal` 上限（已证明对 RC1/RC2 无效，对 RC3 只是推迟）。

---

## 5. 验证矩阵

**5.0 捕获（实施前）**：全包压测循环（`-count=1`，`GOMAXPROCS=2`，带断言日志）直到
捕获 `TestCancelAccountsTheUsageOfTheChildItStopped` 的确切失败断言，回填本稿 §2 RC1
单任务段。若 20 轮未捕获，记录在案并以 D1 后的确定性断言为准。

| 层 | 验证 | 通过标准 |
|----|------|----------|
| D1 | 5 个迁移测试各 50× `GOMAXPROCS=2 -race` | 零失败；fan-out `stopped==2` 确定成立 |
| D2 | `TestTerminalGateRuntime` 50× 压测；anchor 断言审计清单 | 零失败；审计无合法例外或例外已用 `waitFlowState` |
| D3 | supersede 双 Start + 确定性变体各 50× 压测；诊断单测（构造卡死 fake） | 零失败；超时输出含 epoch/节点/子 Run/事件/栈 |
| 全量 | `go test ./... -race -count=1`；CI 两个 Go job | 全绿 |
| 边界 | 生产代码 diff | 除 D4（若采纳）外为零 |

---

## 6. 风险

| 风险 | 缓解 |
|------|------|
| D2 契约收紧暴露真实终态路径 bug（anchor 未终态） | 这是收益不是风险，但预留分诊时间；审计先行 |
| D1 改变标志落地瞬间（dispatch 中 vs 记录后），个别测试期望可能漂移 | 期望不变是验收条件；任何漂移先调查再改断言 |
| D4 epoch 守卫打破隐式依赖被取代写的测试 | 审计 + 独立 commit + 可单独否决 |
| RC3 机理未定位，D3 后仍可能挂起 | 诊断输出保证下一次产出证据；不声称已根治 RC3 |

---

## 7. 评审待决

1. **D4 是否纳入本 PR**，还是单独跟进？
2. **D2 的例外处理**：`waitFlowState` 双助手 vs 给 `waitTerminal` 加选项参数——偏好？
3. **RC3 是否值得先跑一次带诊断的 CI 压力运行**（workflow_dispatch + 压测参数）再落 D3，
   还是直接按 D3 实施、以诊断兜底？
---

## 8. 实施记录（2026-12-25）

按评审推荐实施：D4 纳入但独立 commit；D2 双助手方案经审计后简化（见下）；RC3 直接实施
D3 以诊断兜底。

**§5.0 捕获结果**：压测第 2 轮**本地复现了 supersede 挂起**（30s，state=running）——
RC3 不再是 CI 独有。单任务 cancel 测试的确切断言仍未捕获（压测先命中 supersede），
D1 后该测试 50× 压测零失败，确切断言已无捕获必要，记录在案。

**与设计的偏差**：

1. **D2 未加 `waitFlowState`**：全量审计 163 个 `waitTerminal` 调用与全部 anchor 断言点
   （`orchestrator_test.go:816, 991, 1152, 1336, 1595, 1884, 2353`）及故障注入测试
   （`getRunFailFrom` 两处均不经 waitTerminal），**零合法例外**——收紧后的契约无人需要
   豁免，加一个无人用的助手是死代码。若未来故障注入测试需要，再补。
2. **D1 fan-out 触发点**：实例 handle 是 `scan-0`/`scan-1`（不是 `scan`），故
   `TestCancelledFlowKeepsItsLedger` 在 `scan-1` 创建时触发（n=1），语义等价于
   「两个实例都已 dispatch」。
3. **D3 确定性变体**：已有 `TestOrchestratorExitsWhenSuperseded`（knob=1）覆盖「退出」；
   新增 `TestOrchestratorRecoveryAfterMidLoopSupersedeConcludesOnce`（knob=2 +
   `onSupersede` 钩子 channel）覆盖「恢复后恰好一次终结」。双 Start 测试以
   `flow_started` 事件同步取代点。
4. **D4 审计结果**：fake 补 epoch 守卫（UpdateNode/UpdateNodeByHandle/
   CommitConvergenceRound/FoldChildUsage/AddTokenUsage/SetAnchorRunning/
   TerminateAnchor，镜像 `store/flow_epoch.go`）后**无任何测试依赖被取代的写落地**，
   全套零破坏。

**RC3 机理状态（诚实）**：同步取代点后 50× 压测零复现，支持「未同步的启动交错是触发
变量」；静态分析仍未构造出确定挂起序列。诊断输出（epoch/节点/子 Run/事件/goroutine 栈）
已就位——若再挂起，产出的是证据而非裸超时。不声称已完全定位 RC3。

**验证**：目标测试 50× `GOMAXPROCS=2 -race` 全过；全包 5× `GOMAXPROCS=2` 全过；
`go test ./... -count=1` 与 `-race` 全绿。
