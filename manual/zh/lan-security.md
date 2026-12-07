# 局域网与安全

`ennote start` 默认就面向局域网：绑定所有网卡、自动 TLS、以本机密码为唯一边界。这一页讲清楚
默认形态暴露了什么、怎么退回只监听本机，以及哪些东西是你的责任。

## 默认形态

```
同网段浏览器 ──HTTPS──> ennogate (0.0.0.0:45131) ──HTTP──> ennoworker (loopback)
                        · 校验密码、下发 cookie           · 唯一的业务权威
                        · 托管静态界面                   · 从不监听公网
```

Worker **永远只监听 loopback**，这是硬性约束：它不参与任何账号、Token 或云端逻辑，
所以云端出问题不会影响它。

!!! warning "默认开放的代价"
    认证只有**一个共享密码**（最小 8 字节），登录限流是每 IP 5 次失败锁 15 分钟；同网段设备
    可以轮换源地址绕过它。Worker 带写文件与 shell 工具，所以请用一个足够强的密码，并确认
    路由器没有把 45131 映射到公网。在不可信网络（酒店、会场、访客 Wi-Fi）里请退回 loopback。

## 首次启动会引导设密码

`ennote start` 发现还没有本机密码时：

- **有终端（TTY）**：直接提示输入并确认（**输入不回显**），写入 `~/.ennote/config/auth.json`（`0600`），然后继续启动
- **没有终端**（systemd、容器）：拒绝启动并提示先跑 `ennote passwd`，或先 `-H 127.0.0.1`
  在浏览器里完成设置

密码界限与 gate 一致：8–72 字节（按字节计，bcrypt 在 72 字节截断）。

## 只监听本机 / 只开放一块网卡

```bash
ennote start -H 127.0.0.1      # 回到 loopback，只有本机能访问
ennote start -H 192.168.1.5    # 只开放这一块网卡
```

`--lan` 自 0.36.0 起就是默认行为，保留为已废弃的空操作，旧脚本不会因此报错。

## 三道闸门（默认已替你满足）

1. `ENNOTE_ALLOW_LAN=1` —— 绑定非 loopback 地址必须显式声明，否则**拒绝启动**。CLI 默认替你设；
   直接跑 `ennogate` 时仍需自己声明
2. 本机密码已设置 —— `~/.ennote/config/auth.json` 不存在时同样**拒绝启动**（首启引导见上）。
   未设密码的安装是 DNS rebinding 唯一还能抢走的东西，所以这一步被前置到绑定之前
3. TLS —— 默认自动生成证书；没有证书且不想生成时，必须同时设 `ENNOTE_ALLOW_INSECURE_LAN=1`
   才会以明文启动（密码和 7 天 cookie 会明文过网，只建议在可信网络里临时这样用）

手工形态（自带证书、反向代理终止 TLS，或明确接受明文）仍然可用：

```bash
ENNOTE_HOSTNAME=0.0.0.0 ENNOTE_ALLOW_LAN=1 \
ENNOTE_TLS_CERT=/path/cert.pem ENNOTE_TLS_KEY=/path/key.pem \
ennote start
```

### 自动生成的证书

- 位置：`~/.ennote/tls/ennote.crt` 与 `ennote.key`（私钥 `0600`，目录 `0700`）
- SAN 覆盖 `localhost`、本机主机名及其 `.local` 拼写、`127.0.0.1`/`::1`，以及当前所有网卡 IP
- 临近到期（30 天内）、文件损坏，或本机 IP 变了而证书没覆盖时，下次启动自动重签；否则复用
- 自签意味着浏览器第一次会告警（“不受信任的颁发者”）：点继续访问，或把 `ennote.crt`
  导入客户端的信任库。加密本身不受影响，cookie 依旧带 `Secure`
- 显式设了 `ENNOTE_TLS_CERT`/`ENNOTE_TLS_KEY` 时永远用你的证书，不会生成也不会覆盖

## Host 校验：设密码前严格，设密码后放开

每个请求都会检查 `Host` 头，防止 DNS rebinding：攻击者可以让自己的域名解析到 `127.0.0.1`，
再用一个网页对你的浏览器发请求。规则按「有没有密码」分两段：

- **IP 字面量永远放行**：`http://192.168.1.5:45131` 可以
- **loopback 名放行**：`localhost`、`127.0.0.1`、`[::1]`
- **设密码之前**，其它主机名一律 403；确实需要时可以用 `ENNOTE_GATE_ALLOWED_HOSTS` 追加放行
- **设密码之后**，任意主机名都能用，不需要任何额外参数：

```bash
# 设过密码后，这样就够了
ENNOTE_HOSTNAME=0.0.0.0 ENNOTE_ALLOW_LAN=1 \
ENNOTE_TLS_CERT=/path/cert.pem ENNOTE_TLS_KEY=/path/key.pem \
ennote start
# 然后 http://myhost.local:45131 直接可用
```

为什么设密码后可以放开：rebinding 能赢的只有两件事——抢占还没设密码的 `/setup`，以及借用受害者
的会话。前者已经被「局域网必须先有密码」和「`/setup` 只接受 loopback、且只能设一次」堵死；后者
从来不成立：会话 cookie 按 host 归属，rebind 后的源一个也拿不到，登录按客户端 IP 限流，CSRF 仍然
比较 Origin 与 Host。剩下的只是一个攻击者本来就能用 IP 打开的登录页。

!!! note "0.6.0 的白名单要求已经放宽"
    以前用 `http://myhost.local:45131` 访问必须把主机名写进 `ENNOTE_GATE_ALLOWED_HOSTS`，否则 403。
    现在只要设过本机密码就可以直接访问。该变量仍然被解析，只服务于「还没设密码就想用主机名」
    这一种少数场景。

## 凭据与密钥

- Provider 的 API Key 存在 `~/.ennote/config/`，文件权限 `0600`，不会出现在日志里
- 本机界面密码用 bcrypt 存储
- 会话 cookie 在 TLS 下带 `Secure`
- 登录会话存在 `~/.ennote/config/sessions-<端口>.json`（`0600`），重启 gate 不用重新登录；
  文件里只有以密码哈希为密钥的 HMAC 摘要，没有可直接重放的 token
- 换密码会让所有浏览器掉登录：`ennote passwd`、`ennote passwd --reset` 与手工删掉 `auth.json`
  都一样。即使重设成同一个密码也会掉（bcrypt 每次用新 salt）。
  已经建立的长连接（SSE 事件流）不会被中断，直到它自己断开
- 所有抓取外部 URL 的工具都会拒绝私有网段、链路本地地址与云元数据地址

## 文件与产物

- 写入的工具调用只能落在 Project 工作区内（工作区根经过规范化，符号链接不能把你带出去）
- `~/.ennote` 被视为受保护路径：降级模式下 shell 命令引用它会被拒绝
- Artifact 与 spill 文件权限 `0600`

## 云端是可选件

Ennote 可以在完全离线的环境里长期使用。远程访问、账号、Relay 都是可选的：它们不可用时，
本机的启动、计算、持久化与局域网访问都不受影响。这是设计约束，不是尽力而为。

## 清单：把 Ennote 暴露到局域网前

- [ ] 用一个足够强的本机密码（共享口令是局域网的唯一边界）
- [ ] 用 TLS，别用 `ENNOTE_ALLOW_INSECURE_LAN`
- [ ] 不可信网络里退回 loopback：`ennote start -H 127.0.0.1`
- [ ] 确认路由器没有把 45131 端口映射到公网——Ennote 不是为公网暴露设计的
- [ ] 定期看一眼 `~/.ennote/logs/ennote.log`
