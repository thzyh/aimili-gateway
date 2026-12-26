# Aimili Gateway 项目协作约定

## 1. 项目定位与主干架构
- `main` 为唯一正式开发与发布主干分支。
- 系统采用**纯 Go 单二进制引擎**架构：内嵌 `bclswl0827/govpn`（SoftEther TLS / OpenVPN 双协议出口池）、薄嵌入 `sing-box` 入站（VLESS REALITY / Hysteria2 / VLESS+WS / SOCKS5H）、Go 原生 `autocert` HTTPS、SQLite WAL 存储、原生三端订阅、7 源 IP 深度体检与内嵌 Vue 3 前端控制台。
- 目标运行环境优先适配 **512 MiB / 1 vCPU Linux VPS**，零 root 运行（仅授予 `CAP_NET_BIND_SERVICE`），严禁重新引入 `3x-ui`、`Caddy`、外部 `OpenVPN` 进程或 `Python` 运行时。

## 2. 核心产品与工程防回退红线
- **编译标签**：后端测试与编译必须携带 `-tags with_quic,with_utls`（确保 Hysteria2 QUIC 与 REALITY uTLS 正常编入）。
- **前端构建嵌入**：修改 `web/` 后必须执行 `npm run test && npm run build`（Windows PowerShell 使用 `npm.cmd`），构建产物输出至 `internal/webassets/dist`（被 `go:embed` 打包进单二进制）。
- **前端交互规范**：全站界面与提示文案统一使用**简体中文**，不出现 "V2" 字样与 `#` 槽位前缀（使用 `出口 1`），节点国家带国旗图标，同排控件保持上下对齐对称；所有测速/操作提示条均支持手动点 `×` 关闭且 8 秒无操作自动收起。
- **单订阅与 Cloudflare CDN 契约**：
  - 始终保持**单一订阅链接** `/sub/{token}`：未启用 CF 优选时输出 4 条直连节点；启用 CF 优选后在同一订阅中追加 4 条 `VLESS + WS + TLS` 优选节点（共 8 条）。
  - `VLESS + WS + TLS` 订阅参数必须显式携带 `alpn=http/1.1`（防止客户端与 CF 协商 HTTP/2 导致 WebSocket 握手失败）。
  - Cloudflare 免费 CDN 仅支持 TCP HTTP/HTTPS（`VLESS+WS`），**不支持** Hysteria2（UDP/QUIC）；部分 CF 官方网段（如 `173.245.*`、`162.159.*`、`108.162.*`、`198.41.*`、`172.64.*`、`104.16.*`、`104.19.*`）会对免费区自定义域名返回 `HTTP 403 / error code: 1034`，优选 IP 筛选与校验必须规避该类受限 IP。
- **三层裸 IP 封堵与安全基线**：
  - 配置控制面域名后，必须同时保持：① TLS 握手 SNI 拦截（且自签回退证书绝不写入控制面域名 SAN）；② HTTP 80 非 ACME 请求返回 `404`；③ HTTP `Host` 校验（裸 IP 返回 `404`，`CFDomain` 仅放行 `/ws/*`），同时放行 `127.0.0.1` 回环探活与未配置域名时的首次 IP 访问。
  - 登录接口必须保留 Argon2id 并发信号量（`cap=1` 防 512 MiB VPS OOM）、每 IP 失败限流、同源 CSRF 校验、1 MiB 请求体上限、仅信任回环与 Cloudflare 官方 15 网段的代理头，以及修改管理员密码后自动删除 `initial-admin.txt`。
- **出口稳态与候选池留存**：
  - 活跃槽位默认追求长期稳定（持久化原位恢复 + 温和防老化检查），不无故频繁切换出口 IP；界面区分真实公网出口 IP（`exit_ip`）与拨号入口 IP（`ip`）。
  - 候选池裁切（`TrimAndRankCandidatesWithProtected`）必须保证：`收藏节点` → `定向补充新探测节点` → `国家多样性保底（每国至少 1 条）` → `住宅优先回填`；`RefreshCountry` 必须返回裁切后实际留存的 `keptCount`。
- **数据库兼容**：只允许追加新的顺序编号 SQLite 迁移文件（`internal/store/migrations/0xx_*.sql`），不得破坏既有表结构或删除历史迁移。
- **在线更新契约**：GitHub Release 资产必须为裸 ELF 文件（`aimili-gateway-v2-linux-amd64`、`aimili-gateway-v2-linux-arm64`）及标准 `SHA256SUMS`，版本 ldflags 键名固定为 `main.buildVersion`、`main.buildCommit`、`main.buildTime`。
- **公开仓库脱敏**：严禁在代码、测试、脚本或文档中提交个人真实 VPS IP、私人域名、密码、Cookie、订阅链接、UUID 或 API Key 明文。

## 3. 常用验证与构建命令
- 前端：`cd web && npm run test && npm run build`（Windows PowerShell 使用 `npm.cmd`）
- 后端：`go test -tags with_quic,with_utls ./...`（本机未装 Go 时可使用 Docker `golang:1.26-alpine` 挂载仓库与 Go 缓存目录执行）
- 部署脚本语法：`bash -n deploy/vps/install.sh`
- 发布新版本：通过验证合入 `main` 后，经用户确认再推送 `v2.x.y` Tag 触发 `.github/workflows/release.yml` 自动发版。
