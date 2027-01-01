# Aimili Gateway 项目协作约定

## 1. 项目定位与主干架构
- `main` 为唯一正式开发与发布主干分支。
- 系统采用**纯 Go 单二进制引擎**架构：内嵌 `bclswl0827/govpn`（SoftEther TLS / OpenVPN 双协议出口池）、薄嵌入 `sing-box` 入站（VLESS REALITY / Hysteria2 / VLESS+WS / SOCKS5H）、Go 原生 `autocert` HTTPS、SQLite WAL 存储、原生三端订阅（含 `Subscription-Userinfo` / `Profile-Title` 与 UA 自动识别）、多源并发 + 异地隧道抽样候选池、VPS 真实流量与官方 API 配额跟踪、多源 IP 深度体检与内嵌 Vue 3 前端控制台。
- 目标运行环境优先适配 **512 MiB / 1 vCPU / 5~10 GB 硬盘 Linux VPS**，零 root 运行（仅授予 `CAP_NET_BIND_SERVICE`），严禁重新引入 `3x-ui`、`Caddy`、外部 `OpenVPN` 进程或 `Python` 运行时。

## 2. 核心产品与工程防回退红线

### 2.1 编译、嵌入与部署硬约束
- **编译标签不可省略（零例外）**：所有后端测试、本地交叉编译与手动热更部署**必须**携带 `-tags with_quic,with_utls`（确保 Hysteria2 QUIC 与 REALITY uTLS 编入）。漏传会导致控制面 `/healthz` 返回 `200` 但入站数据端口无法监听（日志报 `uTLS, which is required by reality is not included in this build`），造成代理全量超时；部署后必须同时核验 `/healthz` 与 `ss -tulpn` 确认入站端口实际处于监听状态。
- **前端构建嵌入**：修改 `web/` 后必须执行 `npm run test && npm run build`（Windows PowerShell 使用 `npm.cmd`），产物输出至 `internal/webassets/dist`（经 `go:embed` 打包进单二进制）。
- **多 VPS 安全部署顺序**：更新承载当前本机代理通道的 VPS 时，先部署非代理承载机，最后部署代理承载机；重启服务使用后台异步命令（`nohup sh -c 'sleep 1; systemctl restart aimili-gateway-v2' >/dev/null 2>&1 &`）防止当前 SSH 隧道挂死。
- **在线更新契约**：GitHub Release 资产必须为裸 ELF 文件（`aimili-gateway-v2-linux-amd64`、`aimili-gateway-v2-linux-arm64`）及标准 `SHA256SUMS`，版本 ldflags 键名固定为 `main.buildVersion`、`main.buildCommit`、`main.buildTime`。
- **低配机磁盘维护**：5 GB 小盘 VPS 需配置 `journald` 日志保留周期（建议 14 天）与定期维护清理，防止系统日志撑满根分区。

### 2.2 计费模式、噪声防御与隧道协议策略
- **双向计费自动优先 OpenVPN L3**：SoftEther L2 虚拟集线器存在跨租户二层广播噪声，双向计费 VPS（如 Evoxt）会将入站广播计入配额。系统维护 `traffic_billing_mode`（`outbound` / `bidirectional`）与 `max_idle_noise_kbps`：
  - `bidirectional` 模式下自动启用 `PreferOpenVPN`（OpenVPN L3 零二层广播，空载 `~0.0 kB/s`）；
  - `outbound` 模式下保持 SoftEther 优先；
  - 修改计费模式或噪声阈值时必须通过 `UpdateRecoveryPolicy` 即时热生效，无需重启服务。
- **已验证放弃路线（勿重复调研）**：MS-SSTP 在 VPN Gate 节点上仍桥接 SoftEther 内部 L2 Hub，实测空载噪声约 `11.8 kB/s`（反高于 SoftEther 平均 `10.7 kB/s`），明确不引入。
- **出口稳态与容灾**：活跃槽位默认追求长期稳定（持久化原位恢复 + 温和防老化检查 + 活跃出口 2× 噪声宽容度 + OpenVPN L3 准入抢救），共享热备池为内存预热（重启后按实时评分重新预热）；界面清晰区分真实公网出口 IP（`exit_ip`）与拨号入口 IP（`ip`）。

### 2.3 候选池采集与前端展示一致性
- **多源并发合池 + 隧道顺带抽样**：单次官方 `/api/iphone/` 仅返回 ~98 条按地区轮换的子集；完整刷新采用多源并发合并与已建出口隧道顺带抽样（可扩池至 250~350 条唯一节点），而 5 分钟在线人数增量刷新（`RefreshSessionsOnly`）只走轻量 `FetchPrimary` 控流。
- **入池门槛与国家多样性保底**：常规入池按质量分门槛筛选，同时在裁切（`TrimAndRankCandidatesWithProtected`）中保证：`收藏节点` → `定向补充新探测节点` → `稀缺国家保底兜底` → `住宅优先回填`；`RefreshCountry` 必须返回裁切后实际留存的 `keptCount`。
- **前后端协议显示零割裂**：候选节点池与换节点弹窗展示「传输协议」必须统一调用 `resolveCandidateProtocol()`（`web/src/api/v2.ts`）：
  - 已被出口或热备实际连上的节点，**必须显示此刻真实运行的协议与端口**（与顶部出口卡片 100% 一致）；
  - 未连接候选节点按当前 VPS `billing_mode` 显示首选拨号协议，双协议节点附轻角标 `+SE` / `+OVPN` 并在 `title` 中注明兼容端口。
- **前端中文与交互规范**：全站文案统一使用**简体中文**，不出现 "V2" 字样与 `#` 槽位前缀（使用 `出口 1`），节点国家带国旗图标与中文省市标注，同排控件保持对称；测速/提示条支持手动点 `×` 关闭且定时自动收起；严禁在渲染区输出 `null` / `undefined` / `NaN`。

### 2.4 订阅、Cloudflare CDN 与安全基线
- **单订阅多端自适应**：始终保持单一订阅链接 `/sub/{token}`，优先遵循 `?format=` 参数，省略时按 `User-Agent` 自动输出 Clash / Mihomo YAML、Shadowrocket 或 V2Ray Base64，并透出 `Subscription-Userinfo` 与 `Profile-Title` 响应头；启用 CF 优选时在同一订阅中追加 `VLESS + WS + TLS` 节点。
- **Cloudflare CDN 契约**：`VLESS + WS + TLS` 订阅参数必须显式携带 `alpn=http/1.1`；CF 免费版仅支持 TCP HTTP/HTTPS（不支持 Hysteria2 UDP/QUIC）；筛选优选 IP 时必须规避对免费自定义域名返回 `HTTP 403 / error code: 1034` 的受限网段（如 `173.245.*`、`162.159.*`、`108.162.*`、`198.41.*`、`172.64.*`、`104.16.*`、`104.19.*`）。
- **三层裸 IP 封堵与认证安全**：
  - 配置控制面域名后，必须保持：① TLS 握手 SNI 拦截（自签回退证书绝不写入控制面域名 SAN）；② HTTP 80 非 ACME 请求返回 `404`；③ HTTP `Host` 校验（裸 IP 返回 `404`，`CFDomain` 仅放行 `/ws/*`），同时放行 `127.0.0.1` 回环探活与未配置域名时的首次 IP 访问。
  - 登录保留 Argon2id 并发信号量（`cap=1` 防 512 MiB OOM）、每 IP 限流、活跃登录设备查询/踢出、同源 CSRF 校验、1 MiB 请求体上限、仅信任回环与 CF 官方网段代理头，以及改密后自动删除 `initial-admin.txt`。
- **VPS 流量与官方 API 同步**：默认以 `/proc/net/dev` 持久化统计 `1 天 / 7 天 / 本账期` 流量与入出比；可选接入服务商官方流量 API（如 Evoxt OpenAPI `GET /listserver`，异步 5 分钟缓存，失败自动回退本地统计不阻塞页面）。
- **数据库兼容与公开仓库脱敏**：只允许追加新的顺序编号 SQLite 迁移文件（`internal/store/migrations/0xx_*.sql`），不得修改或删除历史迁移；严禁在代码、测试、脚本或文档中提交个人真实 VPS IP、私人域名、密码、Cookie、订阅链接、UUID 或 API Key 明文。

## 3. 常用验证与构建命令
- **前端单测与构建**：`cd web && npm run test && npm run build`（Windows PowerShell 使用 `npm.cmd`）
- **后端测试**：`go test -tags with_quic,with_utls ./...`（本机未装 Go 时使用 Docker `golang:1.26-alpine` 挂载仓库与持久化 Go 缓存目录执行）
  - *已知偶发竞态*：`internal/v2/tunnel/tunnel_test.go` 中 `TestWireMeterCountsUpstreamRXAndTXBytes` 在极快 Linux Runner 上偶尔因读取微秒先于计数写入而 flake，后续修改 `tunnel` 包时可顺手加固为轮询等待断言。
- **交叉编译（Linux amd64）**：`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -tags with_quic,with_utls -trimpath -ldflags="-s -w -X main.buildVersion=<ver> -X main.buildCommit=<sha> -X main.buildTime=<utc>" -o aimili-gateway-v2 ./cmd/aimili-gateway-v2`
- **部署脚本语法检查**：`bash -n deploy/vps/install.sh`
- **发布新版本**：通过全部验证合入 `main` 后，经用户明确确认再推送 `v2.x.y` Tag 触发 `.github/workflows/release.yml` 自动发版。
