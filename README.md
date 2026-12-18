# home-gate

<p align="center">
  <img src="web/public/logo.svg" width="120" alt="home-gate logo" />
</p>

[![CI](https://github.com/linuxsuren/home-gate/actions/workflows/ci.yml/badge.svg)](https://github.com/linuxsuren/home-gate/actions/workflows/ci.yml)
[![Release](https://github.com/linuxsuren/home-gate/actions/workflows/release.yml/badge.svg)](https://github.com/linuxsuren/home-gate/actions/workflows/release.yml)
[![License](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)

面向**家庭与小型团队**的自托管统一门户与身份提供方（IdP）：基于 **OAuth 2.0 动态客户端注册（DCR, RFC 7591/7592）**，为自托管服务（家庭影音、下载站、相册、NAS 面板，或小团队内部的工具站点）提供**单点登录（SSO）**与统一入口。

一台 NAS、一台迷你主机甚至树莓派即可运行：Go 单二进制内嵌前端，SQLite 存数据，无需外部依赖。

- **后端**：Golang（标准库 net/http + GORM + 纯 Go SQLite，无 CGO，单二进制）
- **前端**：Vue 3 + Vite + Element Plus，构建产物经 `go:embed` 嵌入二进制
- **协议**：OAuth 2.0 授权码 + PKCE、refresh token（轮换）、OIDC 发现、JWKS（Ed25519）、RP-initiated logout、受保护 DCR
- **身份源**：本地账号（初始 admin 兜底运维）+ 飞书 / GitHub 上游联邦登录（可选）
- **角色**：门户统一用户组（admin / operate / view 及自定义），经 `groups` 声明下发，各应用按映射换算本地角色
- **匿名入口**：门户首页不强制登录，访客可浏览管理员标记为「公开」的链接；登录按钮位于右上角
- **HTTPS**：管理后台可开启自签名 HTTPS，HTTP 自动跳转到 HTTPS，证书由程序自动生成
- **人脸登录**：可选对接 face-recognition-server，普通用户可自行录入人脸并刷脸登录

## 快速开始

```bash
cd web && npm install && npm run build && cd ..   # 构建前端
go build -o home-gate .
./home-gate -addr :8080 -data ./data
# 浏览器打开 http://localhost:8080
# 初始账号: admin / admin123 （首次登录必须修改密码）
```

Docker 部署：

```bash
docker compose up -d --build
```

或直接使用发布的容器镜像：

```bash
docker run -d -p 8080:8080 -v ./data:/data ghcr.io/linuxsuren/home-gate:latest
```

生产部署建议通过反向代理暴露 HTTPS，并显式指定外部地址：

```bash
./home-gate -addr :8080 -issuer https://gate.example.com -data ./data
```

### 升级与自更新

- 管理后台「设置 → 版本与更新」支持检查 GitHub 最新 Release 并一键升级（仅二进制部署；容器部署请更新镜像）。
- 下载强制校验 Release 附带的 `.sha256` 文件，且仅接受 GitHub 官方域名的下载地址；升级异常时自动回滚 `.old` 备份。
- `GET /api/version` 为公开端点，会暴露当前版本号与运行平台（自托管场景可接受）；如需隐藏，请在反向代理层限制该路径。
- systemd 部署时升级会通过 `systemctl restart` 重启服务（fork 出的子进程会脱离 cgroup 监管）；dev/源码构建拒绝自更新。

### 匿名公开入口

- 未登录访客访问门户首页时只展示「公开」链接（管理后台 → 链接管理 → 公开开关），其余链接与 OAuth 应用需登录后可见。
- 登录入口在页面右上角；OAuth 授权等需要身份的流程仍会跳转 `/login?next=…`，登录后回到原地址。

### GitHub 登录（设备码 / OAuth 回调）

管理后台「设置 → GitHub 登录」支持两种上游模式：

- **设备码（默认，适合局域网 / CLI）**：不需要公网回调地址。登录页点击「使用 GitHub 登录」后展示一次性代码，
  在任意设备的浏览器打开 `github.com/login/device` 输入代码即可完成登录；服务端只需能出网访问 `github.com`。
- **OAuth 回调（适合公网部署）**：把设置页展示的回调地址填入 GitHub OAuth App 的 Authorization callback URL。

配置步骤：

1. GitHub → Settings → Developer settings → OAuth Apps 新建或编辑应用；
2. 设备码模式必须在应用设置中勾选 **Enable Device Flow**；
3. 把 Client ID（OAuth 回调模式还需要 Client Secret）填入门户设置页并保存。

首次 GitHub 登录会按 GitHub 数字 ID 自动开户并加入 `view` 组，管理员可在用户管理中调整组；账号禁用后无法再次登录。

### HTTP 代理

管理后台「设置 → HTTP 代理」可配置 home-gate **服务端出站请求**使用的 HTTP/HTTPS 代理，适用于 GitHub / 飞书上游登录、版本检查等场景：

- 支持代理地址 + 可选用户名/密码；代理地址留空并保存即停用；
- 未配置时沿用系统 `HTTP_PROXY` / `HTTPS_PROXY` 环境变量；
- 只影响服务端出站请求，浏览器访问门户不经过该代理；
- 代理密码不会通过设置接口回传。

### HTTPS（自签名证书）

管理后台「设置 → HTTPS」可开启 HTTPS：

- 关闭时保持当前 HTTP 监听；
- 开启后，原 HTTP 端口只负责 301 跳转到 `https://<host>:8443`（端口可配置）；
- 证书由 home-gate 在数据目录 `tls/` 下自动生成，包含 localhost、主机名、本机网卡 IP 和 `-issuer` 主机名；
- 首次访问需要手动信任自签名证书；浏览器摄像头也要求 HTTPS，所以人脸登录建议在开启 HTTPS 后使用；
- 修改开关或端口后需要重启 home-gate 服务生效。

### 人脸识别登录

可选对接 [face-recognition-server](https://github.com/LinuxSuRen/face-recognition-server) 的对外 API：

1. 在 face-recognition-server 的「系统管理 → 对外接口令牌」创建包含 `identify` 和 `enroll` scope 的令牌；
2. 在 home-gate「设置 → 人脸识别登录」填写服务地址和 Token，按需调整相似度阈值与区分度；
3. 普通用户登录后，从右上角菜单「我的人脸」采集 1～3 张照片，数据会发送到人脸服务保存；
4. 登录页勾选启用后会出现「刷脸登录」，使用 1:N 识别，无需用户名。

说明：

- 管理员账号禁止刷脸和录入人脸，必须使用密码登录；
- home-gate 不保存人脸图片，只做转发；图片保存在 face-recognition-server；
- 当前版本使用单张图片识别，未启用活体检测，建议仅在可信局域网内开启，并保留密码登录作为兜底。

## 接入一个系统（应用视角）

1. 管理员在「管理后台 → 注册令牌」签发一个 initial access token。
2. 用它调用 DCR 注册客户端（secret 仅返回一次）：

```bash
curl -X POST https://gate.example.com/oauth2/register \
  -H "Authorization: Bearer <initial-access-token>" \
  -H "Content-Type: application/json" \
  -d '{
    "client_name": "my-media",
    "redirect_uris": ["https://media.example.com/oauth/callback"],
    "token_endpoint_auth_method": "client_secret_basic",
    "scope": "openid profile email offline_access",
    "portal_url": "https://media.example.com",
    "groups_map": {"admin": "admin", "operate": "operate", "view": "view"}
  }'
```

3. 应用侧配置 OAuth 提供方：
   - Provider：custom，Issuer：`https://gate.example.com`（自动发现端点）
   - Client ID / Secret：DCR 返回值；回调地址同注册的 `redirect_uris`
4. 登录体验：用户在门户登录后，进入应用点「使用门户登录」→ gate 检测到已有会话 → 免登录直接放行（SSO）。

### 角色映射

- 用户组在门户统一维护（admin / operate / view 及自定义组）。
- 登录时随 `groups` 声明下发给应用，应用按注册时配置的 `groups_map` 换算本地角色。

## 端点一览

| 端点 | 说明 |
|---|---|
| `GET /.well-known/openid-configuration` | OIDC 发现 |
| `GET /.well-known/jwks.json` | Ed25519 公钥 |
| `GET/POST /oauth2/authorize` | 授权端点（会话存在即静默放行） |
| `POST /oauth2/token` | 授权码 / 刷新令牌 |
| `GET/POST /oauth2/userinfo` | 用户声明（sub/name/email/groups） |
| `GET /oauth2/logout` | RP-initiated logout |
| `POST /oauth2/register`（RFC 7591） | 受保护 DCR 注册 |
| `GET/PUT/DELETE /oauth2/register/{client_id}`（RFC 7592） | 客户端管理 |

## 文档

- [设计方案](docs/design.md)
- [应用接入指南](docs/onboarding.md)
- [代理模式（单隧道 Hub，暴露门户及背后的应用）](docs/proxy-mode.md)

## Contributing

欢迎通过 Issue 与 Pull Request 贡献。提交 PR 前请先阅读 [贡献指南](https://github.com/linuxsuren/open-source-best-practice)。

## License

[Apache-2.0](LICENSE)
