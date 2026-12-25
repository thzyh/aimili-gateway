# Aimili Gateway 项目协作约定

## 1. 项目定位与主干架构
- `main` 为唯一正式开发与发布主干分支。
- 系统采用**纯 Go 单二进制引擎**架构：内嵌 `bclswl0827/govpn`（SoftEther TLS / OpenVPN 双协议出口池）、薄嵌入 `sing-box` 入站（VLESS REALITY / Hysteria2 / VLESS+WS / SOCKS5H）、Go 原生 `autocert` HTTPS、SQLite WAL 存储、原生三端订阅、7 源 IP 深度体检与内嵌 Vue 3 前端控制台。
- 目标运行环境优先适配 **512 MiB / 1 vCPU Linux VPS**，零 root 运行（仅授予 `CAP_NET_BIND_SERVICE`），严禁重新引入 `3x-ui`、`Caddy`、外部 `OpenVPN` 进程或 `Python` 运行时。

## 2. 关键开发红线
- **编译标签**：后端测试与编译必须携带 `-tags with_quic,with_utls`（确保 Hysteria2 QUIC 与 REALITY uTLS 正常编入）。
- **前端构建嵌入**：修改 `web/` 后必须执行 `npm run test && npm run build`，构建产物输出至 `internal/webassets/dist`（被 `go:embed` 打包进单二进制）。
- **数据库兼容**：只允许追加新的顺序编号 SQLite 迁移文件（`internal/store/migrations/0xx_*.sql`），不得破坏既有表结构或删除历史迁移。
- **在线更新契约**：GitHub Release 资产必须为裸 ELF 文件（`aimili-gateway-v2-linux-amd64`、`aimili-gateway-v2-linux-arm64`）及标准 `SHA256SUMS`，版本 ldflags 键名固定为 `main.buildVersion`、`main.buildCommit`、`main.buildTime`。
- **公开仓库脱敏**：严禁在代码、测试、脚本或文档中提交个人真实 VPS IP、私人域名、密码、Cookie、订阅链接或 API Key 明文。

## 3. 常用验证命令
- 前端：`cd web && npm run test && npm run build`
- 后端：`go test -tags with_quic,with_utls ./...`
- 部署脚本语法：`bash -n deploy/vps/install.sh`
- 发布新版本：通过验证合入 `main` 后，经用户确认再推送 `v2.x.y` Tag 触发 `.github/workflows/release.yml` 自动发版。
