# Host 自主委派与公共 Skill 可见性：可委派目录、临时 Hero、子 Run 的 Skill 目录（2026-12-22）

> 状态：**已实施（2026-12-23）。** D1–D7 落地（D3 的 suggest chip 按裁决留 P2）。实施记录见 §8。
> 日期：2026-12-22。
> 关联：`docs/plans/2026-12-22-hero-runtime-truth-and-authoring.md`（词表收缩 / 预发布断代 / kill switch）。
> 触发：用户提出两点——
> (1) 主 Agent 也应具备 subagent 能力：根据任务**自主创建临时 role 并执行**、**自主决定 @ 谁**、**调用多份某个 hero**；
> (2) Hero 除了绑定 skill，应当也能**调用公共 skill**。
> 锚点：所有 `path:line` 均在 2026-12-22 工作树（HEAD `4e00f93`）实读核实。

## 0. 决策摘要

| # | 决策 | 一句话 |
|---|------|-------|
| D1 | 给 Host 一份**冻结的可委派 Hero 目录**（`<delegatable_heroes>`） | 现状既无目录也无列表工具：Host 只能用用户口头提到的 handle，"自主选择 hero"无从谈起 |
| D2 | **临时 Hero（inline）**：`delegate_tasks` 的 task 可带 `inline: {prompt, model?, allowedTools?, write?}` 替代 `hero` | 复用 delegation item 的冻结 meta；不建对象、不进 catalog、不可 `@`、不 publish；authority 跟随父 Run（可显式申请写） |
| D3 | **不做 Host 驱动的公开 `@hero`** | 公开 Speaker 是用户对一次公开 Run 的授权；Host 的自主性走 private child，不改变 transcript 归属语义（suggest chip 本轮不做，P2） |
| D4 | **同 hero 多份**已支持；只补目录摘要与测试 | `tasks` 可重复 handle；`strategy` 按数量派生；受 `allowedStrategies` / 调用数 / 并发上限约束；mutation 仍单通道 |
| D5 | 子 Run 获得**只读公共 skill 目录**与 `<available_skills>` | 目前 child 无 `/skills` 挂载、无 catalog，只有 preload + task skill；与 direct `@hero` 行为不一致 |
| D6 | 让 `available` 有语义；project skill 改名 `<workspace>/.ennote/skills` 且（信任后）进 catalog | `available` 目前是哑字段；项目 skill 只在设置面板可见、运行期不列；`.pi` 是 pi 生态的名字，不是本产品命名空间 |
| D7 | 删除 `graphrun.inlineHero/inlineHandle/inlineBaseTools/inlineTaskPrompt` 死代码 | 已被 `hero_required` 取代；D2 的临时 Hero 是另一件事，别复用这个名字 |

---

## 1. 现状与证据

### 1.1 Host 不知道有哪些 hero 可委派

| # | 症状 | 证据 |
|---|------|------|
| A1 | `delegate_tasks` 的每一项**必填** `hero` handle | `internal/tools/delegate_tasks.go:48-49`（模型可见 schema 的 `required:["name","hero","goal","budget"]`） |
| A2 | Host 的 system prompt 里没有任何 hero 列表 | 层序只有 base / hero envelope / project context / skills catalog / preload / selected / task：`cmd/ennoworker/execute_phases.go:179-196`；`internal/agent/system_prompt.go:20-66` |
| A3 | 全仓没有列出 hero 的工具 | 内置工具清单：`internal/tools/*.go` 的 `Name:`（`read/ls/grep/find/write/edit/exec/bash/web_fetch/git_readonly/publish_artifact/todo/create_skill/search_compacted_history/delegate_tasks/ask_user/submit_result`），无 hero 查询 |
| A4 | 设计 v4 承诺的 `DelegationCatalogSnapshot` 不存在 | 全仓 grep `DelegationCatalog` 0 命中；v4 §6.2 写"运行中的 Host 只能使用其 DelegationCatalogSnapshot 冻结的 exact policy/version" |

**后果**：Host 只能委派它在对话里"听说过"的 handle——实际上由用户代决，"自主选择 hero"不成立。

### 1.2 没有"临时 role"

- 没有创建 Hero 的工具（有 `create_skill`，没有 `create_hero`：`internal/tools/create_skill.go:43`）。
- Hero Builder 是**用户**的对话式创建，最后必须由作者在表单按 Create（`docs/plans/2026-12-20-hero-conversational-creation-design.md` D4：没有 apply-that-creates）。
- `internal/graphrun/service.go:285-322` 有 `inlineTaskPrompt` / `inlineBaseTools` / `inlineHandle` / `inlineHero` 四个符号，**无任何调用者**（grep 只命中定义）；发布校验要求 task 必须有 hero（`internal/agentflow/validate.go:193` `hero_required`）→ 死代码。
- `store.DelegationHeroMeta.ObjectID` 注释已声明 `"inline:<taskID>"` 命名空间（`internal/store/delegation_hero_meta.go:15-18`），但没有代码产生它。

### 1.3 同 hero 多份 / 并行：已经支持，只是没说清

| # | 事实 | 证据 |
|---|------|------|
| B1 | `tasks` 1..16 项，每项独立 `hero`；表上**没有** hero 唯一约束 | `delegate_tasks.go:48-49`；`sessionmigrations/0001_session.sql:213-230`（只有 `UNIQUE(group_id,ordinal)` 与 `UNIQUE(child_run_id)`） |
| B2 | strategy 由批次大小派生：1 → single，>1 → parallel | `cmd/ennoworker/delegation_execute.go:569-573` |
| B3 | 闸门：`allowedStrategies`、`MaxInvocationsPerParentRun`、`MaxConcurrentInstances` | `internal/store/delegation.go:540-575` |
| B4 | mutation hero 仅 `single`；background 禁止 mutation | `delegation.go:522-530` |
| B5 | 默认 hero 文档允许 `["single","parallel"]` | `components/settings/hero-model.ts:90`；`hero-templates.ts` 不覆盖 |

### 1.4 子 Run 看不到公共 skill（direct 与 delegated 两条路径不一致）

| # | 路径 | 行为 | 证据 |
|---|------|------|------|
| C1 | direct `@hero` / Host run | `read` 允许时构建**完整** catalog（user + builtin），materialize 快照并挂 `/skills` | `execute_phases.go:116-170`；`internal/workspace/bwrap.go:213-218` |
| C2 | delegated child | `workspace.NewManager(managerRoot, ioDir, "", …)`——`skillsDir` 为空，**无 `/skills` 挂载** | `delegation_execute.go:100` |
| C3 | delegated child 的 prompt | 明确 "no Skill catalog"：只拼 platform envelope + hero 定义 + hero preload + task skill | `delegation_execute.go:717-741` |
| C4 | child 的 prompt composition | 记录 **空** catalog 状态（"there is no catalog decision to record"） | `delegation_execute.go:163-166` |
| C5 | `available` 模式 | 无读者：只校验、不注入、不 pin、不参与过滤 | `internal/heroesource/parse.go:285`；`internal/store/run_config_files.go:104-139` |
| C6 | project-scope skill | 存在 `<workspace>/.pi/skills`（`npx skills … --agent pi` 的落点），只枚举给管理列表；运行期 catalog 的 sources 只有 user + builtin。`.pi` 是别的产品的命名空间，按 D6 改名 `<workspace>/.ennote/skills` | `internal/skillsmgmt/service.go:140,143-152`；`internal/skillsmgmt/exec.go:202-217`；`execute_phases.go:124-130` |

**结论**：同一个 Hero，`@hero` 直接跑能看到并读取所有公共 skill；被 Host 委派跑时**只能**看到 Hero 自己 preload 的 + task 里点名的。用户的直觉正确，这是两条路径的行为分叉，而不是产品决定。

---

## 2. 方案

### D1 — 冻结的可委派 Hero 目录

**构建时机**：Run 启动冻结阶段（与 prompt 组合同一步）。**只注入 Host run**（child 处于 depth 1，被 `store/delegation.go:227-228` 的 depth 闸门禁止再委派，不需要目录）。

**内容**：所有可解析的 global hero（flow run 额外含 flow-local），过滤掉：

- `delegation.admission == deny`；
- kill switch 关闭（见 `2026-12-22-hero-runtime-truth-and-authoring.md` D1）——不列，而不是列了再被拒；
- `contextPolicy.allowedModes` 不含 `task_only`（否则委派必然被拒，`validateFrozenDelegationHeroTx` 会拦）。

每行写 Host 决策需要的全部事实（不写 prompt、不写工具全表）：

```text
<delegatable_heroes>
- hero `code-reviewer`: Independent security and authorization review.
  authority=read_only admission=auto_within_budget parallel=yes
  invocations=2 concurrency=1 budget={models:4,tools:8,tokens:20000,wall:120s}
- hero `implementer`: ... admission=approval_required parallel=no ...
</delegatable_heroes>
```

- 按 handle 排序（确定性），上限 50 条 / 16 KiB；截断必须显式写「还有 N 个未列出」，禁止静默丢。
- 作为独立 `PromptSection`：新增 `Kind: PromptSectionHeroCatalog`（枚举在 `internal/domain/run.go:473-481`，现有 `PromptSectionSkillsCatalog` 是直接先例），`Source: "heroes:catalog"`；随 `FreezeSystemPromptComposition` 记录，resume 用冻结 prompt 不重建。
- `delegate_tasks` 工具描述补一句：可委派的 Hero 及上限见 `<delegatable_heroes>`。

**验收**：目录内容随 hero 发布 / kill switch 改变；同一 Run resume 后 prompt 字节不变；被 kill switch 关掉的 hero 不在目录里。

### D2 — 临时 Hero（inline）

`delegate_tasks` 的 task 项支持 `hero` **或** `inline` 二选一：

```json
{
  "name": "review-auth",
  "inline": {
    "prompt": "You are a security reviewer. Inspect the diff and report evidence-backed findings.",
    "model": "deepseek/deepseek-v4-flash",
    "allowedTools": ["read", "grep", "find"],
    "write": false
  },
  "goal": "Review the auth change in the working tree.",
  "budget": { "maxModelCalls": 4, "maxToolCalls": 8, "maxTotalTokens": 20000, "maxOutputTokens": 4000, "maxWallTimeMs": 120000 }
}
```

`model` / `allowedTools` / `write` 可省略（继承父 Run 的 model、默认只读工具集、`write` 默认
`false`）。`write: true` 是 R2「显式申请写」的开关（评审补充：初稿 schema 漏了该字段，
导致已裁决的「显式申请」无从表达，见 §7）。

**服务端规则**（全部 Worker 校验，不靠 prompt 约束——fail closed）：

| # | 规则 | 理由 |
|---|------|------|
| R1 | `hero` 与 `inline` 互斥；都缺 → 拒绝 | 两条定义来源不能叠加 |
| R2 | 合成 `HeroDefinition`：`SchemaVersion:1`；`HeroPrompt=inline.prompt`（1..4096 字节）；`ModelBinding` 固定为 `inline.model`（经 `Models.ResolvePortableRef` 校验为 active）或父 Run 的 model profile；**`Authority` 跟随父 Run（2026-12-22 已决）**：默认 `read_only`，只有 `inline.write == true` **且**父 Run 冻结配置允许改文件（discuss 恒只读；ask 仍需逐次工具审批）才给 `write_workspace`；mutation inline 复用既有规则——只能单份（含 mutation inline 的批次必须恰好 1 项）、禁后台；`PermissionCeiling` = 父 Run 冻结的 permission mode；`AllowedTools` = `inline.allowedTools`（缺省 `read,ls,grep,find`）∩ 父 Run 有效工具集，空集拒绝 | Host 能给临时 Hero 的权限不超过自己；父 Run 本来就能写时，禁止临时 Hero 写只是逼它换个做法 |
| R3 | `Skills: []`；task `skills` 仍可加，逐 id 校验存在并 **pin digest** | 与 D5 的 pin 一致性 |
| R4 | `ContextPolicy` 仅 `task_only`；`DelegationPolicy: admission=auto_within_budget, allowedCallerKinds=["host"], allowedStrategies=["single","parallel"], MaxInvocationsPerParentRun=1, MaxConcurrentInstances=1, BudgetCeiling=inline 常量`（如 models 6 / tools 16 / tokens 60000 / output 8000 / wall 300s）；`OutputContract: text-v1`；`MaxLoopIterations: 8`；无 `ReportContract` | 一次性；再委派由既有 depth 闸门结构性禁止（评审更正，见下） |
| R5 | 冻结身份：`ObjectID = "inline:" + parentRunID + ":" + <taskKey>`，`VersionID = ObjectID + "@1"`，`ConfigDigest = sha256(canonical definition)`（`NewDelegationHeroMeta` 已有重算校验，`store/delegation_hero_meta.go:36`）写入 `delegation_items.hero_meta_json`。`<taskKey>` 用**批次内 ordinal**（`delegation_items.ordinal`，已有 `UNIQUE(group_id, ordinal)`），不用 task 名（见 §7 复核补记） | 复用现成冻结 meta；调用数/并发计数按 `hero_version_id` 的前缀（`instr(...,'@')` 之前，`delegation.go:540-575`）统计，ordinal 唯一且不含 `@`，每个 inline task 天生是独立对象 |
| R6 | 准入/预算/审批走既有链路：`delegate_tasks` 的 RiskDelegation（ask 模式需批准、auto 模式放行）+ root/parent budget 级联 + `validateFrozenDelegationHeroTx` | 不新增审批类型、不新增事件通道（单一同步底座） |
| R7 | **审批预览**必须显示 `inline.prompt` 摘要（前若干行可展开）、model、allowedTools、budget | 这是用户唯一一次看到 Host 准备造什么角色 |
| R8 | 不可见性：不进 Hero catalog、不可 `@`、不能被其他 Run 复用；transcript 的 task 卡标注「临时 Hero（Host 在本 Run 写）」 | 不污染长效对象 |
| R9 | 完成卡加「另存为 Hero 草稿」→ 打开 Heroes 编辑器未保存草稿（复用 `seedDraftFromProposal` 的形状，仍要作者按 Create，`components/settings/hero-builder-model.ts:52-80`） | 临时 → 正式的升级是用户动作，不是自动发布 |

**评审更正（R4×R6 矛盾，见 §7）**：初稿给 inline 设 `admission=deny` 以防孙代委派，但 R6
复用 `validateFrozenDelegationHeroTx`，而它对 `deny` **在创建 item 时即拒绝**
（`store/delegation.go:506-507`）——按初稿实施，inline child 出生即被拒。防孙代不需要
admission 表达：`store/delegation.go:227-228` 已强制 `parentDepth != 0 → 拒绝`
（depth-one only），inline child 处于 depth 1，天然不能再委派。故 admission 取
`auto_within_budget`（ask 模式仍由 RiskDelegation 审批把关）；验证矩阵中「inline 子 Run
再调 delegate_tasks 失败」的归因改为 depth 闸门。

**task 名唯一性（评审补充）**：现状重名仅在声明 `depends` 时被拒
（`store/delegation.go:390-401`）。inline 的 ObjectID 含 taskName，两个同名 inline task
（无 depends）会共享 ObjectID，第二个被 `MaxInvocationsPerParentRun=1` 以误导性的
「invocation limit」错误拒绝。新规则：**批次内 task 名一律唯一**（收紧现有规则，pre-GA
无兼容负担），创建时即报重名错误，不依赖调用数闸门兜底。

**为什么这仍在 L1（不是 L2）**：模型写的是 **prompt**，它落在层序第 3 层（Role instructions）；
平台 envelope / speaker manifest / 工具表 / 审批 / workspace root 由平台持有
（`internal/agent/system_prompt.go:41-66`），authority、ceiling、工具、预算全部由 Worker 从父 Run
派生并封顶。资产是声明式产物，不是用户代码；没有新的代码注入点。

**代价/风险**：Host 可以给子 Run 写任意指令文本——但它能给的执行面（工具 ⊆ 父 Run 冻结工具集、
权限天花板 = 父 Run 模式、固定预算、无委派、无 artifacts、mutation 只能单份且禁后台）是被 Worker
封死的；写权限只在父 Run 本来就有时才出现（auto 模式父本就能写，ask 模式仍逐次审批），
只要保留 R2/R4/R7，这是一个可审计、不扩大父 Run 权限的便利能力。

### D3 — 不做 Host 驱动的公开 `@hero`

- `@hero` 是 typed target = 用户对这一条 public Run 的显式授权（v4 决策 28）；`deny` 只表达 Host
  不得自主创建 private child，不表达"可替用户公开点名"。
- Host 的自主已经通过 private child + 折叠结果卡可见；若允许 Host 造公开 Speaker，transcript 的
  attribution（"这句话是 REVIEWER 说的，不是 HOST 说的"）不再由用户担保，审计性反而下降。
- 轻量替代（**已决：本轮不做，P2**）：Host 可输出结构化 `suggest_speaker: {handle, reason}`，UI 渲染成可点
  chip，用户点击才成为一次 Direct `@hero`。把"自主决定"变成"建议 + 用户授权"。
  暂不做的理由：要新增工具/输出约定 + UI 组件 + 双语 + 测试，且模型有滥用风险（每条回答都放按钮）；
  D1（目录）+ D2（临时 Hero）才是真正解决"自主找谁、自己造谁"的两项。

### D4 — 同 hero 多份：补语义，不改调度

已在 §1.3 证明可行。本计划只做三件小事：

1. `delegatable_heroes` 目录行里输出 `parallel=yes|no`、`invocations`、`concurrency`（Host 才知道能不能开多份）。
2. 两条集成测试：同一 handle 两份、read_only hero → 并行创建成功；同一 handle 两份、mutation hero → 被拒（错误沿用 `store/delegation.go:522-525` 的拒绝理由）。
3. README / manual 写明「同一 Hero 可在一次 `delegate_tasks` 中重复出现，受 hero 的调用数与并发上限约束；mutation Hero 只能单份」。

### D5 — 子 Run 的公共 skill 可见性（推荐方案 A：与 direct 一致）

1. **挂载**：给 child 的 workspace manager 传共享 catalog 快照目录（现在传 `""`，`delegation_execute.go:100`）。
   快照必须与父 Run 是同一份：`MaterializeCatalog` 的结果已按 `sha256-<digest>` 持久化在
   `sessionPath/snapshots/skills/`（`execute_phases.go:141-152`），child 直接复用该目录；没有则按同一逻辑建。
   **SandboxNone 分支（评审补充）**：none 模式下父 Run 不 promote 快照到
   `sessionPath/snapshots/skills`（`execute_phases.go:147` 有 `!= SandboxNone` 门），且
   TemplateVars 用绝对宿主路径（`:136-139`）。child 找不到 promoted 快照时按同一逻辑重建
   并使用 none 模式的 TemplateVars，不得假设 promoted 目录恒存在。
2. **prompt**：child 增加 `<available_skills>` 块（`skills.BuildCatalogPrompt(catalog, 16*1024)`，
   `internal/skills/prompt.go:10`），位置照 direct run 的层序。
3. **冻结记录**：child 的 `FreezeSystemPromptComposition` 写入 `SkillCatalogState=materialized` 与
   `SkillCatalogDigest`（现在记空，`delegation_execute.go:163-166`）——这样「child 这轮看到哪份 catalog」可审计。
4. **门控**：与 direct run 同一条判定（`execute_phases.go:120-121`：frozen hero 的 `allowedTools` 含 `read`）。
   不含 `read` 的 Hero 维持 `SkillCatalogState=disabled`。
5. **pin**：模型写的 task `skills` 列表在创建 item 时 pin digest（`store/delegation.go:341-352` 已支持
   pinned refs；目前只有 Agent Flow 的 task skill 被 pin，见 `internal/domain/frozen_skill.go:20`）。

**备选方案 B（不推荐本轮）**：服务端 `use_skill` 工具按 id 返回 SKILL.md 正文，child 不挂目录。
好处是不给 child 文件系统面；坏处是新工具、新 prompt 约定，且 direct/child 又变成两套技能机制。

### D6 — `available` 语义落地；project skill 改名 `.ennote/skills` 并进 catalog（已决）

- `available`：hero 的 `skills` 中 `mode=available` **非空** → 该 hero 的 catalog 块只列「preload ∪ available ∪ task skills」（白名单）；**为空** → 维持现在的全部公共 catalog（与今天行为一致，零迁移）。实现为一个共享函数（`filterCatalogForHero`），direct 与 child 路径都走它。
- **project-scope skill（2026-12-22 已决）**：
  1. **路径改名**：`<workspace>/.pi/skills` → `<workspace>/.ennote/skills`。`.pi` 是 pi 生态的目录名
     （来自 `npx skills … --agent pi`，`skillsmgmt/exec.go:202-217`、`service.go:140`），不是本产品的
     命名空间；本仓库的项目级约定都是 `.ennote/`：`.ennote/mcp.json`（`mcpclient/discovery.go:16,207`）、
     `.ennote/config.json`（`hooks/config.go:77-81`、`workspace/trust.go:30-34`）、`.ennote/agent-flows/`
     （roadmap item 7）。改名属于 pre-GA 断代，随 `2026-12-22-hero-runtime-truth-and-authoring.md` D4
     一起做，不保留 `.pi/skills` 兼容路径。
  2. **安装落点**：`skillsmgmt.Install` 的 `--agent pi` 会把 skill 写到 `.pi/skills`；安装成功后由
     Worker 搬到 `.ennote/skills` 并清理空的 `.pi/`（先核实 `npx skills add` 有没有显式目标目录参数；
     没有就安装后搬移，`skillsmgmt.List` 的 `projectRoot` 改读 `.ennote/skills`；`skills-lock.json`
     路径不变）。全局侧同样的问题一并处理：`--agent pi -g` 落在 `~/.pi/agent/skills`，而运行期
     catalog 读 `$ENNOTE_HOME/skills`（`skillsmgmt/service.go:139,183-185`）——核实后同样搬移或加根。
     **lock 一致性（评审补充）**：`skills-lock.json` 路径不变，但条目记录的安装根可能仍指向
     `.pi/skills`；`annotateInstall` 的 scope 判定与条目路径必须与新根同步，否则搬移后
     已安装标注会误判。
  3. **进运行期 catalog**：`<workspace>/.ennote/skills` 作为第三个 `SourceRoot`
     （`execute_phases.go:124-130` 现只有 user + builtin），**门控与项目 AGENTS.md / MEMORY.md 同一条
     workspace trust**（`projectcontext.Load` 的 `sec.Trusted`）；项目 skill 的**安装**本来就已经要求
     信任（`api/skills.go:204-216` → 403 `project_not_trusted`）。未信任项目不列、不读。
  4. **必须走快照，不能原地读**：`.ennote/` 在沙箱里被 `--tmpfs` 掩掉（`workspace/bwrap.go:98`），
     写工具也禁止写 `.ennote`（`workspace/paths.go:237-248`）——所以项目 skill 必须像全局 skill 一样
     **materialize 进 skill 快照并挂到 `/skills`**（`skills.PlanMaterialization`/`MaterializeCatalog`），
     而不是从工作区原地读。这与 D5 的快照机制是同一件事，不新增第二条读取路径。
  5. 只列名与描述（内容仍需 `read`），并记 `SkillCatalogDigest`。

### D7 — 删除死代码

删除 `internal/graphrun/service.go:285-322` 的 `inlineTaskPrompt` / `inlineBaseTools` / `inlineHandle` / `inlineHero`
（无调用者；发布校验 `hero_required` 已取代它）。D2 的 inline 由 Worker 在 delegation 层合成，
**不复用** graphrun 的这几个名字，避免两个"inline"混淆。可与前一份计划的 Stage 1 一起落地。

---

## 3. 契约与实现影响

| 面 | 改动 |
|----|------|
| `contracts/openapi.yaml` | `TaskSpec`/task schema 增加可选 `inline` 对象（含 `write` 布尔，默认 false）；审批预览 schema 增加 inline 摘要字段（如需要）；prompt section kind 不在 openapi 中（内部） |
| `contracts` 生成物 | `ENNOTE_UPDATE_CONTRACT_SAMPLES=1 go test ./internal/api/ -run TestContractSamples` → `npm run generate:api` → `npm run generate:contract-samples` → `npm run check:contract-coverage` |
| Go | `tools/delegate_tasks.go`（schema）、`domain.TaskSpec`（`Inline *InlineHeroSpec`）、`store/delegation.go`（合成 + 准入 + 冻结 meta）、`cmd/ennoworker/delegation_execute.go`（child workspace skillsDir、catalog prompt、composition 状态）、`cmd/ennoworker/execute_phases.go`（Host catalog 段；project skill 第三个 SourceRoot）、`domain/run.go`（`PromptSectionHeroCatalog`）、`internal/skillsmgmt/{service,exec}.go`（`.ennote/skills` 路径与安装搬移） |
| 前端 | `components/ToolCallView.tsx` / 审批面板：inline 摘要渲染与「另存为 Hero 草稿」；新增文案全部走 `t()` 并补齐 en/zh-CN locale key（copy 守卫 allowlist 为空，是禁令，漏了必红）；e2e `delegation` 相关 spec |
| 文档 | README / manual：可委派目录、临时 Hero、同 hero 多份、skill 可见性 |

---

## 4. 验证矩阵

| 层 | 命令 | 通过标准 |
|----|------|---------|
| Go | `cd ennoworker && gofmt -l . && go vet ./... && go test -race ./...` | 全绿 |
| 契约 | §3 的四连 | 无 drift；覆盖率棘轮只增不退 |
| 前端 | `npm run typecheck && npm run lint && npm test` | 绿（四守卫） |
| e2e | `npm run test:e2e -- direct-hero-invocation heroes-settings graph-heroes` + 新增 delegation inline spec | 绿 |

**必须新增的用例**：

- 目录：只列 `admission != deny` 且允许 `task_only` 的 hero；被 kill switch 关闭的不列；>50 条时出现截断提示；resume 后 prompt 字节一致；`PromptSection` 记录 `heroes:catalog` 与 digest。
- inline：`hero` 与 `inline` 互斥；`inline.write: true` 而父 Run 无写权限 → 仍 read_only；`inline.allowedTools` 超出父 Run 工具集 → 拒绝；`read` 不在其中 → child catalog 为 disabled；`ObjectID`/`VersionID` 形如 `inline:<parentRunID>:<task>`/`@1`；两份同名 task → 创建时报重名错误（不是 invocation-limit 错误）；`ConfigDigest` 可由 definition 复算；inline 子 Run 再调 `delegate_tasks` 被 depth 闸门拒绝（`delegation.go:227-228`）；ask 模式审批预览包含 inline 摘要。
- 多份：同 handle ×2 read_only → 两个 child；同 handle ×2 mutation → 拒绝。
- skill：child 看到 `<available_skills>` 且 `SkillCatalogDigest` 非空；hero `allowedTools` 无 `read` → catalog disabled；`available` 白名单过滤生效、空数组 → 全部；task skills 在创建时带 digest。
- project skill：已信任工作区列进 catalog、未信任不列；`.ennote` 在沙箱被掩掉时仍能从 `/skills` 快照读到；安装把 `.pi/skills` 搬到 `.ennote/skills` 且清掉空 `.pi/`；`skillsmgmt.List` 的 projectRoot 与 `annotateInstall` 的 project 判定走新路径。

---

## 5. 实施顺序

| Stage | 内容 | 依赖 |
|-------|------|------|
| 1 | D7 死代码删除 + D4 目录摘要/测试 | 与词表断代同批（机械改动） |
| 2 | D1 可委派目录（含 PromptSection + digest） | Stage 1；另依赖词表计划 Stage 2（kill switch 的 control 文件，目录过滤要读它） |
| 3 | D2 临时 Hero（合成→准入→审批预览→UI 卡→另存草稿） | Stage 2（目录里能写"可用 inline 无 hero"的说明） |
| 4 | D5 child 公共 skill（挂载 + catalog + digest + pin） | 可与 Stage 3 并行 |
| 5 | D6 `available` 白名单 + project skill 改名 `.ennote/skills` + 进 catalog/快照 | Stage 4；改名部分可进入 Stage 1 的断代批次 |

---

## 6. 裁决记录（2026-12-22 用户确认）

1. **inline 的 authority** → **跟随父 Run**（B）：默认 `read_only`，inline 显式申请写且父 Run 有写权限
   才给 `write_workspace`；权限天花板 = 父 Run 模式；mutation inline 只能单份、禁后台。
2. **project-scope skill** → **进运行期 catalog**（b），且路径从 `.pi/skills` 改名 `<workspace>/.ennote/skills`
   （`.pi` 是 pi 生态的名字，不是本产品命名空间）；信任门与 AGENTS.md/MEMORY.md 同一条；必须走
   skill 快照（沙箱掩掉 `.ennote`）。改名条目同时登记在
   `2026-12-22-hero-runtime-truth-and-authoring.md` D4（pre-GA 断代）。
3. **suggest_speaker chip** → **本轮不做**，留 P2；先做 D1 + D2。
4. **仍未定（不影响实现）**：inline 的 `ObjectID` 是否要跨 Session 稳定（当前含 `parentRunID`，不跨 Run 复用）。

---

## 7. 评审修订记录（2026-12-22）

评审后写回的修正，均以 HEAD `4e00f93` 工作树实读为据：

1. **R4×R6 矛盾修正**：inline admission 由 `deny` 改为 `auto_within_budget`。
   `validateFrozenDelegationHeroTx` 对 `deny` 在创建 item 时即拒
   （`store/delegation.go:506-507`），初稿会让 inline child 出生即被拒；防孙代已由
   depth 闸门（`delegation.go:227-228`，`parentDepth != 0 → 拒绝`）结构性保证，无需
   admission 表达。验证矩阵归因同步修改。
2. **inline schema 补 `write` 字段**：R2 的「显式申请写」在初稿
   `{prompt, model?, allowedTools?}` 中没有载体，补 `write?: boolean`（默认 false），
   §0 摘要、示例、§3 契约行与测试同步。
3. **task 名唯一性收紧**：现状重名仅在声明 depends 时被拒
   （`delegation.go:390-401`），同名 inline task 会撞 ObjectID 并被误报为
   invocation-limit 错误。改为批次内 task 名一律唯一，创建时报重名错误。
4. **D5 补 SandboxNone 分支**：none 模式下父 Run 不 promote skill 快照
   （`execute_phases.go:147`），child 复用逻辑必须覆盖重建与 none 模式 TemplateVars。
5. **补齐三处遗漏**：§3 前端行的 copy 守卫要求（t() + 双语，allowlist 为空）；
   Stage 表的跨计划依赖（Stage 2 依赖词表计划 D1 的 control 文件）；D6 的
   skills-lock 条目与 `annotateInstall` 根路径一致性。

**复核补记（2026-12-22，第二次实读）**：评审的五条修正均成立且经复核——`delegation.go:506-507`
对 `deny` 创建即拒、`delegation.go:227-228` 的 `parentDepth != 0` 闸门、`delegation.go:388-401`
重名只在 `depends` 存在时被拒、`execute_phases.go:147` 的 `!= SandboxNone` 门、
`delegation_execute.go:431`/`:522` 处于 PreTool（审批预览）路径。

**未覆盖边角：inline 的 ObjectID 不能依赖 task 名里的 `@`**。调用数/并发计数用
`substr(i.hero_version_id, 1, instr(i.hero_version_id, '@') - 1)` 取 ObjectID
（`store/delegation.go:540-575`）；而 `delegation.go:375-378` 对 task 名只要求非空，没有字符集
约束。一个名叫 `a@b` 的 inline task 会得到 `VersionID = "inline:<run>:a@b@1"`，前缀截出
`inline:<run>:a`，与 `ObjectID` 对不上——调用数闸门会按错误对象计数（少计或误拒）。
修法二选一：**ObjectID 用 ordinal**（本稿 R5 已改）或给 task 名加 `[A-Za-z0-9._-]` 字符集约束
（顺便让名字在 UI 与日志里更干净）。建议两条都做：ordinal 作身份、名字只作显示。

---

## 8. 实施记录（2026-12-23）

提交（main，本地）：`9d79105` D7 死代码 + D4 多份语义 → `d69b606` D1 可委派目录
→ `38d38f5` D2 临时 Hero → `9a37875` D5 child 公共 skill → `2f96ade` D6 available 白名单
+ project skill 进 catalog。

与设计的偏差：

1. **D2**：R4 admission 取 `auto_within_budget`（评审更正：`deny` 会在创建时被既有准入拒绝；
   防孙代由 depth-one 闸门结构性保证）；inline schema 补 `write` 字段（评审更正）；
   task 名收紧为批次内一律唯一（评审更正，原仅 depends 存在时查重）。
2. **D5**：child 对父快照的复用改为**内容寻址**——相同 catalog 经 promote 落到父目录同一
   `sha256-<digest>` 路径；不同白名单/变更的 skill 在 child 自己的冻结点重新 materialize。
   显式探测父目录再挂载会让不同白名单的 child 误挂父集合，故不采用。SandboxNone 分支按评审
   补充实现（none 模式不 promote，用 run-local 目录 + 绝对路径 TemplateVars）。
3. **D6**：`.pi/skills → .ennote/skills` 改名与安装搬移已随词表计划 D4 落地（`77f8044`）；
   本阶段实现 available 白名单（preload ∪ available ∪ task，空 available = 全量）与
   project skill 第三源（workspace trust 门控，走快照）。direct 与 child 共享
   `skillCatalogSources` / `heroCatalogWhitelist` / `skills.FilterCatalogByIDs`。
4. **D1**：flow-local hero 经 `run_agent_flow.flow_version_id` 前缀解析 graphID 后列入目录。
5. **D3**：suggest_speaker chip 留 P2，未实施。
