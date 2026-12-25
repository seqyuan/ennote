# 默认沙箱的 git 执行面收窄 + isolation 的独占 lane 保证（2026-12-22）

> 状态：**D1 + D2 均已实施、在 Linux 实测通过并已推送**（D1 `4e00f93`、D2 `93bef20`，
> 均在 origin/main；本行于 2026-12-25 补记推送状态——原提交时点为「尚未推送」，
> 推送后未及更新，按 AGENTS.md 状态词必须与代码一致的要求补正）。本文是设计记录，按
> AGENTS.md「Repository Hygiene」随仓库提交。实施中发现本文四处需更正，均保留理由、
> 不静默改设计：§4 一条测试期望写错（D2）；D1 的身份注入决定不做；D1 代码草案漏了
> 只读模式守卫；**G3 实测失败**，`/dev/null` 掩码改为只读绑定整个 `.git/info` 目录
> （后三条见 D1 末段与 §4）。
> D2 前端验证（macOS，本机无 Go）：`npm run typecheck` 干净；`npm run lint` 0 errors /
> 四守卫全绿（design tokens、file-sizes 668 文件 21 天花板、hardcoded copy 0、
> 契约覆盖 140/173 棘轮未退）；`npm test` 687 passed / 1 failed——该失败是
> `tests/unit/ennote-pack.test.ts` 的 macOS `os.tmpdir()` `/var`→`/private/var`
> 符号链接问题，**已在 HEAD 的临时 worktree 上复现同一失败**，与本次改动无关。
> `tests/unit/graph-parallelism.test.tsx` + `graph-ops.test.ts` 35 tests 全绿。
> **Go/bwrap 验证（node01，Linux x86_64，Go 1.24.11，bwrap 可用且 userns 正常）**：
> 在 `/tmp` 的独立克隆里跑（`--no-hardlinks`；源仓库工作树未被触碰，其 200 个未提交
> 条目原样保留）；7 个改动文件与本地逐字节一致（sha256 逐一比对）。
> `gofmt -l` 干净；`go build ./...` exit 0；`go test -race -count=1 ./...`
> **exit 0，45 包 ok / 0 FAIL**。G1–G5 在 `ENNOTE_REQUIRE_BWRAP=1` 下**全部 PASS、
> 无 skip**：G1 `GIT_RENAME=DENIED`（自绑定确实挡住 rename，**核心假设成立**）、
> G2 `COMMIT=1`、G3 无 `warning:`、G4 三个种植点 DENIED 且工作树 `.gitattributes`
> 可写、G5 正向对照确认宿主侧 checkout 确实执行种下的 smudge driver。
> D2 的 9 个 lane 子测试 + reader lane 测试全 PASS。
> **e2e 本地未跑**：本机未安装 Playwright Chromium（`browserType.launch` 报
> Executable doesn't exist）。`GraphParallelism.tsx` 本次未改，其单测已绿；
> `tests/e2e/graph-isolation.spec.ts` 只钉 mutation payload，仍需在有浏览器的环境跑一次。
> 触发：用户问「这三项是否都必要做」。核实结论：第 1、2 项必要，第 3 项（LiveSeq
> connection epoch）现在不必要——`LiveSeq` 全仓库无消费者（只有 `api/events.go:174`
> 序列化与一个测试），前端只在生成类型 `lib/worker-api.gen.ts:3783` 出现，真正被消费的
> `lastSeq` 是 durable 游标且工作正常。该项并入 Relay 同步基底设计，不在本文范围。
> 所有 `path:line` 引用均已实读。G1–G6 原为待验证闸门（本机 macOS 无 Go / 无 bwrap），
> 现已在 node01 实测，结果如上；**G3 是唯一实测失败并因此改了实现的一条**。

## 0. 症状与证据

| # | 症状 | 证据 |
|---|------|------|
| A1 | 默认 workspace 只 mask `.ennote`，`.git/config` 对沙箱内可写 | `internal/workspace/bwrap.go:94-98` |
| A2 | 宿主侧 git 以 Worker 权限跑 canonical repo，`hostGitOverrides` 不覆盖 attribute 驱动的 filter/merge driver（注释自陈） | `internal/workspace/worktree.go:61-78` |
| A3 | 触发点真实存在：`worktree add` → checkout → smudge；`merge` → merge driver | `worktree.go:141`、`:167` |
| A4 | isolation flow 里的 **reader task 跳过 provision**，跑在默认 workspace —— 种植点 | `internal/agentflow/orchestrator.go:564`（`&& !node.ReadOnly`） |
| A5 | 文案与代码注释都承诺「降级回退独占 lane」 | `lib/locales/graph/en.ts:33,35`、`zh-CN.ts:33`；`internal/domain/agentflow.go:508-509`、`:599-600` |
| A6 | lane 选择从不查 isolation；`WorktreeIsolationEnabled()` 全仓库仅 3 个非测试调用点，无一在调度里 | `orchestrator_ready.go:112`；`orchestrator.go:218`、`:564` |
| A7 | 降级**已实现**，但降到的是共享 canonical workspace，不是独占 lane | `cmd/ennoworker/flow_worktree.go:39-41`、`:45-54` |
| A8 | provision **error** 是 fail-closed（task 失败），这是故意的正确行为，不是缺陷 | `orchestrator.go:566-570` |
| A9 | `isolation + allowDisjointWriters` 组合合法且 UI 可达（toggle 保留该字段） | `validate.go:365-394` 不拒绝；`components/graphs/GraphParallelism.tsx:26-30`；`tests/e2e/graph-isolation.spec.ts:122,132` |
| A10 | `selectLaneBatch` 无直接单测，只被编排 E2E 间接覆盖 | 全仓库仅 `orchestrator.go:464` 一个调用点 |

**A5/A6/A7 合起来的真实后果**（比「注释写错了」严重）：一个声明了
`isolation: worktree` + `allowDisjointWriters: true` + `max > 1` 的 flow，在非 git
项目或 `ENNOTE_SANDBOX=none` 下，writer 会**并行跑在共享 canonical workspace 里**，
而 UI 明确告诉用户此时是「独占的 canonical lane」。这是用户可见承诺与实现不符。

**A1–A4 合起来的可达路径**：isolation flow 的 reader task（或任何非 isolation flow
的 writer）在默认 workspace 里种下 `.git/config` 的 `filter.<n>.smudge` /
`merge.<n>.driver`，随后同项目某个 writer 的 `AddWorktree` / `MergeBack` 以 Worker
权限执行它。`hostGitOverrides` 用 `-c` 压掉了「值是命令」的旋钮，但 driver 名不可
静态枚举，压不住。

## 1. 设计决策

### D1 默认 workspace 的 git 执行面收窄（解 A1–A4）

**修在沙箱边界，不修在宿主侧 git。** 理由：driver 名不可静态枚举，而「读 config 再
逐个 `-c` 中和」存在 TOCTOU 窗口（沙箱内进程可在两次调用之间改写 config）。沙箱边界
是唯一没有竞态的位置。这也与 `worktree.go:69-70` 自己写明的闭合路径一致。

**机制：自绑定 + 三个只读叠加。** 在 `buildBwrapArgsMode` 的 `.ennote` mask 之后、
`if m.Worktree != nil` 之前插入，仅在默认路径且可写模式（`m.Worktree == nil &&
!readOnlyWorkspace`）生效。下面是**实施后的最终形态**（原草案的两处更正见本节末段）：

```go
if m.Worktree == nil && !readOnlyWorkspace {
    gitDir := filepath.Join(m.Jail.Root(), ".git")
    if info, err := os.Lstat(gitDir); err == nil && info.IsDir() {
        // 自绑定让 .git 成为挂载点，从而无法被 rename/unlink 掉包；内容仍可写——
        // git 要直接在 .git 里创建 index.lock、COMMIT_EDITMSG 等新文件。
        args = append(args, "--bind", gitDir, "/workspace/.git")
        // info 绑整个目录，不是 info/attributes 单个文件（G3 实测教训，见下）。
        for _, name := range []string{"config", "hooks", "info"} {
            source := filepath.Join(gitDir, name)
            if _, err := os.Lstat(source); err != nil {
                source = "/dev/null"
            }
            args = append(args, "--ro-bind", source, "/workspace/.git/"+name)
        }
    }
}
```

四个要点，每个都有理由：

1. **自绑定是必需的，不是装饰。** 只读绑定单个文件挡不住 `mv .git .git-old && mkdir .git`：
   rename 作用在父目录 `/workspace`（可写）上。把 `.git` 本身变成挂载点后，rename/unlink
   它返回 `EBUSY`。**G1 已在 node01 实测通过**（`GIT_RENAME=DENIED`）——这原是本设计
   唯一未经验证的核心假设，现已成立。
2. **不能把整个 `.git` 绑成只读。** 共享 workspace 里 git 要在 `.git` 根下**创建新文件**
   （`index.lock`、`COMMIT_EDITMSG`、`MERGE_HEAD`、`ORIG_HEAD`）。只读 `.git` 会让每次
   commit 失败。所以只能「目录可写 + 三个执行面只读」。
3. **`.git/info/attributes` 是第三个种植点**，`worktree.go:67-68` 的注释只提了
   `.gitattributes`。git 的 attribute 来源有三处：`$GIT_DIR/info/attributes`、工作树
   `.gitattributes`、`core.attributesFile`。前者在默认 workspace 可写，必须一并绑。
   反过来，**工作树 `.gitattributes` 保持可写**——它是跟踪文件，且 driver 需要 config
   与 attributes 两半同时成立，掐掉 config 那半就够了。
4. **`info` 绑整个目录，不绑 `info/attributes` 单个文件——G3 实测失败后改的。**
   原草案对缺失的 `info/attributes` 用 `/dev/null` 掩码，并预言了风险：既有 alternates
   掩码有过「字符设备让 git 每条命令都 warn」的教训（`bwrap.go:151-178`、
   `bwrap_linux_test.go:134-136`）。**实测确认预言成真**：node01 首跑 G3 失败，
   `warning: 不能访问 '.git/info/attributes': 权限不够` 出现两次。
   本文原定的回退是「Worker 自有的空掩码文件」（照 `AlternatesMask` 范式）。实施改用
   **更简单的一条**：`git init` 必然创建 `.git/info`（内含 `exclude`），把该目录整个
   绑成只读即可——既拒绝写 `attributes`，也拒绝**创建**它，而 git 读不到 attributes
   本就是正常仓库状态，不告警。无需掩码文件，也就没有 `AlternatesMask` 那类「掩码源
   自身被投毒」的面。代价：`.git/info/exclude` 一并只读，但那是宿主侧写的，agent 无
   合法写入需求。`hooks` 缺失时仍用 `/dev/null`——实测静默：git 的 hook 查找走
   `access()`，不像 attributes 那样告警。

**覆盖范围**：`filter.<n>.clean/smudge`、`merge.<n>.driver`，以及同族的
`diff.<n>.textconv`（注释未点名，但同样是 attribute 驱动、同样没被 `-c` 覆盖，同一修法
一并解决）。

**沙箱内 git 身份：决定不注入（偏离原设计，用户 2026-12-22 定）。** 原设计要在
`safeEnvironment` 注入中性的 `GIT_AUTHOR_*`/`GIT_COMMITTER_*`，理由是沙箱 `HOME` 是
runtime 目录（`tools/bash.go:117`）、看不到宿主 `~/.gitconfig`，所以 agent 的身份要么走
`git -c user.name=...`，要么走 `git config user.email`——后者正是 D1 要禁的写。

实施中核实出原设计漏掉的副作用：**`GIT_AUTHOR_*`/`GIT_COMMITTER_*` 会覆盖仓库既有身份**，
注入中性值等于把 `Ennote <ennote@localhost>` 写进用户的 git 历史、覆盖真实署名。同时核实
**只读绑定仍允许读 config**，所以已配好 `user.name/email` 的仓库 commit 照常工作
（`initCanonical` 的 fixture 正是这种）。受影响的只有「仓库无身份 + agent 用 `git config`
设身份」这一条路径，比原设计估计的窄。

权衡后取最小改动：`safeEnvironment` 不动。代价是该路径下的 agent 必须改用
`git -c user.name=... -c user.email=...`——仓库自己的 Linux 测试本来就是这个写法
（`bwrap_linux_test.go:108`）。备选的「宿主侧解析真实身份后注入」能同时保住署名并解锁
该路径，但要多一处宿主侧 config 读取与缓存，本期不做。

**实施补充：只读模式必须跳过。** 原设计的代码草案只判 `m.Worktree == nil`。但
`readOnlyWorkspace` 模式下整个 `/workspace` 已是 `--ro-bind`，再加一条可写的
`--bind .git /workspace/.git` 会**把只读检查工具的 `.git` 变成可写**，反而打破只读保证。
实施加了 `&& !readOnlyWorkspace`：只读模式下种植面本就关着，无需任何新绑定。
`TestBubblewrapReadOnlyWorkspaceAddsNoWritableGitBind` 钉住这条回归。

### D2 isolation ⇒ 独占 writer lane（解 A5–A7、A9）

**让代码兑现文案，而不是改弱文案。** 文案在三处承诺独占 lane（A5），且 Stage 1 的定义
本来就是「隔离单个独占 writer」（`domain/agentflow.go:509-510`、`validate.go:390`）。
所以正确的不变量是：

> **isolation 开启 ⇒ writer lane 恒独占**，与 `allowDisjointWriters` 无关。

一行改动，`orchestrator_ready.go:112`：

```go
disjoint := def.DisjointWritersEnabled() && !def.WorktreeIsolationEnabled()
```

这样 A7 的 nil 降级（非 git / none 沙箱）落到的就是**独占的** canonical lane，文案成立；
A8 的 error 路径仍是 fail-closed，不变。

**为什么是「覆盖」而不是「发布时拒绝该组合」**：UI 的 toggle 在开关 isolation 时保留
`allowDisjointWriters`（`GraphParallelism.tsx:28`），e2e 钉住了关闭 isolation 后
`{max: 6, allowDisjointWriters: true, isolation: ""}` 的往返（`graph-isolation.spec.ts:132`）。
发布时拒绝会打断这个往返，并让已发布的合法 revision 在重新发布时被拒。覆盖则两个字段
各自保留语义：isolation 关时 disjoint 照常生效。

**注释更正**（「状态词必须与事实一致」）：`domain/agentflow.go:506-510` 与 `:598-600`
改为明确三件事——isolation 强制独占 lane；`allowDisjointWriters` 在其开启期间不生效；
provision **error** 是 fail-closed 而非降级，只有「不可用」（非 git / none）才降级。
`orchestrator_ready.go:89-94` 的 `selectLaneBatch` 注释同步说明该覆盖。

**文案**：`nonGitHint` 已经正确，不动。新增事实是「隔离期间并行写选项不生效」，加进
`isolationHint`（两个 locale 同步，走 `t()`，不硬编码）。`isolationConfirm.description`
里「falls back to the exclusive lane」现在成立，不动。

**契约**：`contracts/openapi.yaml` 的 `FlowParallelism.description`（:4800 附近）补一句
isolation 覆盖 `allowDisjointWriters`。description 改动会进生成类型的 JSDoc，所以
**必须同提交重生成 `lib/worker-api.gen.ts`**。形状未变，无需新契约样本，
`check:contract-coverage` 棘轮不动。

**保留 writes scope 校验**：`validate.go:379` 要求 isolation 下每个 writer 声明非空
writes。独占 lane 下它不再用于调度，但仍是 Stage 1 的作者契约、且 Stage 2 需要它。
不放宽。

## 2. 不做什么

- **不做 Stage 2 并行隔离写。** 它是功能不是缺陷，且 D1/D2（epoch + 原子账本）落地
  **并不等于解锁**：还需要多 worktree 回合 canonical HEAD 的 merge-back 顺序与冲突
  结算语义。独立设计。
- **不改 `LiveSeq` / connection epoch。** 无消费者，今天没有东西能被它破坏；现在单独
  改等于在 Relay 连接 epoch 设计之前先猜形状。顺带记录两处同族注释不实，留给那项一并
  纠正：`domain/run.go:639` 说 "connection-local sequence"，实际是 coalescer-buffer-local
  （每 stream、每 coalescer 实例一个 `seqBase`，`events/writer.go:96`）；
  `events/live_test.go:124` 断言的也只是单 buffer 内单调。
- **不动 worktree 路径的 `.git` 文件重定向。** worktree 的 `.git` 是指向 admin 目录的
  文件、在可写 workspace 内，改写它可让**沙箱内**的 git 用攻击者 config——但那是沙箱
  权限，不是 Worker 权限，不构成本文的提权。记录为残留，不在本期扩大。
- **不动 `SandboxNone`。** 该模式根本没有边界（`main_v2.go:73` 已明确告警），D1 无从
  施加；文案已把它列为降级条件。
- **不修 `.git` 之外的宿主侧 git 面。** `skillsmgmt/exec.go:462` 用 `--git-dir` 指向
  Worker 自有 bare 仓库，非用户内容控制，不在本威胁模型内。

## 3. 分阶段提交

1. `fix(worker): bind the canonical git config read-only in the default sandbox`
   —— `bwrap.go` + `bwrap_args_test.go` + `bwrap_linux_test.go` + `worktree.go`
   注释更正 + 本文。**不含 `tools/bash.go`**：身份注入已决定不做（见 D1）。
2. `fix(worker): make worktree isolation force the exclusive writer lane`
   —— `orchestrator_ready.go` + `domain/agentflow.go` 注释 + 新增
   `orchestrator_ready_test.go` + 两个 locale + `contracts/openapi.yaml` +
   重生成 `lib/worker-api.gen.ts`。

两个提交各自独立可编译、可测试。D1 与 D2 无代码耦合，但**同属一次 review 的结论**，
按顺序提交，不合并成一个。

## 4. 测试与验证闸门（已在 node01 实测）

**本机 macOS 无 Go / 无 bwrap**，Go 侧全部在 Linux 主机跑
`gofmt -l`、`go build ./...`、`go test -race ./...`；bwrap 测试用既有
`requireBwrap` / `ENNOTE_REQUIRE_BWRAP=1` 范式（`bwrap_linux_test.go:57-80`），
在要求 bwrap 的 job 里不得 skip。

### D1 闸门

| 闸门 | 断言 | 层级 | node01 实测 |
|------|------|------|------|
| **G1** | 沙箱内 `mv /workspace/.git /workspace/.git-old` **失败**（自绑定挡住掉包） | Linux bwrap | **PASS** `GIT_RENAME=DENIED` |
| **G2** | 沙箱内 `git add` + `git commit` **成功**（`index.lock` 仍可创建） | Linux bwrap | **PASS** `COMMIT=1` |
| **G3** | 上述命令输出**不含 `warning:`** | Linux bwrap | **首跑 FAIL → 改实现后 PASS** |
| **G4** | 沙箱内 `git config filter.evil.smudge '...'`、写 `.git/hooks/*`、写 `.git/info/attributes` 全部 **DENIED**；写工作树 `.gitattributes` **允许** | Linux bwrap | **PASS** 三项 DENIED / `TREE_ATTR=WROTE` |
| **G5** | **正向对照**（实施改写，理由见下）：宿主侧种下 smudge driver + 提交 `.gitattributes`，跑 `AddWorktree`，断言 driver **确实执行**（哨兵文件存在） | Linux bwrap | **PASS** |
| **G6** | 非 git 项目、`.git` 为文件（linked worktree / submodule）时**不加任何新绑定**，沙箱照常启动 | 单测 argv | **PASS** |

全部在 `ENNOTE_REQUIRE_BWRAP=1` 下跑，**无 skip**。

**G3 是唯一实测失败的一条**，失败输出与修正见 D1 要点 4：`/dev/null` 掩码让 git 两次
告警 `不能访问 '.git/info/attributes': 权限不够`，改为只读绑定整个 `.git/info` 目录后
通过。设计预言了这个风险并给了回退方案，实测证明预言成立——这正是把 Linux 行为写成
闸门而不是写成事实的价值。

G1 原是 D1 的成立前提与设计假设，**实测通过**，故 D1 的机制成立。若它当初失败，
候选方向是把宿主侧 git 也纳入同一套 narrowed bind（代价大，且 `worktree.go:17-22`
明确宿主侧操作在沙箱外运行，需重新论证），或改为宿主侧执行前的文件系统级 gitdir 校验；
现已无需选定。

**G5 实施改写（原期望是空测试）**：原写「沙箱内尝试种植（G4 已拒）→ 宿主侧跑
`AddWorktree`/`MergeBack` → 断言 driver 未执行」。但 G4 已证明种植被拒，config 里根本
没有 driver，此时断言「未执行」恒真——测的是 fixture 没种成功，不是防护生效。改为
**正向对照**：宿主侧直接种下 driver（模拟修复前的仓库状态），断言 `worktree add` 的
checkout **确实执行**它。这证明威胁路径真实存在，且 G4 的拒绝正是闭合它的那一环。
`TestHostSideCheckoutExecutesPlantedFilterDriver` 即此。merge driver 与 textconv 同族，
未各自建 fixture。

argv 单测（`bwrap_args_test.go`）已补 5 个，全部 PASS：默认路径的自绑定 + 三条只读叠加
（`config`、`hooks`、`info` **目录**）及其宿主源；缺失路径掩成 `/dev/null`（新增
`bindSource` 助手——`bindMode` 看不出源，无法区分「掩了」与「没绑、可新建」）；非 git
与 `.git` 为文件时不加绑定；只读模式不加可写 `.git` 绑定；worktree 路径不触发默认叠加
（该分支已自行收窄，`bwrap.go:134-203`）。既有「isolation off 无 git-dir 绑定」断言
（`bwrap_args_test.go:214-217`）只检查 `/objects`，与新增绑定不冲突，已复核。

### D2 测试

新增 `orchestrator_ready_test.go`（A10：该函数今天无直接单测），表驱动钉住
`selectLaneBatch` 的 writer lane：

| isolation | allowDisjointWriters | max | ready writers（scopes 两两 disjoint） | 期望 batch |
|-----------|----------------------|-----|----------------------------------------|-----------|
| worktree  | true                 | 4   | 3                                      | **1**     |
| worktree  | false                | 4   | 3                                      | 1         |
| ""        | true                 | 4   | 3                                      | 3         |
| ""        | false                | 4   | 3                                      | 1         |

**实施更正（本文原期望写错了）**：原写「isolation 开启时，即使 in-flight writer 的
scopes 与新节点 disjoint，也不得加入批次」。实读 `orchestrator_ready.go:125-130`
后不成立——`!disjoint` 分支**根本不查 in-flight**，它无条件收下第一个 ready writer。
独占性不由该函数保证，而由「批次恒 ≤1」+ 编排循环在下一轮派发前 `waitAndFoldAny`
排空（`orchestrator.go:502-509`）共同保证。所以测试钉的是**批次大小**，不是 isolation
下的 in-flight 阻断；后者是不存在的行为，断言它等于臆造。in-flight 交互只在 disjoint
路径上钉（overlap 阻断且 `found` 仍为 true、disjoint 放行）。reader lane 不受 isolation
影响，单独一个测试钉住。

回归：`validate_parallelism_test.go` 全绿（校验未改）；
`tests/e2e/graph-isolation.spec.ts` 三个用例全绿（只钉 mutation payload，不钉调度）；
`tests/unit/graph-parallelism.test.tsx` 的 hint 断言随 `t()` 自动跟随新文案。

前端：`npm run lint && npm run typecheck && npm test`。契约 description 改动后跑
`npm run generate:contract-samples` 与 `npm run check:contract-coverage` 确认棘轮未退。

## 5. 风险与权衡

- **D1 改变沙箱内 git 的可写面**，这是可观察的行为变化：`git config` 写入从成功变为
  失败。已配身份的仓库 commit 不受影响（config 仍可读），但**任何依赖写 `.git/config`
  的 agent 脚本都会受影响**——设置身份、`core.autocrlf`、`pull.rebase` 等。身份注入
  已决定不做，所以「仓库无身份 + 用 `git config` 设身份」的 agent 必须改用 `git -c`。
  这是有意的收紧，需在发布说明里讲清。
- **G1 已实测通过**：自绑定挡 rename 从设计假设变为事实（node01，`GIT_RENAME=DENIED`）。
- **`/dev/null` 掩码确实制造了 git 告警**——G3 首跑失败，证实了 alternates 的先例。
  已改为只读绑定整个 `.git/info` 目录（见 D1 要点 4）。连带代价：`.git/info/exclude`
  一并只读，agent 不能再写本地 exclude；那是宿主侧领地，判定可接受。
- **D2 让 `allowDisjointWriters` 在 isolation 下静默失效。** 选择覆盖而非报错，是为了
  保住 UI 往返与已发布 revision；代价是 YAML 作者可能以为两者叠加。文案与契约描述
  必须明说，这是本决策的主要沟通成本。
- **D2 不提升隔离强度**，只兑现独占承诺。worktree 仍如 confirm 文案所说「是调度与合并
  的隔离，不是安全边界」（`en.ts:35`）——安全边界由 D1 承担，两者职责不混。

## 6. 核对备注

- 用户原描述里「provision 失败即 task 失败」把两条路径混了：`(nil, nil)` 降级已实现
  （A7），error 是故意的 fail-closed（A8）。真正的洞是 A5/A6/A7/A9 的组合，本文按此修。
- `worktree.go:67-68` 的残留缺口描述**不完整**：漏了 `.git/info/attributes` 种植点与
  `diff.<n>.textconv`。D1 覆盖两者，实施时同步更正该注释。
- recovery plan `2026-12-21-meta-run-recovery-semantics.md` §7 把这两项记为「一并另设计」，
  §3 把 LiveSeq 记为另设计。本文即前两项的设计；第三项仍留在 §3 的范围外。
- **D2 的新测试文件首版不是 gofmt-clean**（表驱动字面量对齐 + 缺文件末尾换行），本机
  无 Go 无从发现，是 node01 的 `gofmt -l` 抓出来的。教训：本机 macOS 无 Go 时，「写完
  即提交」的 Go 文件必须在 Linux 过一遍 gofmt 才算完成，不能只靠读。
- **验证路径**：`origin` 是 `106:/Volumes/data/github/seqyuan/ennote`（非裸仓库、检出
  main、`receive.denyCurrentBranch` 未设置即默认 refuse、工作树有 200 个未提交条目），
  且本机当前网段（10.225.108.x）到 192.168.0.106 不通。改走 ssh 配置里的 `node01`
  （IPv6，同一台机器同一仓库，只读探测确认 HEAD 正是基点 `1e1f58f`）：本地
  `git bundle` → scp → 在 `/tmp` 独立克隆（`--no-hardlinks`）里 fetch + checkout 验证。
  **源仓库工作树全程未被触碰**，那 200 个条目原样保留。发布仍待定：直推 main 会被
  refuse，需要仓库所有者决定怎么处理其工作树与推送策略。