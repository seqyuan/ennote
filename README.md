# Ennote

本地优先、可审计的 Agent 运行时，核心能力是 **Agent Flow**。

Ennote 把长任务编排成可恢复的 Agent Flow：Task 图、Hero 绑定、预算、审批、
checkpoint 和恢复状态都持久化在本地 SQLite 中。它不依赖账号或云端即可启动、
计算和保存结果；生信是参考工作流，而不是平台承诺。

## 文档

- [快速开始](https://seqyuan.github.io/ennote/) —— 安装、首启、五分钟上手
- [概念与编排](https://seqyuan.github.io/ennote/concepts/) —— Project / Session / Run，Agent Flow 任务图
- [能力与边界](https://seqyuan.github.io/ennote/permissions/) —— 权限模式、MCP、技能、局域网与排障

英文文档：<https://seqyuan.github.io/ennote/en/>

## 核心特点

### Agent Flow

- 用 Task 图表达依赖、分支、收敛和只读 fan-out，而不是把复杂流程塞进一条提示词。
- Agent Flow 是不可变版本；每次运行冻结 Hero、Skill、模型和权限配置。
- 每个 Task 是独立子 Run，带自己的预算、审批和输出契约。
- Task 的 `writes` 声明只影响调度（reader/writer lane 与 disjoint writers），**不是沙箱隔离边界**。
- 串行执行、checkpoint 续跑、取消与恢复都已落地，并经过真实 Provider 验证。
- Graph 编辑器、版本校验、导入/导出共用同一套文件格式。

### 可审计执行

- append-only Run 事件、commit-before-publish、durable SQLite 历史。
- 危险工具调用走审批；支持 standing grants 与冻结的策略快照。
- 失败/中断 Run 可恢复，Session 可 rewind 和 branch，不覆盖已有历史。
- 每个请求、Run、审批和 Artifact 都有稳定的本地标识，便于回溯“谁在什么时候做了什么”。

### 本地优先

- `ennoworker` 只监听 loopback，`ennogate` 负责认证、静态 UI 和进程监督。
- 没有账号、Relay 或 Connect Token 也能完整使用 localhost/LAN Web。
- 云端不可用只会影响远程访问，不会停止 Worker、取消 Run 或删除数据。
- LAN 访问默认开启（自动 TLS + 本机密码）；`-H 127.0.0.1` 可退回只监听本机。

### 可组合

- 不可变 Hero、Skills、MCP 工具、typed Artifact 和托管委托。
- 生信示例（`skills/bio-workspace`）展示如何把本地数据、shell 工具和 Agent Flow 组合起来。

## 架构

两个长期运行的 Go 进程，一个职责边界；Next.js 仅在构建时生成静态前端：

```
Browser → ennogate (Go, :45131) → ennoworker (Go, :0, loopback)
           守门人                     劳动者
           认证 / 代理 / 静态文件      SQLite / Agent Flow / 审批 / 工具 / Skill
```

Worker 是 Project、Session、Message、Run、Attention、审批、Hero/模型配置、
Workspace、Artifact 和委托状态的唯一权威。Web UI 只是同一套 Worker API 的客户端。

## 快速开始

```bash
make dev
```

打开 http://127.0.0.1:45131，首次访问会引导设置密码。`make dev` 会先生成静态前端，再由 ennogate 启动和认证 ennoworker。

## 安装与分发

Ennote 是开源项目（MIT），仓库公开；npm 包与运行时二进制均由 GitHub Actions 在打版本 tag 时自动构建发布。

```bash
npm install -g @seqyuan/ennote
ennote start
```

- npm 包（`@seqyuan/ennote`）只包含 CLI 脚本和编译后的静态前端（约 12 MB）。
- 首次 `ennote start` 时，CLI 会从公开的二进制仓库 [seqyuan/ennote-bin](https://github.com/seqyuan/ennote-bin) 的 GitHub Release 按当前平台/架构下载 Go 二进制（ennogate + ennoworker），缓存到 `~/.ennote/bin/`，后续启动不再下载。二进制放在公开仓库是有意的：私有仓库的 release 资产下载需要凭据，而 `npx` 首次运行没有。可用 `ENNOTE_RELEASES_BASE` 指向镜像。
- 支持平台：linux-x64 / linux-arm64。**Ennote 只做 Linux**（见 AGENTS.md「Platform Scope」）；
  macOS/Windows 不构建 Worker/gate/runner。未来的设备端 app 走中间服务器路径连接 Linux 上的 Worker。
- 发布流程：打版本 tag（`vX.Y.Z`）后，[release workflow](.github/workflows/release.yml) 运行测试、构建两个架构的 Linux 二进制、验证 npm 版本已生效，最后创建 GitHub Release。
- 验证下载的二进制：release 资产带 GitHub attestation，可用
  `gh attestation verify <file> --repo seqyuan/ennote-bin`（或 `--repo seqyuan/ennote`）核验来源。

### 审查 Agent Pack

`ennote pack inspect` 调用正在运行的 Worker 做只读审查：不安装、不执行、不验证签名、不写磁盘。

```bash
ennote pack inspect ~/Downloads/cell-qc.enpack      # 归档
ennote pack inspect ~/src/cell-qc                  # 目录包（需含 pack.yaml）
ennote pack inspect ~/Downloads/cell-qc.enpack --json      # 原始 inspect 结果
ennote pack inspect ~/Downloads/cell-qc.enpack --documents # 附带 flow/hero/skill 正文
```

输出包含 `manifestDigest`（`pack.yaml` 原始字节）和 `packDigest`（排序后的 payload 行，排除顶层 `pack.sig`）、Graph/Hero/Skill 摘要、能力信封与 warnings。Worker 未启动时命令直接失败并提示 `ennote start`，不做离线降级。

### 安装 / 列出 / 卸载 Agent Pack

安装同样只通过 loopback Worker 落盘，CLI 自己不做解析或写盘。

```bash
ennote pack install ~/Downloads/cell-qc.enpack --dry-run   # 只出计划，不写任何文件
ennote pack install ~/Downloads/cell-qc.enpack             # 正式安装（可传目录包）
ennote pack install ~/src/cell-qc --as-flow qc-review=cell-qc-review
ennote pack list                                          # 已安装 Pack 摘要
ennote pack remove seqyuan/cell-qc-review                 # 卸载
ennote pack remove seqyuan/cell-qc-review --force          # 覆盖本地编辑 / 共享 Hero 的拒绝
```

安装支持三种形态：Hero-only Pack（每个 Hero 变成 Worker 全局 Hero 并发布 revision）、以及 Graph Pack（未发布 revision 的 Graph draft + 其私有 Hero/Skill）。Graph Pack 安装为 `agents/graphs/<id>/graph.yaml`（内容为 FlowDefinition）；安装前用真实 `agentflow.Validator` 校验 check/fan-out/terminal/next。非空 `mcp`、非空 `requires` 仍会被明确拒绝并返回稳定错误码，不会降级安装。dry-run 恒返回计划（含 blockers），正式安装遇到 blocker/冲突返回 422。

安装后的 source 默认不可运行：需要 `POST /v1/graphs/{id}/publish` 发布 Graph revision，再由 Project GraphBinding 显式启用。安装器永远不会自动发布或自动启用。

### 从 role 升级到 hero

`role` 这一层已经整体改名为 `hero`（英雄）：类型、`/v1/global-heroes` 路径、`agents/heroes/` 目录、
冻结配置里的 `hero` 键，一律不再兼容旧名。升级后先跑一次迁移脚本，把旧装机搬到新名字上：

```bash
npm run migrate:to-heroes            # 预览（默认 dry-run，不写任何东西）
npm run migrate:to-heroes -- --apply # 执行：agents/roles -> agents/heroes、role.md -> hero.md、
                                     # 冻结 JSON 的键、messages.speaker_kind
```

脚本是幂等的，重复执行不会二次改动。`Message.role`（system/user/assistant/tool）不属于这次改名。

### 从 v0.1.x 升级

v0.1.x 的旧数据库（`data/ennote.db`）不再被读取，但也不会被删除：升级后首次启动会把它（含 `-wal`/`-shm`）原子移动到 `data/legacy-v1/` 并打印一条 `archived legacy V1 database` 警告。迁移完成后再次启动不会改动该归档。需要找回旧数据时，从 `data/legacy-v1/` 手动复制即可。

### 局域网访问

`ennote start` 默认面向局域网：绑定所有网卡、声明 `ENNOTE_ALLOW_LAN=1`，并在没有提供证书时由 gate 在 `~/.ennote/tls/` 生成自签证书（SAN 覆盖本机名与当前所有网卡 IP，临近到期或 IP 变化时自动重签），以 HTTPS 启动。

```bash
ennote start                 # 局域网 HTTPS，首启在终端里引导设密码
ennote start -H 127.0.0.1    # 只监听本机
ennote start -H 192.168.1.5  # 只开放这一块网卡
```

首次启动若还没有本机密码：有终端时直接提示输入并确认（8–72 字节，与 gate 一致）；没有终端（systemd、容器）则拒绝启动并提示先跑 `ennote passwd`。`--lan` 自 0.36.0 起是默认行为，保留为已废弃的空操作。

自签证书会让浏览器告警一次：继续访问，或把 `ennote.crt` 导入客户端信任库。注意默认开放的代价：认证只有一个共享密码，登录限流按客户端 IP 计，同网段设备可轮换源地址；不可信网络里请用 `-H 127.0.0.1`。

手工形态仍然可用：

```bash
# 推荐：TLS 终止在 ennogate，cookie 带 Secure
ENNOTE_HOSTNAME=0.0.0.0 ENNOTE_ALLOW_LAN=1 \
ENNOTE_TLS_CERT=/path/cert.pem ENNOTE_TLS_KEY=/path/key.pem ennogate

# 不推荐：显式接受明文风险（密码和 7 天 cookie 会明文过网）
ENNOTE_HOSTNAME=0.0.0.0 ENNOTE_ALLOW_LAN=1 ENNOTE_ALLOW_INSECURE_LAN=1 ennogate
```

非 loopback 地址在缺少 `ENNOTE_ALLOW_LAN=1` 时会拒绝启动；本机密码尚未设置时同样拒绝启动；缺少 TLS 且没有 `ENNOTE_ALLOW_INSECURE_LAN=1` 时也一样。

ennogate 对每个请求校验 `Host` 头（防 DNS rebinding），规则按「有没有密码」分两段：`localhost`、loopback 地址和任意 IP 字面量始终放行；**设密码之前**其它主机名返回 403，**设密码之后**任意主机名（含 `myhost.local` 这类 mDNS 名、反向代理域名）都可直接访问，不需要额外参数。

原因是 rebinding 能赢的只有「抢占未设密码的 `/setup`」和「借用受害者会话」：前者被「局域网必须先有密码」+「`/setup` 只接受 loopback 且只能设一次」堵死，后者从来不成立（cookie 按 host 归属、登录按 IP 限流、CSRF 仍比较 Origin 与 Host）。

`ENNOTE_GATE_ALLOWED_HOSTS`（逗号分隔）仍然被解析，只用于「还没设密码就想用主机名访问」这一种少数场景：

```bash
ENNOTE_GATE_ALLOWED_HOSTS=ennote.example ennogate
```

### 工作区目录范围

「新建工作区」的目录选择器只能浏览进程用户主目录，以及 `ENNOTE_HOST_ROOTS` 里显式列出的目录（按操作系统路径分隔符分隔，Unix 上是 `:`）。要访问挂在别处的数据盘，启动时声明它：

```bash
ENNOTE_HOST_ROOTS=/Volumes/data:/Volumes/project ennogate
```

每个条目必须是绝对路径，否则 Worker 拒绝启动；目录可以暂时不存在（例如稍后才挂载）。主目录始终可浏览，额外根只做扩展，不会替代它。选择器把这些根显示成一行可点击的切换条，路径栏里手输同样有效。

`ENNOTE_HOST_ROOTS` 同时约束项目创建：`POST /v1/projects` 的 `hostPath` 必须落在主目录或某个已声明的根内，否则返回 `403 host_directory_forbidden`（相对路径返回 `400 invalid_host_directory`）。软链绕不过去：路径在 symlink 解析之后会再判一次，建在主目录里的 `~/data -> /Volumes/data` 依旧被拒，而且不会出现在目录列表里。可行的是 bind mount 或这里显式声明根。

## 目录

```
ennoworker/
  cmd/ennogate/       BFF：认证、代理、静态文件
  cmd/ennoworker/     Agent 引擎、数据库、工具、沙箱
  internal/
    agent/            Go Agent Loop + steer/follow-up
    api/              ennoworker HTTP API + SSE
    config/           配置与环境变量
    domain/           领域类型和状态机
    events/           Durable EventWriter + 订阅 Hub
    graphrun/         Agent Flow 执行与恢复
    llm/              Provider 接口、OpenAI-compatible、fake
    runs/             Run Coordinator（并发、取消、恢复）
    skills/           Skill bundle 加载与 per-run 快照
    store/            SQLite、Repository
    tools/            文件/Shell/审批工具 + registry
    workspace/        Path jail、bubblewrap 沙箱
  sessionmigrations/  Session SQL 版本化迁移
  catalogmigrations/  Catalog 投影迁移
  usagemigrations/    Usage 投影迁移
app/                  Next.js 前端（React + SSE 消费）
contracts/            OpenAPI 3.1 契约
skills/               内置 Skill bundle
```

## 当前重点

- Agent Flow 的可观测性、恢复语义和实际采用，而不是继续扩张产品表面。
- Run 的可审计性、审批体验和本地留痕。
- 本地优先与沙箱边界（bwrap 网络隔离、SandboxNone 的凭据保护）。
- 生信作为参考工作流维护，不承诺 Warm Kernel、Notebook 或 Publication 工作台。

## 开发

```bash
make dev          # 启动 ennogate + ennoworker
make test-go      # Go 测试（go test ./...）
make test         # JS 测试
make lint         # ESLint + design token guard
make typecheck    # tsc --noEmit
make build        # 构建静态前端和本机 Go 产物
npm run test:e2e  # Playwright
npm run release:prepare   # 构建两个架构的 Linux 发布包并检查 tarball
npm run smoke:installed   # 安装临时 tarball 并验证双进程生命周期
```

CI 会在 Go 测试矩阵里额外运行 `-race`。
