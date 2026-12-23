# Hero 声明与运行时对齐：kill switch、词表收缩、预发布断代与作者门槛（2026-12-22）

> 状态：**已实施（2026-12-23）。** D1–D6 落地；D7 按裁决留 P2。实施记录见 §9。
> 日期：2026-12-22。
> 关联：`docs/plans/2026-12-22-host-delegation-catalog-inline-hero-and-shared-skills.md`（Host 可委派目录 / 临时 Hero / 子 Run 公共 Skill）。
> 触发：对 Role/Hero 功能的一次评审，三条结论——(a) 三处声明与运行时不符，(b) 命名与
> 兼容债，(c) 作者门槛偏高。
> 权威前提（用户决定，2026-12-22）：**不为旧命名、旧别名、旧 schema、旧数据、旧 Run
> 保留任何兼容层**，一律删除；旧 Session 数据库按 §4.4 重置。
> 事实更正（2026-12-22 评审，见 §8）：初稿「项目尚未正式发布」的表述与仓库状态不符——
> origin 已有 45 个唯一 tag（v0.1.0…v0.40.0；`git ls-remote --tags` 的 87 行含 peeled `^{}`），
> npm 上有 `@seqyuan/ennote@0.40.0`，发布管线在运行。断代的波及面是
> **所有已装机用户的 Session 数据库**，不止开发机；决策本身维持，后果如实记录于 §4.4。
> 锚点：所有 `path:line` 均在 2026-12-22 的工作树（HEAD `4e00f93`）实读核实。

## 0. 决策摘要

| # | 决策 | 一句话理由 |
|---|------|-----------|
| D1 | **接线**委托 kill switch（最小可用），不删除该能力 | 空置的安全承诺比不做更危险；状态落在 `agents/heroes/.control/delegation.json`，用 epoch 比对冻结快照 |
| D2 | 收缩词表：删除声明了但无人读取的类型与枚举 | 运行时只解析 global / flow、模型绑定恒为 fixed、连续性只能 none |
| D3 | 单一拼写：authority = `write_workspace`，admission = `deny` | 以作者与契约面为准；删掉两个内部别名与两个映射函数 |
| D4 | 删除 legacy 别名与 role→hero 改名迁移 | pre-GA 断代：`delegate_heroes` 别名、旧 schema、迁移脚本、migration 0011 一并清掉 |
| D5 | 预算三档预设（纯 UI 派生，不改契约） | 6 个数字留在线上格式里；作者只选 小 / 中 / 大 / 自定义 |
| D6 | 导出已发布 revision 的 `hero.md` | 分享靠文件；导出必须是被发布的那份字节，digest 可复验 |
| D7 | （可选，P2）编辑器补齐 `reportContract` / `acceptanceKinds` | 目前这两个字段只能手写 `hero.md`，Builder 还显式剥离它们 |
| D8 | 不做：Room/协议、project scope 层、manifest 市场、hero CLI、批量取消在跑 child | 明确留在 Deferred，不随本计划搭车 |

---

## 1. 现状与证据

### 1.1 kill switch 声明了但没接线

| # | 症状 | 证据 |
|---|------|------|
| A1 | 三个字段只在类型里存在：`DelegationEnabled` / `DelegationRevocationEpoch` / `DelegationDisabledAt` | `internal/domain/hero.go:54-56` |
| A2 | `DelegationEnabled` 唯一的写入是硬编码 `true` | `internal/store/delegation_file_heroes.go:44` |
| A3 | 唯一的读取是两处委派入口的前置判断 | `cmd/ennoworker/delegation_execute.go:431`、`:522` |
| A4 | `DelegationRevocationEpoch`、`DelegationDisabledAt` 全仓零个生产读写者（grep 只命中声明行） | 同上 |
| A5 | 归档只让新解析找不到 Hero；已启动的 parent 手里有冻结快照，仍可继续创建 child | `internal/globalsource/archive.go:10-20`（"Runs that already started keep the configuration they froze"） |

**后果**：设计 v4 §6.2 承诺的"紧急 kill switch：disable 立即阻止尚未创建的 child，
enable 之后只有新 epoch 的快照有效"目前不存在。想停用一个 Hero 的 Host 委派，只剩
archive（拦不住已冻结的 parent）或改 admission 再 publish 一版（不是立即生效）。

### 1.2 声明的词表宽于运行时（无人读取的枚举）

| 符号 | 位置 | 生产引用数 |
|------|------|-----------|
| `AgentProfileObjectKind` / `AgentProfileHost` / `AgentProfileHero` | `internal/domain/hero.go:11-15` | 仅声明 |
| `HeroSourceManaged` / `HeroSourceProjectFile` | `internal/domain/hero.go:19-20` | 仅声明 |
| `HeroScopeBuiltin` / `HeroScopeProject` | `internal/domain/hero.go:26-28` | 仅声明 |
| `HeroModelOverridable` / `HeroModelInherit` | `internal/domain/hero.go:94-95` | 仅声明 |
| `HeroModelBinding.Mode` / `OverridableFields` | `internal/domain/hero.go:93,103` | 全仓无任何读者（只有写者 `store/hero_discovery.go:62-64`、`internal/graphrun/service.go:305`） |
| `HeroPrivateContinuity` / `HeroContinuityNone` / `OwnExecutionContinuity` | `internal/domain/hero.go:138-147` | 只被校验为 `"none"`（`internal/heroesource/validate.go:99-100`），无行为 |

同一批"声明过头"的注释也在撒谎：

- `internal/globalsource/revisions.go:505-523`：`ResolveHero` 恒返回 `Source: "global"`，
  注释写着 *"project when a project-scoped override layer is added"*。
- `internal/store/delegation_file_heroes.go:38`：`_ = projectID // file Heroes are global; no project scoping in V2 delegation`。
- `internal/store/delegation.go:118-120`：`ResolveHeroForDelegation` 的注释仍写
  *"Project-scoped Heroes override global/builtin Heroes with the same handle"*——与上一行直接矛盾。

### 1.3 一个值两种拼写（靠映射函数粘住）

| 词 | 作者 / UI / 契约面 | 内部 / 冻结面 | 桥 |
|----|-------------------|---------------|----|
| authority | `read_only` \| `write_workspace`（`contracts/openapi.yaml:5801`，`components/settings/hero-model.ts:31`） | `read_only` \| `mutation`（`internal/domain/hero.go:125-126`；`openapi.yaml:6406`、`:7030`） | `heroesource.Authority.Domain()`（`internal/heroesource/parse.go:54-60`） |
| admission | `deny` \| `approval_required` \| `auto_within_budget`（`hero-model.ts:36`，`heroesource/validate.go:48-50`） | `denied` \| …（`internal/domain/hero.go:153`；`openapi.yaml:6333`） | `heroesource.AdmissionDomain()`（`parse.go:63-76`） |

两份拼写同时活在生成类型里：`lib/worker-api.gen.ts:3891`（`write_workspace`）、
`:3912`（`deny`）、`:4307`（`denied`）。读写两侧各写一套枚举，是持续的认知成本。

### 1.4 `delegate_heroes` 别名与 legacy schema

| # | 位置 | 内容 |
|---|------|------|
| B1 | `cmd/ennoworker/main.go:408-416` | `RegisterAlias("delegate_heroes", "delegate_tasks", delegateTasks.LegacySchema())`，注释自陈是为旧 Run 重放 |
| B2 | `internal/tools/delegate_tasks.go:52-58,83` | `LegacySchema()` 与 `args.Delegations` 旧形状分支 |
| B3 | `internal/domain/delegation.go:127-165` | `TaskSpec.HeroHandle` / `Assignment` 旧字段、`Normalize()` 回退、`IsDelegationToolName` 同时判两个名字 |
| B4 | `internal/tools/registry.go:33,108-137` | 隐藏别名机制本身；全仓唯一使用者是 B1 |
| B5 | 前端 4 文件 7 处 | `components/ApprovalPanel.tsx:74,117`、`components/ToolCallView.tsx:19,91,116`、`components/ConversationTurn.tsx:86`、`lib/tool-presentation.ts:24` |

### 1.5 role → hero 改名的迁移遗留

| # | 位置 | 内容 |
|---|------|------|
| C1 | `ennoworker/sessionmigrations/0011_hero_rename_and_turn_skills.sql` | `RENAME COLUMN role_*` 六列 + 触发词 `'role'` → `'hero'` 回填；`0001_session.sql` 仍写旧词（`:218,226,337,338,373,386,736,802,810`） |
| C2 | `ennoworker/sessionmigrations/migrations_test.go:136-171` | `TestMigrationElevenBackfillsAttributionValues` 为 0011 而存在 |
| C3 | `ennoworker/sessionmigrations/migrations_test.go:105-135` | `TestReleasedMigrationChecksumsAreFrozen` 固定了 v0.7.0 的 checksum 表 |
| C4 | `scripts/migrate-roles-to-heroes.mjs`（186 行）、`package.json:47` | `npm run migrate:to-heroes` 装机迁移脚本 |
| C5 | `README.md:115-126` | 「从 role 升级到 hero」整节 |
| C6 | `components/settings/hero-model.ts:10,11,80` 等 | 残留命名 `ROLE_CONTEXT_MODES`，被 `HeroContextModesField.tsx:4,24` 与 `HeroesSettings.tsx:22,385` 引用 |

### 1.6 作者门槛：数字与隐藏字段

| # | 症状 | 证据 |
|---|------|------|
| D-1 | 新 Hero 的 `defaultHero` 直接摊开 6 个预算数字 | `components/settings/hero-model.ts:88-90` |
| D-2 | 没有导出：只有列 revision（`openapi.yaml:443`）与 resolved（`:462`）；revision 目录里的 `hero.md` 字节存在但无出口 | `internal/globalsource/revisions.go:281-317`（`ReadHeroRevision` 读的就是这份字节） |
| D-3 | 编辑器模型没有 `reportContract` / `acceptanceKinds` | `components/settings/hero-model.ts:21-46` |
| D-4 | Hero Builder 服务端显式剥离这两个字段，客户端逐字段重建 | `internal/herobuilder/service.go:266-271`；`components/settings/hero-builder-model.ts:52-80` |

---

## 2. 方案

### D1 — 委托 kill switch（最小可用）

**状态文件**：`agents/heroes/.control/delegation.json`

```json
{
  "schemaVersion": 1,
  "heroes": {
    "code-reviewer": { "enabled": false, "epoch": 3, "updatedAt": "2026-12-22T09:00:00Z" }
  }
}
```

设计约束：

- **不在 `hero.md` 里**。`hero.md` 是 revision 权威，改它必须 publish 一个新 revision——
  那就不是"立即"的开关，还会污染版本史。`DelegationRevocationEpoch` 的语义本来就是操作状态。
- **不进 SQL**。V2 的 Hero 全是文件实体，Worker 没有 hero 表；点目录先例已经立好
  （`.archive`，`globalsource/archive.go:15-20`），`.control` 同样被
  `objectIDPattern`（`globalsource/store.go:19`）排除在 catalog / revision 读取之外。
- **没有条目的 Hero = `enabled: true, epoch: 0`**。零迁移，行为与今天完全一致。

**写入**：`globalsource` 新增 `HeroDelegationControl` 读写（`lockSource` +
`atomicWrite`，`globalsource/store.go:696`）。唯一入口
`SetHeroDelegationControl(handle, enabled) (epoch int, error)`：

- 状态翻转才 `epoch+1`；写相同值幂等、不递增；
- 校验 handle 存在且为活跃 Hero，否则 404（归档中的 Hero 没有开关可言）。

**冻结**：Run 冻结 delegation catalog 时把 `(objectId, epoch)` 写进快照——两处，都写：

- `store.DelegationHeroSnapshot`（`internal/store/delegation.go:102-109`）加 `DelegationEpoch int`；
- `store.DelegationHeroMeta`（`internal/store/delegation_hero_meta.go:14-27`，落 `delegation_items.hero_meta_json`）加
  `DelegationEpoch int`；
- 写点：`resolveFileHeroForDelegation`（`store/delegation_file_heroes.go`）与 graph 冻结路径
  （`internal/graphrun/service.go` 里的 frozen hero meta 构造）。

**闸门接线（评审补充）**：`store.DelegationHeroSnapshot.DelegationEnabled`
（`store/delegation.go:108`）保留，改由 `resolveFileHeroForDelegation` 在解析时读当前
control 填充（取代今天的硬编码 `true`，`delegation_file_heroes.go:44`）；两处 pre-tool
闸门（`delegation_execute.go:431`、`:522`）继续读它，使被停用的 Hero 在**预览/审批阶段**
即被拒（沿用既有 denial 码），而不是等到 item 创建。`validate*Tx` 内的 control 复读是
创建时的权威检查（事务内原子，覆盖解析之后 control 翻转的窗口）。两层不是冗余，是两个时机。

**准入**：创建时的权威检查加在 `validateFrozenDelegationHeroTx`（`store/delegation.go:494` 起）
（`validateDelegationHeroTx`，`:469`，是同一入口的 V1 分支，同样加），读当前 control
（预览阶段的提前拒绝见上方「闸门接线」）：

| 当前 control | 冻结 epoch | 结果 |
|---|---|---|
| `enabled: false` | 任意 | 拒绝，错误码 `hero_delegation_revoked` |
| `enabled: true` | 与当前相同 | 放行 |
| `enabled: true` | 小于当前（disable 后又 enable） | 拒绝，`hero_delegation_revoked`——"旧 parent 不能重新获得权限" |

`direct @hero` **不受影响**（v4 §6.2 的定义：`deny` 只表达 Host 不得自主创建 private child；
用户显式 `@` 是一次 top-level 授权，仍受 permissionCeiling / 工具审批约束）。

**API**（新路径两条，同一 `heroID`）：

- `GET  /v1/global-heroes/{heroID}/delegation` → `{ heroId, enabled, epoch, activeDelegationItems }`
- `POST /v1/global-heroes/{heroID}/delegation`，body `{ "enabled": false }` → 200 同上；
  404 未知 handle；422 非法 body。

`activeDelegationItems` 只是计数（`status IN ('pending','running','waiting_*')` 按 hero 归并）。
**批量取消在跑的 child 不在 V1**：响应给出计数，取消继续走既有
`/v1/delegations/{groupID}/cancel`（`openapi.yaml:3058`）；写进限制而不是承诺。

**错误码**：新增 `hero_delegation_revoked`（并加进 `scripts/generate-error-codes.mjs`
的清单，`npm run check:error-codes` 必须绿）。

**UI**：Heroes 编辑器 delegation 区加一个开关；关闭时在编辑器顶部显示一条横幅
「Host 不可委派此 Hero；直接 @ 仍然可用」。文案走
`t("settings.heroes.delegation.*")`，`lib/locales/settings/heroes-{en,zh-CN}.ts` 双语加齐。

**被否决的替代**：

- **B：删掉三个字段 + 两处判断**。成本最低，但放弃唯一一个已经写进设计文档的止血开关。
  当一个 Hero 被 Host 批量委派时，你只能 archive（拦不住已冻结的 parent）或改 admission
  再 publish（不是立即）。不推荐。
- **把 `enabled` 写进 `hero.md`**。需要 publish 才生效，等于不是 kill switch。

### D2 — 词表收缩（删掉无人读取的类型）

| 符号 | 动作 |
|------|------|
| `AgentProfileObjectKind`、`AgentProfileHost`、`AgentProfileHero` | 删除 `domain/hero.go:11-15`（测试若引用一并删） |
| `HeroSourceManaged`、`HeroSourceProjectFile` | 删除 `domain/hero.go:19-20` |
| `HeroScopeBuiltin`、`HeroScopeProject` | 删除 `domain/hero.go:26-28`；保留 `HeroScopeGlobal`、`HeroScopeFlow` |
| `HeroModelBindingMode`、`HeroModelFixed/Overridable/Inherit`、`HeroModelBinding.Mode`、`OverridableFields` | 删除；`hero_discovery.go:62-64`、`graphrun/service.go:305` 不再写；`openapi.yaml:6279-6288` 的 `HeroModelBinding` 去掉 `mode`、`overridableFields`（必填列表同步） |
| `HeroPrivateContinuity`、`HeroContinuityNone`、`OwnExecutionContinuity` | 删除：document 字段（`heroesource/parse.go:88`）、definition 字段（`domain/hero.go:147`）、校验（`validate.go:99-100`）、UI（`hero-model.ts:34,88`、`hero-builder-model.ts:68`、`lib/local-hero.ts:45`）、契约（`openapi.yaml:5817-5824`、`:6345-6356`） |
| `DelegationEnabled`、`DelegationRevocationEpoch`、`DelegationDisabledAt` | 三个字段都从 `domain/hero.go:54-56` 删除，control 文件是唯一权威；`store.DelegationHeroSnapshot.DelegationEnabled`（`store/delegation.go:108`）保留，改为解析时从 control 填充（见 D1「闸门接线」） |

保留并确认**在用**：`HeroContextRoom/Reply/Fresh/Task` 四个值都被运行时读取
（`store/runs.go:173-181` 按 allowedModes 校验，`task_only` 是子 Run 的硬要求）。

把三句撒谎的注释改对：`globalsource/revisions.go:505-514`（"V2 resolves global; graph
publish resolves flow-local"）、`store/delegation_file_heroes.go:38`、`store/delegation.go:118-120`
（删掉 project-scope 那句）。

`PortableHeroDocument.schemaVersion` **保持 1**——没有已发布的文件要同时解析，不为一次
断代再叠一个版本轴。

### D3 — 单一拼写

**canonical（唯一）**：

- authority：`read_only` | `write_workspace`
- admission：`deny` | `approval_required` | `auto_within_budget`

具体改动：

1. `domain.HeroAuthorityMutation` → `domain.HeroAuthorityWriteWorkspace = "write_workspace"`
   （`domain/hero.go:126`）。
2. 删除 `heroesource.Authority` 的自定义类型与 `Authority.Domain()`（`parse.go:33-60`）：
   `Document.Authority` 直接用 `domain.HeroAuthority`（`parse.go` 已 import domain）；
   `validate.go:256` 的 switch 同步。
3. `domain.DelegationDenied` → `domain.DelegationDeny = "deny"`（`domain/hero.go:153`）。
4. 删除 `heroesource.AdmissionDeny` 与 `AdmissionDomain()`（`parse.go:63-76`）；
   `validate.go:48-50` 直接用 domain 值。
5. 契约改四处 enum：`openapi.yaml:5801`（已是 `write_workspace`，不改）、`:6333`（`denied` → `deny`）、
   `:6406`（`mutation` → `write_workspace`）、`:7030`（`mutation` → `write_workspace`）；
   `:490` 的描述文字同步。
6. `npm run generate:api` 重生成 `lib/worker-api.gen.ts`——两份拼写并存的 3891 / 3912 / 4307
   会合并成一套，`tsc` 会逼着把所有消费点找齐。

**存储影响**：核实过，`authority` 与 `admission` 都不是 SQL 列，只出现在冻结 JSON
（`hero_meta_json`、`definition_json`、`speaker_snapshot_json`）与文件里。按 §4.4 重置后
没有旧值要 backfill。

### D4 — 删除 legacy 兼容与改名迁移（pre-GA 断代）

| # | 动作 |
|---|------|
| 1 | `cmd/ennoworker/main.go:408-416`：删 `RegisterAlias` 调用与注释 |
| 2 | `internal/tools/delegate_tasks.go:52-58,83`：删 `LegacySchema()` 与 `args.Delegations` 分支 |
| 3 | `internal/tools/registry.go:33,108-137`：删隐藏别名机制（唯一使用者已消失），连带 `registry_disposer_test.go:65-89` 的 alias 用例 |
| 4 | `internal/domain/delegation.go:127-165`：删 `HeroHandle` / `Assignment`、`Normalize()` 的 legacy 回退；`IsDelegationToolName` 改成只判 `delegate_tasks`（或直接内联一个常量） |
| 5 | 前端五处：`ApprovalPanel.tsx:74,117`、`ToolCallView.tsx:19,91,116`、`ConversationTurn.tsx:86`、`lib/tool-presentation.ts:24`；`ToolCallView` 的 `case "delegate_heroes"` 图标分支删掉 |
| 6 | `sessionmigrations`：把 0011 的结果（hero 列 + `'hero'` 触发词）折进 `0001_session.sql`，删除 `0011_hero_rename_and_turn_skills.sql`。版本号留空号（`0003` 本来就是空号，applier 允许） |
| 7 | `migrations_test.go:136-171`：删除 `TestMigrationElevenBackfillsAttributionValues`，改成「fresh schema 直接带 hero 列、且触发词拒绝 `'role'`」的断言 |
| 8 | `migrations_test.go:105-135`：`TestReleasedMigrationChecksumsAreFrozen` 的 golden 表里删掉被编辑的 0001 行。**评审更正**：released checksum 是存在的（该表冻结自 v0.7.0，origin 已发布至 v0.40.0）；删行是断代决策的自觉后果——所有已装机库无论如何都会 fail-closed（§4.4），不是「没有要守的东西」。applier 内的 checksum 机制保留，它守的是同一次部署内的漂移 |
| 9 | 删 `scripts/migrate-roles-to-heroes.mjs`、`package.json:47` 的 `migrate:to-heroes`、`README.md:115-126` 整节 |
| 10 | 残留改名：`hero-model.ts:10,11,80` 的 `ROLE_CONTEXT_MODES` → `HERO_CONTEXT_MODES`，`HeroContextModesField.tsx:4,24`、`HeroesSettings.tsx:22,385` 同步；`useChatComposer.ts:195,470,484`、`useHeroSelection.ts` 里的 `role` 变量名改 `hero`（纯改名） |
| 11 | 删掉全部 "legacy delegate_heroes" / "pre-rename" 注释 |
| 12 | 项目 skill 目录改名：`<workspace>/.pi/skills` → `<workspace>/.ennote/skills`（`internal/skillsmgmt/service.go:140`）。`.pi` 是 pi 生态的名字，不是本产品命名空间；与 `.ennote/mcp.json`、`.ennote/config.json`、`.ennote/agent-flows/` 对齐 |
| 13 | skill 安装落点：`skillsmgmt.Install` 的 `--agent pi`（`internal/skillsmgmt/exec.go:202-217`）把文件写到 `.pi/skills`；安装后由 Worker 搬到 `.ennote/skills` 并清掉空 `.pi/`（先核实 `npx skills add` 有没有显式目标目录参数）。全局侧同样处理：`--agent pi -g` 落 `~/.pi/agent/skills`，而运行期读 `$ENNOTE_HOME/skills`（`skillsmgmt/service.go:139,183-185`） |

**不动的**：`Message.role`（system / user / assistant / tool）是 chat 线词汇，不属于这次改名。
`.ennote` 的沙箱掩码与写保护也不动（`internal/workspace/bwrap.go:98`、`internal/workspace/paths.go:237-248`）——
项目 skill 走 skill 快照挂载，不靠原地读。

### D5 — 预算三档预设（UI 派生，契约不变）

`components/settings/hero-model.ts` 新增纯函数与常量：

```ts
export const HERO_BUDGET_PRESETS = {
  small:    { maxModelCalls: 2,  maxToolCalls: 4,  maxTotalTokens: 8000,  maxOutputTokens: 2000,  maxCostUsdMicros: 50000,  maxWallTimeMs: 60000 },
  standard: { maxModelCalls: 4,  maxToolCalls: 8,  maxTotalTokens: 20000, maxOutputTokens: 4000,  maxCostUsdMicros: 100000, maxWallTimeMs: 120000 }, // = 今天的 defaultHero
  large:    { maxModelCalls: 12, maxToolCalls: 24, maxTotalTokens: 80000, maxOutputTokens: 16000, maxCostUsdMicros: 400000, maxWallTimeMs: 600000 },
} as const;
export function budgetPresetOf(budget): "small" | "standard" | "large" | "custom"
```

- `defaultHero` 保持今天的数字（= `standard`），行为不变；`hero-templates.ts` 不动。
- UI：delegation 区一个 segmented control（小 / 中 / 大 / 自定义）；选档把六个数字写进
  document，编辑任一数字 → 自动显示「自定义」。**档名不落盘**，Worker 只认数字——
  与 `nextDefaultMode` 同型的"派生默认"。
- 单测：`budgetPresetOf` 三档 + 边界（任一字段不同 → custom）；`defaultHero` 等于 `standard`。
- e2e：切档后六个输入框数值随之改变。

### D6 — 导出已发布 revision 的 `hero.md`

**端点**：`GET /v1/global-heroes/{heroID}/versions/{revisionID}/source`
→ `200 { handle, revisionId, digest, filename: "hero.md", source }`

- 服务端先走 `ReadHeroRevision`（`globalsource/revisions.go:281-317`）做完整性校验
  （`document.Handle == id` 且 `SourceDigest == revision.Digest`），再把
  `revisions/<revisionID>/hero.md` 的**存储字节**原样放进 `source`。注意 `ReadHeroRevision`
  只返回 document + revision，不返回字节：需扩展其返回或加一个兄弟读取函数，复用同一套
  完整性校验，不得绕过校验直接读文件。
- **返回存储字节而不是 `heroesource.Encode(document)`**：导出物必须就是被发布的那份文件。
- **digest 语义（评审更正）**：`revision.Digest` 是**规范化 document 的 JSON sha256**
  （`heroesource.SourceDigest`，`parse.go:204-226`：normalize → `json.Marshal` → sha256），
  **不是** `hero.md` 文件字节的 sha256。复验方式 = 对导出文件 `Parse` → `SourceDigest`，
  与响应里的 `digest` 比对；直接对导出文件跑 `sha256sum` **不会相等**。契约描述与导出 UI
  文案必须写明这一复验方式，否则用户必然误判导出损坏。
- **用 JSON 载体而不是 `text/markdown`**：契约样本机制只认
  `<operationId>-<status>.json`（`scripts/generate-contract-samples.mjs`），裸文本响应
  进不了样本，会让 `check:contract-coverage` 的棘轮缺一格。客户端拿到 `source` 后自行
  `new Blob([source], { type: "text/markdown" })` 下载为 `${handle}.md`。
- UI：Heroes 编辑器/版本列表加「导出」按钮，只对已发布 revision 出现；下载前显示 digest。
- 限制：只导出 `hero.md`；Skill 依赖在文件里是 id 引用，不在 V1（写进文案）。

### D7 — （可选，P2）编辑器补齐 `reportContract` / `acceptanceKinds`

现状：这两个字段能写进 `hero.md`、能被 publish / 冻结 / 强制（`ValidateReportAgainstContract`），
但编辑器模型没有它们（`hero-model.ts:21-46`），Builder 还显式剥离（`service.go:266-271`）。
若做：

- `HeroDocument` 加可选 `reportContract`（version 固定 1、`summaryMaxBytes` 1..4096、
  `requireArtifacts`、`payloadFields`）与 `acceptanceKinds`；
- `acceptanceKinds` 的取值来自 `agentflow.KnownChecks`（`internal/agentflow/acceptance.go:33-40`，
  六个叶子），需要一份 UI 可见的清单：优先做一个只读端点或在 openapi 里把 enum 静态列出来；
- Builder 是否允许提议这两个字段：在编辑器能表达之前**继续剥离**，并有测试钉住。

不阻塞 D1–D6；没有它，系统能跑，只是手写文件才能用上契约。

### D8 — 明确不做

- Pure Room / 发言协议 / 成员升级 control event（v4 的一半，2026-10-27 定位重置后 Deferred）。
- project scope 的 Hero 覆盖层（先删词表，真要做时重新立项）。
- Role/Hero manifest 导入导出与市场（D6 只做单文件导出）。
- `ennote hero` CLI 子命令。
- 批量取消在跑 child（D1 只计数，复用既有 cancel 端点）。

---

## 3. 实施顺序

| Stage | 内容 | 为什么这个顺序 |
|-------|------|---------------|
| 1 | D3 → D2 → D4（命名、词表、断代）+ README/脚本/迁移清理 | 纯机械、易审；一次把契约拼写统一，后面的代码只写一种词 |
| 2 | D1（kill switch） | 依赖 Stage 1 的 canonical 词表（错误码、枚举都稳定了） |
| 3 | D5（预算档）+ D6（导出） | 纯前端 + 一个新只读端点，与前两步无耦合 |
| 4 | D7（可选） | 需要新的可见清单来源，单独评估 |

每一 Stage 的提交都要自洽可 typecheck / build（AGENTS.md 提交约定）。

---

## 4. 契约、错误码与迁移影响

### 4.1 `contracts/openapi.yaml`

- 改 enum / schema：`:6333`、`:6406`、`:7030`、`:6279-6288`、`:5817-5824`、`:6345-6356`、`:490` 文案。
- 新增：`/v1/global-heroes/{heroID}/delegation`（GET + POST）、
  `/v1/global-heroes/{heroID}/versions/{revisionID}/source`（GET）。

### 4.2 生成物与样本（顺序不能反）

```bash
ENNOTE_UPDATE_CONTRACT_SAMPLES=1 go test ./internal/api/ -run TestContractSamples
npm run generate:api
npm run generate:contract-samples
npm run check:contract-coverage   # 棘轮记录新增的 3 个 operation
npm run check:error-codes         # hero_delegation_revoked 进清单
```

### 4.3 错误码

新增 `hero_delegation_revoked`；control 写入失败沿用既有 enveloped error（`hero_delegation_control_failed`，
按现有 `hero_archive_failed` 的形状）。

### 4.4 Session 数据库断代（一次性）

`sqlmigrations.Apply` 对「记录了当前构建不携带的版本」的库 fail-closed：
`sqlmigrations/migrations.go:142` / `:253`（*"records migration N, which is newer than this build carries"*）。
因此 0011 删除后，**所有已存在的 Session 数据库都无法打开**——不止开发机：origin 已发布
tag 至 v0.40.0（§8），任何已装机用户升级都会命中 fail-closed。且 D4 同时编辑了 `0001`，
第二道守卫（「migration N changed after it was applied」）对只应用过早期迁移的库同样触发。
这是有意的一次断代，决策者已确认接受：

- 删除本机 `data/`（或实际的 session 数据目录）后重启；
- README「从 v0.1.x 升级」段保留，另加一句：**1.0 之前的版本之间不做数据兼容，升级即重置
  Session 数据**——这句话面向所有已装机用户，不只是开发者；
- 断代版本的 release notes 必须显式写明「升级将重置 Session 数据」，不能只藏在 README；
- 手写的 `hero.md` 需要把 `authority: mutation` 改成 `write_workspace`（如果之前照内部词写过）。

### 4.5 不涉及

`Message.role`、chart wire 词汇、Graph / Agent Flow 的既有契约形状（除枚举拼写与删除的
`HeroModelBinding` 字段外）。

---

## 5. 验证矩阵

| 层 | 命令 | 通过标准 |
|----|------|---------|
| Go | `cd ennoworker && gofmt -l . && go vet ./... && go test -race ./...` | 全绿 |
| 契约 | §4.2 四连 | 无 drift；覆盖率棘轮只增不退 |
| 前端 | `npm run typecheck && npm run lint && npm test` | 绿；lint 四守卫（design tokens / file-sizes / hardcoded copy / contract coverage） |
| e2e | `npm run test:e2e -- heroes-settings heroes-builder direct-hero-invocation graph-heroes heroes-files` | 绿 |

**必须新增的用例**：

- control 读写：无条目 = `enabled:true, epoch:0`；disable → `epoch 1`；enable → `epoch 2`；
  写相同值幂等、epoch 不变；并发写被 `lockSource` 串行化；未知 handle 404。
- 冻结与准入：快照带 epoch；`enabled:false` 拒绝；disable 再 enable 后**旧快照**仍被拒、
  **新 Run 的快照**放行；错误码是 `hero_delegation_revoked`；pre-tool 闸门在预览阶段即拒绝
  被停用的 Hero（沿用既有 denial 码，见 D1「闸门接线」）。
- 词表：`go test` 里原引用被删符号的测试同步删除；新增一条「Hero 文档只接受
  `write_workspace` / `deny`」的解析用例（`mutation` / `denied` 拒绝）。
- 迁移：fresh Session 库直接带 hero 列且触发词拒绝 `'role'`。
- 导出：返回存储字节、`digest` 与 revision 一致；复验走 `Parse → SourceDigest`（对文件字节
  直接 sha256 与 `digest` 不相等，见 D6）；未知 revision 404；篡改 revision 触发既有完整性错误。
- 前端单测：`budgetPresetOf` 四态；`defaultHero` 等于 `standard`；导出触发下载。
- e2e：kill switch 开关 + 横幅；预算切档；导出按钮。

---

## 6. 风险与回退

| 风险 | 说明 | 缓解 |
|------|------|------|
| 断代伤到所有已装机数据 | 所有已发布版本（至 v0.40.0）的 Session 库打不开、旧 Run 不能重放 | 决策者已确认接受；README + release notes 写明；重置步骤写进 §4.4 |
| kill switch 误操作 | disable 立即挡住所有新 child；重新 enable 后旧 parent 仍需新 Run | UI 横幅说明后果；`enabled:true` 的幂等写不递增 epoch，避免无谓失效 |
| 预设被当成策略承诺 | 有人以为 `large` 是 Worker 的安全上限 | 档位只是 UI 便利，Worker 只认数字；代码注释写明 |
| 删别名后旧 JSON 样本对不上 | 契约样本与 fixtures 里还有旧拼写 | 重生成样本；`npm test` / `tsc` 会暴露遗漏 |
| 导出格式进了样本机制的限制 | 裸 `text/markdown` 响应进不了 JSON 样本 | D6 采用 JSON 载体，理由写在契约描述里 |

回退：本计划不改磁盘 Hero 目录结构（只新增 `.control/`），不改 Session 表结构以外的
任何文件布局；回退即 `git revert`。数据靠升级前备份。

---

## 7. 未决（需要裁决的三点）

1. **D1 取 A（接线）还是 B（删字段）**。本稿推荐 A；B 的成本是一句话，风险是丢一个已写进设计的止血能力。
2. **D7 是否纳入本轮**，还是留作 P2。
3. **导出文件名**：`<handle>.md` 还是 `<handle>@v3.md`（后者能一眼看出导的是哪一版）。

---

## 8. 评审修订记录（2026-12-22）

评审后写回的修正，均以 HEAD `4e00f93` 工作树实读为据：

1. **断代波及面更正（头部、D4-8、§4.4、§6）**：初稿称「项目尚未正式发布」「pre-GA 没有
   released checksum 要守」。事实：origin 有 45 个唯一 tag（v0.1.0…v0.40.0；87 行 ref 含 peeled 条目），
   `TestReleasedMigrationChecksumsAreFrozen` 冻结的是 v0.7.0 的表，npm 上 `@seqyuan/ennote@0.40.0` 已发布。
   编辑 0001 + 删除 0011 使**所有已装机用户**的 Session 库 fail-closed（「newer than this
   build」与「changed after it was applied」两道守卫都会触发），不止开发机。不做兼容层的
   决策维持，但后果如实记录，并要求写进 release notes。
2. **D1 闸门接线补齐**：`snapshot.DelegationEnabled` 由解析时读 control 填充，两处 pre-tool
   闸门（`delegation_execute.go:431`、`:522`）在预览阶段即拒绝；`validate*Tx` 是创建时的
   权威检查。D2 词表同步澄清：`domain/hero.go:54-56` 三个字段都删，store 快照字段保留并改来源。
3. **D6 digest 语义更正**：`revision.Digest` 是规范化 document JSON 的 sha256
   （`heroesource/parse.go:204-226`），不是 `hero.md` 文件字节的 sha256；复验必须走
   `Parse → SourceDigest`，契约与 UI 文案写明。`ReadHeroRevision` 只返回 document，
   导出 handler 需补存储字节读取路径（复用其完整性校验）。

§7 的三点未决仍待裁决，本修订不代决策者拍板。

**复核补记（2026-12-22，第二次实读）**：评审的六条事实均成立并经复核——origin 唯一 tag 45 个、
最新 `v0.40.0`（`npm view @seqyuan/ennote version` = `0.40.0`）；`delegation.go:506-507` 的
`deny` 在创建 item 时即拒；`delegation.go:227-228` 的 depth 闸门；`delegation.go:388-401`
重名只在 `depends` 存在时被拒；`SourceDigest` 是规范化 document JSON 的 sha256
（`heroesource/parse.go:204-226`）；`execute_phases.go:147` 的 `!= SandboxNone` 门。
仅订一处计数：87 是 `git ls-remote --tags` 的 ref 行数（含 peeled `^{}`），唯一 tag 实为 45 个。
另有一处两份计划都没覆盖的边角，见 `2026-12-22-host-delegation-catalog-inline-hero-and-shared-skills.md`
§7 复核补记（inline ObjectID 与 task 名里的 `@`）。

---

## 9. 实施记录（2026-12-23）

提交（main，本地）：`788aa5e` D3 单一拼写 → `04a4406` D2 词表收缩 → `77f8044` D4 断代
→ `1b8321a` D1 kill switch → `1466b3c` D5 预算预设 → `d9cfaa8` D6 导出。

与设计的偏差（均已在评审修订中预告或属实现细节）：

1. **D1 闸门接线**：`snapshot.DelegationEnabled/DelegationEpoch` 由解析时读 control 填充，
   pre-tool 闸门在预览阶段即以 `hero_delegation_revoked` 拒绝；`validate*Tx` 为创建时权威检查。
   `domain.HeroIdentity` 的三个委托字段全删，store 快照字段保留改来源。
2. **D4 附带**：`RemoveGlobal` 改为受 global-lock 守卫的直接删除（CLI remove 找不到搬移后的
   目录），`skill_remove_failed` 错误码随之移除；安装加 `--copy` 避免符号链接搬移断裂
   （CLI 无目标目录参数，已核实 `skills --help`）。
3. **D5**：编辑器原本没有预算编辑区，新增了「Delegation budget」节（三档 + 六数字输入），
   档名不落盘、`budgetPresetOf` 派生。`HeroesSettings.tsx` 与 `AppShell.tsx` 的文件尺寸
   上限按守卫规则登记上调（535 / 506，理由在 `scripts/check-file-sizes.mjs`）。
4. **D6**：导出文件名取 `<handle>@<revisionId>.md`（§7 第 3 点按评审建议裁决）；
   `ReadHeroRevisionSource` 与 `ReadHeroRevision` 共享同一完整性校验内核。
5. **D7**：留 P2，未实施。
