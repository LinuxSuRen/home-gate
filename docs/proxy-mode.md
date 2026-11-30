# 代理模式（形态 A：单隧道 Hub）

让家庭内网的 home-gate 及其背后的应用，在没有公网 IP / 不做端口映射的情况下，从外网按 `Host`（域名或 IP，可带端口）访问。

## 架构

```
浏览器 ──HTTPS──▶ [relay 公网网关]  115.190.122.223:7990
                      │  一条出站 WSS 隧道（由家里主动建立）
                      │  /              → 只读路由卡片页（relay 自身）
                      │  /oauth2/...     → target=self（OIDC 流程）
                      │  /media/...      → http://192.168.1.10:8096（去掉 /media 前缀）
                      │  /download/...   → http://192.168.1.11:5000
                      ▼
        [家里的 home-gate：portal + agent]
```

- **portal**：现有 home-gate 全部能力（OIDC IdP、门户、DCR、用户/组）。
- **agent**：portal 进程内的出站隧道客户端，按 SQLite 中的路由表注册多个域名。
- **relay**：只做 TLS 终止 + Host 路由 + 隧道转发，不访问用户数据，重启后 agent 自动重连。

同一个二进制通过 `-role` 切换角色；不需要额外软件。

## 前置条件

1. 一个公网可达的落地点（最低配云服务器 / 已有机器均可；也可先用 Cloudflare Tunnel 过渡）。
2. 一个可控域名和证书，建议 `*.example.com` 通配 DNS + 通配证书，这样新增应用无需改 DNS。
3. 家里应用与 home-gate 在同一内网，home-gate 能直连其上游地址。

## 配置步骤

### 1. 启动 relay（公网）

```bash
./home-gate -role=relay -addr :443 \
  -register-token '<32字节以上随机字符串>' \
  -allowed-hosts gate.example.com,media.example.com,download.example.com \
  -cert /etc/letsencrypt/live/example.com/fullchain.pem \
  -key  /etc/letsencrypt/live/example.com/privkey.pem
```

- `-allowed-hosts` 是 host 白名单，可写域名或 `IP:端口`；留空则不限制（仍要求注册令牌）。
- `-extra-addrs :7991,:7992` 可让 relay 额外监听多个端口，共用同一 handler，用端口区分不同服务。
- 不提供 `-cert/-key` 时监听明文 HTTP，可置于 Caddy/nginx 之后。
- `GET /healthz` 返回 `{"status":"ok"}`。

无域名、只有一个公网 IP 时的最小示例：

```bash
./home-gate -role=relay -addr :7990 -extra-addrs :7991,:7992 \
  -register-token '<随机密钥>' \
  -allowed-hosts 115.190.122.223:7990,115.190.122.223:7991,115.190.122.223:7992
```

### 2. 在门户配置路由

管理后台 →「代理路由」→ 新建路由：

| 字段 | 示例 | 说明 |
|---|---|---|
| 对外域名 | `115.190.122.223:7990` | 不含协议和通配符；写端口时只匹配该端口，不写端口则匹配该域名的所有端口 |
| 路径前缀 | `/media` | 可留空表示根路径（匹配该域名的全部路径）；多个服务共用同一 IP+端口时靠它区分 |
| 内网上游 | `http://192.168.1.10:8096` | 可带路径前缀；`self` 表示门户自身 |
| 备注 | `影音` | 公网只读卡片页的标题，不会暴露内网上游地址 |
| 关联客户端 | `my-media` | 可选，关联 DCR 注册的 OIDC 客户端，便于管理 |
| 状态 | 启用 | 停用的路由不会注册到 relay |

> 上游地址请用 IP 或可经 DNS 解析的域名，**不要用 `xxx.local` 这类 mDNS 名字**：home-gate 是静态编译（`CGO_ENABLED=0`），Go 内置 DNS 解析器不读 mDNS/NSS，会直接向 `/etc/resolv.conf` 里的 DNS 服务器查询并失败。跑在 Pi 本机上的服务直接写 `http://127.0.0.1:端口`。

公网首页 `http://115.190.122.223:7990/` 是 relay 自带的**只读路由卡片页**，只展示带路径前缀的路由，不放行门户首页或管理后台。OIDC 流程需要保留一条 `115.190.122.223:7990`（路径留空）→ `self` 的根路由，`/.well-known/*`、`/oauth2/*`、`/api/auth/*` 等会继续走门户；公网管理 API `/api/admin/*` 一律返回 403，前端管理入口也会被隐藏。

匹配优先级：先按**精确 `host:port`**，在同一 host 下取**最长路径前缀**；都没有再回退到不带端口的 host。例如 `/media/api/v1` 优先命中 `/media/api`，再命中 `/media`。命中后前缀会从请求路径中**去掉**（`/media/foo` → 上游 `/foo`）。

### 3. 启动门户 + agent（家里）

```bash
./home-gate -role=portal -addr :8080 -data ./data \
  -issuer http://115.190.122.223:7990 \
  -issuer-aliases http://raspberrypi.local \
  -relay-url ws://115.190.122.223:7990/_gate/tunnel \
  -register-token '<与 relay 一致>' \
  -agent-id home-gate
```

`-issuer` **必须显式设置**为外网门户地址，否则 OIDC 发现文档、JWT `iss`、飞书回调等会使用内网地址，SSO 会失败。

如果内网用户也需要用局域网地址完成 SSO（例如应用配置的是 `http://raspberrypi.local`），用 `-issuer-aliases` 登记这些地址（多个用逗号分隔）。服务会按请求的 `Host` 命中别名：本地请求返回本地 issuer 并签发对应 `iss`，公网请求仍返回主 issuer；未登记的 Host 一律回落到主 issuer，避免任意 Host 污染 `iss`。OIDC 客户端仍需在各自 issuer 下注册自己的 `redirect_uris`。

路由变更由 agent 每 25 秒重发一次完整路由表同步到 relay，最多 25 秒生效；断线后指数退避重连（最长 30 秒）。

## 安装为 Linux 服务

同一个二进制提供 `install-service` 子命令，自动复制二进制、生成 systemd unit、执行 `daemon-reload` / `enable` / `start`（需 root）：

```bash
# 公网 relay
sudo ./home-gate install-service -name home-gate-relay \
  -workdir /opt/home-gate \
  -role=relay -addr :7990 -extra-addrs :7991,:7992 -register-token 1234

# 家里 portal + agent
sudo ./home-gate install-service -name home-gate-portal \
  -workdir /opt/home-gate \
  -role=portal -data /var/lib/home-gate -issuer http://115.190.122.223:7990 \
  -issuer-aliases http://raspberrypi.local \
  -relay-url ws://115.190.122.223:7990/_gate/tunnel -register-token 1234
```

安装选项放在子命令后、`home-gate` 自己的参数前；不认识的选项（如 `-role`、`-addr`）会原样写入 `ExecStart`。常用选项：

- `-name`：服务名，默认 `home-gate`
- `-user`：运行用户，默认当前用户
- `-workdir`：工作目录，默认当前目录；使用相对 `-data` 时务必显式设置
- `-bin-dir` / `-unit-dir`：二进制与 unit 目录，默认 `/usr/local/bin`、`/etc/systemd/system`
- `-no-start`：只启用，不立即启动
- `-no-copy`：不复制二进制，直接引用当前可执行文件
- `-force`：覆盖已存在的 unit 文件
- `-dry-run`：只打印 unit 与 systemctl 命令，不写文件

查看状态与日志：

```bash
systemctl status home-gate-relay.service
journalctl -u home-gate-relay.service -f
```

## 应用接入

应用照常通过 DCR 接入 home-gate（见 [onboarding.md](onboarding.md)），注意：

- `redirect_uris` 必须注册外网域名，例如 `https://media.example.com/oauth/callback`；
- `portal_url` 建议填外网地址，门户卡片跳转才正确；
- 网关会原样透传 `Host / Origin / Referer` 与 query，不破坏 PKCE 与 `state`；
- 应用的 `gate_session` cookie 只属于 `gate.example.com`，不会泄漏给其他域名，但授权端点在 gate 域能读到，SSO 静默放行照常工作。

## 安全说明

- 注册令牌在 relay 侧静态配置，隧道握手时校验；agent 不在日志中打印令牌。
- relay 只转发已注册域名，未知 Host 返回 502，不会被当成开放代理。
- relay 清洗浏览器传入的 `X-Forwarded-*`，自行注入可信的 `X-Forwarded-For/Proto/Host`。
- 上游地址由家庭侧管理，relay 不主动发起对外连接。
- v1 采用完整缓冲的请求/响应，单帧上限 64 MiB、请求体上限 32 MiB、单次请求超时 60 秒；大文件与 WebSocket 流式为后续增强项。

## 排障

| 现象 | 排查 |
|---|---|
| 502 `no active backend for host` | 该域名未在管理台配置、未启用，或 agent 未连上 relay |
| 502 `tunnel disconnected` | 家里服务/网络中断，看 agent 日志重连 |
| OIDC 回调地址错误 | 检查 `-issuer` 是否等于外网门户地址；检查 DCR 的 `redirect_uris` 是否为外网域名 |
| 登录后跳回内网地址 | 同上，并确认 relay 透传了原始 `Host` |
| 路由改了不生效 | 等待 25 秒心跳同步，或重启 agent |

## 已知限制

- 仅支持 HTTP/HTTPS 请求；WebSocket 与流式响应（如大文件分片、SSE）尚未支持。
- 所有流量都经过 relay，高清串流等大流量场景建议后续做 IPv6/P2P 旁路。
- relay 终止 TLS，能看到明文 HTTP；如需端到端加密，后续可加 mTLS / SNI 透传。
