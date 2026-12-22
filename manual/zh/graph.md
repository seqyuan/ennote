# Graph 编排

一次对话能解决的任务，靠聊天就行。多步骤、有依赖、要重跑的长任务，用 Graph 表达成一张
**Task 图**：谁是上游、谁能并行、预算多少、什么条件下算做完。磁盘上的唯一作者格式是
`agents/graphs/<id>/graph.yaml`，内容即 `FlowDefinition`。

Graph 是可恢复的：中途崩溃、机器重启、你手动取消，都不会让已经从图里消失的工作白做。

## 它由什么组成

```
FlowDefinition（声明式 Task DAG）
   ↓ 发布
AgentFlowVersion（不可变 revision，冻结 hero/skill/模型/权限）
   ↓ 在 Project 上启用 + 发起
Anchor Run（元 Run：只做编排，自己从不调用 Provider）
   ↓ 每个 Task 一个
子 Run（干活的那一层，有自己的预算、审批与输出契约）
```

几个由此推出的结论：

- **编排与执行分离**：元 Run 只做状态机，不做模型调用，所以它能被单独测试、也容易推理
- **每个 Task 都是独立子 Run**：审批、预算、失败、取消都按子 Run 记录，出问题定位到具体 Task
- **版本不可变**：一条 Run 用的是哪版定义、哪版 Hero、什么模型和权限，事后都能查

## 定义一个 Graph

```yaml
schemaVersion: 1
id: qc-review
description: 对一批样本做质控并汇总
budget:
  max_total_tokens: 400000         # 必填；发布时缺失会被拒绝

inputs:
  samples: { type: path, required: true }
outputs:
  report: { type: artifact }

tasks:
  inspect:
    hero: explorer@3               # Hero 引用带版本
    skills: [bio-workspace]
    goal: 读取 {{samples}}，列出样本与质控指标
    depends: []

  stats:
    hero: analyst@2
    goal: 计算每个样本的 QC 指标
    depends: [inspect]

  gate:                            # check 任务：确定性命令
    type: check
    command: "python -m qc --fail-on low-quality"
    depends: [stats]

  report:
    hero: writer@1
    goal: 汇总成报告
    depends: [stats]               # 与 gate 同层，可并行
    next:
      pass: done
      fail: retry

  retry:
    hero: analyst@2
    goal: 修复低质量样本后重算
    depends: [gate]

  done:
    type: terminal
    terminal: { status: success, output: report }
```

### 输出端口由谁产出

`outputs` 声明的是**端口**，不是任务。每个端口必须能确定一个产出它的任务，发布时就校验：

| 写法 | 含义 |
|---|---|
| `outputs: {report: {type: artifact, from: writer}}` | 显式指定 `writer` 的产出填入 `report` |
| `outputs: {report: {type: artifact}}` + 存在名为 `report` 的任务 | 端口名即任务名，无需 `from` |
| 终点任务只依赖一个任务 | 那个唯一的依赖就是产出者（无歧义） |
| 终点任务有多个依赖、又没声明 | **发布被拒**：不再替你猜第一个 |

只有 hero 任务能产出端口——check 任务提交的是裁决，终点任务不跑子 Run，两者都没有产出。
把端口指向它们会在发布时被拒，而不是等 flow 跑完才失败。

**分支流**：同一个端口在不同分支由不同任务产出，所以在**终点**上声明：

```yaml
tasks:
  acceptPass:
    terminal: { status: success, output: report, from: passWork }
    depends: [passWork]
  acceptFail:
    terminal: { status: success, output: report, from: failWork }
    depends: [failWork]
```

**未产出就省略**：`optional` 任务失败后 flow 仍可完成，此时它的端口**缺席**——
不会拿别的任务的产出顶替。缺席是诚实的，顶替不是。

### 任务字段

| 字段 | 作用 |
|---|---|
| `hero` | `hero@version`，发布时解析真实定义；解析不到直接拒绝发布 |
| `skills` | 该 Task 可用的技能 |
| `goal` | 交给子 Run 的目标描述 |
| `depends` | 上游任务；决定就绪顺序 |
| `type` | `hero`（默认，生成子 Run）/ `check`（确定性命令闸门）/ 配合 `terminal` 的终点 |
| `command` | 仅 `check`：要执行的命令，走与工具调用相同的策略闸门与审批 |
| `fanOut` | 只读并行展开，`min`/`max` 控制实例数，输出按序聚合 |
| `budget` | 覆盖该 Task 的 token 上限 |
| `next` | 仅 `check`：按 verdict 跳转（`pass`/`fail` → 任务名）；与 `route` 共享同一分支基底 |
| `route` | 仅 hero：对结构化输出的声明式谓词边（首匹配胜出 + fallback），见下文 |
| `terminal` | 终点任务，不生成子 Run，直接以 `success` 收尾 |
| `writes` | 声明本 Task 会写哪些工作区路径（glob）。**只影响调度**，见下文 |

### 按列表展开（fan_out）

`fan_out` 把一个 Task 展开成并行实例。写了 `over` 时，实例数就是某个冻结列表输入的长度，
而不是把 `min`/`max` 夹到这个长度上：

```yaml
inputs:
  samples: {type: list, items: string}
tasks:
  scan:
    hero: reader@1
    goal: "scan {item}"
    fan_out: {min: 0, max: 8, over: samples}
```

- `over` 必须指向一个 `list` 输入。实例数取列表长度；长度落在 `[min, max]` 之外会让该节点失败
  （`fan_out_count_out_of_range`），而不是截断或补齐。
- `min: 0` 配上空列表或缺省输入，会以零实例、空聚合完成，下游照常运行。`min: 0` 只有配合 `over` 才有意义。
- `{item}` 按列表顺序把每个实例绑定到它自己的元素。节点记录的是未展开的模板，每个实例解析后的目标
  落在它自己的子 Run 上，聚合保持列表顺序。`{item}` 只能用在带 `over` 的 `fan_out` 任务上。

对象元素带一份发布期字段契约。声明 `items: object` 加 `item_fields`（每个字段都是标量），
再按实例绑定 `{item.field}`：

```yaml
inputs:
  samples:
    type: list
    items: object
    item_fields: {path: {type: string}, size: {type: int}}
tasks:
  scan:
    hero: reader@1
    goal: "scan {item.path} ({item.size} bytes)"
    fan_out: {min: 0, max: 8, over: samples}
```

声明的字段是下限不是上限：每个元素必须带上这些字段且类型匹配，多余字段允许存在。`{item.field}`
在发布时校验——首段未声明会失败（`fan_out_item_field_unknown`）；更深的路径和数字下标仍走运行时解析。
标量列表依旧绑定裸 `{item}`；对象元素不写 `item_fields` 会拒绝发布（`item_fields_required`）。

### 分支：check 门与条件边

Graph 有两种分支方式，二者跑在**同一分支基底**上：

- **check 门**（`type: check` + `command` + `next`）：确定性命令走与工具调用相同的策略闸门与审批。
  其 verdict 选中 `next.pass` 或 `next.fail`；被拒绝或执行失败的门以 `failed` 结算，**不选**任何分支。
- **条件边**（hero 任务上的 `route`）：对 producer 结构化输出的纯数据求值——
  `op ∈ {eq, neq, contains, regex, gt, lt}`，首匹配条目胜出，无 `when` 的条目是 fallback（恰好一个）。
  不执行任何代码；regex 走 RE2，模式上限 512 字节。没有 `status` 操作数：按完成状态分支是 check 门的职责。

共享基底意味着两者在关键处行为一致：gate/router 未完成时所有目标 inactive；选中的目标运行，其余目标
**及其下游**被级联 skip；被分支分开的两个终端在发布期互斥。差别只在于分支如何选出——check 靠命令 verdict，
route 靠谓词。`next` 只对 check 任务有意义，`route` 只对 hero 任务有意义（发布拒绝 check/terminal 上的 `route`）。

### 收敛与并行

```yaml
convergence:
  - { from: retry, to: stats, max_rounds: 3 }   # 回边 + 轮数上限

parallelism:
  max: 6                     # 就绪任务并行上限，默认 10，发布时上限 16
  allow_disjoint_writers: true
  isolation: worktree        # 可选开启：每任务独立 git worktree（仅 git 工作区 + bwrap），见下文
```

收敛轮数超过 `max_rounds`，整个 Graph 以 `convergence_exceeded` 终结 —— 不会无限重试。

!!! warning "`writes` 只影响调度，不是沙箱边界"
    `writes` 声明用来判断两个写任务能不能并行（`allow_disjoint_writers` 打开时要求两两不重叠），
    并记录合并预期。**它不构成文件隔离**。不要用 `writes` 声明来替代权限控制。

    不写 `writes` 的任务按"整个工作区"处理，独占一个 lane。

!!! warning "worktree 隔离会写入你的 git 历史（需显式开启）"
    `parallelism.isolation: worktree` 需显式开启。开启后，每个写任务在自己的 git worktree 里、
    在分支 `ennote/<run>/<task>/task` 上执行；任务成功时 Ennote 会**把该分支合并进你 canonical
    工作区的当前 HEAD** —— 即在你的仓库里产生真实 commit。它只对处于 `bwrap` 沙箱下的 git 工作区
    生效。写任务仍然逐个执行（单一独占写 lane），因此每次合并都落在上一个写任务的产出之上。

    开启即意味着你接受以下残余风险：

    - worktree 与 canonical 共享 `.git/objects` 存储，而该存储仍可写。隔离只是调度与合并上的便利，
      **不是安全意义上的 confinement**；`writes` glob 不会在运行时被强制校验。
    - 非 git 工作区、`none` 沙箱、或不开启隔离时，回退到今天的独占 canonical lane ——
      **没有** worktree、也**没有**隔离。Ennote 不会假装提供了隔离。

## 状态

| 层 | 状态 |
|---|---|
| Flow（元 Run） | `pending` → `running` → `completed` / `failed` / `cancelled` / `convergence_exceeded` / `budget_exceeded` |
| Task（节点） | `pending` → `running` → `completed` / `failed` / `blocked` / `cancelled` / `interrupted` |

Task 是 checkpoint：每个节点完成时写入，所以恢复时不需要重跑已完成的节点。

## 预算

- **Graph 级 `max_total_tokens` 必填**，发布时缺失直接拒绝
- Task 级 `budget.tokens` 可以收紧单个任务的额度；不写则用该 Hero 的 `budgetCeiling.maxTotalTokens`
- 累计超过 Graph 预算，以 `budget_exceeded` 终结，并停掉未完成的任务
- **这是事后检查，不是派发前的闸门**：预算在一个 Task 结算后才比较，所以一个并行批次在飞期间
  可能超出总额。每个子 Run 的每次模型调用仍被它自己的 ceiling 事前硬拦，超支幅度受在飞数量约束
- **发布预检会给一条最坏情况提示**（不阻止发布）：把每个 Task 的 ceiling × (1+`retry.max`)
  × `fan_out` 上界 × 收敛轮数上界加总，超过 `max_total_tokens` 就提示。这是悲观上界，
  实际很少跑到；它抓的是「声明的总额小于它授权的各 ceiling 之和」这种配置错误
- 预算按 run 计：fork（从终态 run 的 checkpoint 重放出的新 run）只计自己花费，不继承父 run 已用量。
  Inspector 把复制祖先的花费单独标为「继承用量」展示；若父 run 已不可读，继承用量显示为「不可得」，而非 0。

## 在界面里创建与维护

设置 → Graph 面板的「创建图谱」给三个起点：

| 起点 | 得到什么 |
|---|---|
| 让构建器生成 | 先建一张空图，再由构建器在编辑器里按你的描述起草 Task |
| 从空白创建 | 一张由你自行填写的空图谱 |
| 从模板创建 | 模板的 Task DAG 直接落进草稿，每个 Task 带自己的局部英雄 |

内置两个模板：**质控审查**（检查样本 → 并行统计与审计 → 汇总报告）与**调研简报**
（收集资料 → 综合发现 → 撰写简报）。展开模板详情能看到它将创建的 Task、依赖关系和默认预算，
再决定是否使用。模板与构建器都要求先有可用模型。

构建器的提案卡会列出它提议的英雄、goal 与依赖，goal 和依赖可以改。改动的生效顺序是：
先让 Worker 合并提案，再以**合并后的完整 Task** 为基底套用你的修改——所以编辑不会丢掉
合并保留下来的字段。Apply 之后你在编辑器里的手改，构建器下一轮天然看得到（它每轮重新读盘）。

### 发布预检

编辑器头部常显一份发布裁决：「可发布」，或「发布前需解决：」后跟具体的 `code：message`。
它跑的是与 publish 完全相同的校验（`GET /v1/graphs/{graphID}/publish-check`），但**只是报告，
不门禁**——Publish 按钮不会被它禁用。草稿稳定后 500ms 触发一次，不是每次按键都查。

### 归档与删除

- **归档**把图谱移进 `.archive` 目录。该目录名以点开头，图谱 id 的合法字符集不接受点号，
  所以列表、解析和修订读取都到不了它——归档后的图谱对新 Run 和 binding 解析天然不可达。
- **恢复**把它移回当前列表。
- **永久删除**只能对**已归档**的图谱执行；未归档就删会返回 `graph_not_archived`。
  删除不可撤销：图谱目录及所有已发布修订一并移除。
- 仍被某个 Project 的 binding 引用时删除被拒（`graph_delete_blocked`），错误信息会列出这些 Project。
- 已启动的 Run 保留其冻结定义，所以归档或删除都不会让正在跑或已跑完的 Run 失去可追溯性。

## 发布与启用

Graph 定义只是草稿，运行前必须走完两步：

```bash
# 1. 发布成不可变 revision（会跑真实校验）
POST /v1/graphs/{graphID}/publish

# 2. 在 Project 上启用（显式绑定，不会自动发生）
PUT /v1/projects/{projectID}/graph-bindings/{graphID}
```

发布时的校验是"失败即拒绝"，包括：`hero@version` 能否解析、Skill 是否存在、`check`/`fanOut`/
`terminal`/`next` 的结构是否自洽、并行上限、回边是否成环且有上限。

从 Agent Pack 装进来的 Graph 同样是**草稿**：安装器永远不会自动发布、也不会自动启用。

## 运行与恢复

- 在 `/graphs` 页面启动，或在 Session 里由模型请求
- 元 Run 会出现在 Session 里，点开能看到每个 Task 的状态与产出
- 后台运行不阻塞你的输入框

恢复语义：

- 进程重启后，服务会扫描该 Session 里所有非终态 Graph Run 并恢复（`RecoverSession`）
- 恢复只续跑未完成节点，已完成的 checkpoint 不重放
- 取消只写一个 `cancel_requested` 标志，由编排器在节点边界收敛，避免把正在执行的子 Run 撕开
- fork 请求可携带 `Idempotency-Key` 头：用同一个 key 重试会返回原来的 fork，不会重复创建；
  同一个 key 换 `fromTask` 会被拒绝。不带这个头时，并发 fork 相互独立

### 断供之后：充值走 resume，换模型走 fork（只保留身份未变的工作）

Provider 因为限流、超时、认证或凭据不可用而失败时，那不是对任务产出的裁决，所以节点被
**hold**（保持 pending 但到 `resume_at` 才可派发），带退避重试，且**不消耗产品 retry 预算**。
`auth_required` 会发一条可操作的 Attention。

hold 有上限，默认 **8 次或 30 分钟**，先到者让任务以 `infra_hold_exhausted` 失败。
这个默认值适合有人看着的会话；无人值守的图（过夜跑、等充值）可以自己声明：

```yaml
infra_hold:
  max_count: 20                  # 0 或不写 = 默认 8，上限 64
  max_wall_clock_minutes: 480    # 0 或不写 = 默认 30，上限 10080（7 天）
```

**充值后**：即使 hold 已耗尽、flow 已失败，`resume` 仍然可用——它接受 failed 状态，
已完成的 checkpoint 不重放，只续跑未完成节点。

**换模型后：可以部分续跑，不是无损。** resume 不重新解析配置，所以换模型要走 fork：
改 Hero 的模型 → 发布新 Hero revision → 发布新 Graph revision，然后 fork 到那个 revision。

```bash
# 先看会保留什么、会重跑什么（只读，不创建 run、不花钱）
GET /v1/sessions/{sessionID}/graph-runs/{runID}/fork-preview?fromTask=report&toRevision=v000002

# 确认后再 fork
POST /v1/sessions/{sessionID}/graph-runs/{runID}/fork
{"fromTask": "report", "toRevision": "v000002"}
```

**携带规则是「执行身份未变」**：Hero revision、冻结的 Hero 定义（**含模型绑定**）、
钉住的 Skill 内容、解析后的 goal、预算、验收条款、调度类别、fan_out 实例数——
全部相等才携带该 checkpoint，任一不等就重跑。

所以**换模型会重跑用到那个 Hero 的所有 Task**。若整张图共用一个 Hero，换模型后
什么都保留不了。这是「部分续跑」，不是「换模型无损」——预览会明确告诉你哪些重跑、为什么。

判不了相等就重跑：重跑只花 token，携带错误的溯源无法挽回。

vars/inputs 仍然不接受覆盖：祖先的 goal 已按冻结输入解析，改它同时继承其完成状态
会破坏 fork 要保全的审计链。目标任务集为准（可增删 Task），按 handle 匹配。
同一个 `Idempotency-Key` 绑定 (源 run, fromTask, 目标 revision)，换目标复用同 key 会被拒。

## 读一次运行

| 看什么 | 在哪 |
|---|---|
| 哪些 Task 已完成 / 在跑 / 阻塞 | 右侧[运行监控](monitoring.md)：Graph 运行列表 + Run Inspector |
| 某个 Task 为什么失败 | 打开对应子 Run：事件流、工具调用、审批记录 |
| 花了多少 token | Graph 累计 + 每个子 Run 的用量 |
| 检查闸门为什么没过 | check 任务的结果与它的审批记录 |

## 常见失败

| 现象 | 原因 |
|---|---|
| 发布失败：`hero@version` 解析不到 | Hero 未发布，或版本号写错 |
| 运行按钮点了没反应 | Graph 有 draft 为未发布 revision，或 Project 没建 GraphBinding |
| 一直 `pending` | 依赖成环，或依赖的 Task 失败后没有 `next` 兜底 |
| `convergence_exceeded` | 回边轮数超限，检查 `max_rounds` 与修复任务是否真的在改输入 |
| `budget_exceeded` | Graph 预算太小，或某个 Task 的 `fanOut` 展开过多 |
| 两个写任务没有并行 | 没开 `allow_disjoint_writers`，或 `writes` 有重叠 |
