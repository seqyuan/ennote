# 局域网与安全

默认情况下 Ennote 只监听 `127.0.0.1`，只有本机能访问。这一页讲清楚怎么安全地放开，以及放开之后
哪些东西会变成你的责任。

## 默认形态

```
浏览器 ──HTTP──> ennogate (127.0.0.1:45131) ──HTTP──> ennoworker (loopback)
                 · 校验密码、下发 cookie              · 唯一的业务权威
                 · 托管静态界面                      · 从不监听公网
```

Worker **永远只监听 loopback**，这是硬性约束：它不参与任何账号、Token 或云端逻辑，
所以云端出问题不会影响它。

## 让局域网能访问

先设本机密码——非 loopback 绑定要求它已经存在：

```bash
ennote passwd    # 或先以 loopback 启动，在浏览器 /setup 里设置
```

然后一个参数就够：

```bash
ennote start --lan
```

`--lan` 替你把三道闸门一次满足：绑定所有网卡（`0.0.0.0`）、声明 `ENNOTE_ALLOW_LAN=1`、
在你没有提供证书时让 gate 在 `~/.ennote/tls/` 生成自签证书并以 HTTPS 启动。
只想开放某一块网卡：`ennote start --lan -H 192.168.1.5`。

三道闸门本身，缺一不可：

1. `ENNOTE_ALLOW_LAN=1` —— 绑定非 loopback 地址必须显式声明，否则**拒绝启动**
2. 本机密码已设置 —— `~/.ennote/config/auth.json` 不存在时同样**拒绝启动**。未设密码的安装是
   DNS rebinding 唯一还能抢走的东西，所以这一步被前置到绑定之前
3. TLS —— 没有证书时必须同时设 `ENNOTE_ALLOW_INSECURE_LAN=1` 才会启动（明文意味着密码和
   7 天 cookie 会明文过网，只建议在可信网络里临时这样用）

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

- [ ] 先设本机密码（`ennote passwd`），再开放局域网
- [ ] 用 TLS，别用 `ENNOTE_ALLOW_INSECURE_LAN`
- [ ] 确认路由器没有把 45131 端口映射到公网——Ennote 不是为公网暴露设计的
- [ ] 定期看一眼 `~/.ennote/logs/ennote.log`
