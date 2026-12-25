# Aimili Gateway

**Aimili Gateway** 是一款面向低配 VPS（如 **512 MiB RAM / 1 vCPU**）深度优化的**纯 Go 单二进制住宅多出口代理网关与控制中心**。

系统零外部组件依赖（无需 `3x-ui`、`Caddy`、`OpenVPN` 进程或 `Python` 运行时），单进程常驻内存仅约 **45–70 MiB**，以零 root 权限安全运行，开箱提供多出口高可用调度、热备瞬切、三端一键订阅、本机真实测速、Cloudflare 优选 CDN 加速与 7 源 IP 深度体检。

---

## 核心特性

- **纯 Go 单二进制零依赖**：内嵌 SoftEther TLS / OpenVPN 双协议出口引擎、`sing-box` 多协议入站（`VLESS REALITY`、`Hysteria2`、`VLESS+WS CF 优选`、认证 `SOCKS5H` 代理池）、Go 原生 `autocert` 自动 HTTPS 与内嵌 Vue 3 赛博控制台。
- **512 MiB 小机极致稳态**：
  - 活跃出口默认 4 条，支持「共享热备池（省内存）」与「1:1 专属热备」无缝切换；
  - 槽位节点持久化记忆，重启原位无漂移恢复；温和防老化轮换 + 连续失败多级自愈，最大程度保持住宅出口 IP 稳定；
  - 48 小时稳态住宅召回、国家定向补充、节点收藏备注与冷却治理。
- **三端订阅与加速**：原生输出 `v2rayN`、`Clash Meta`、`Shadowrocket` 一键订阅链接与实时二维码；内置 Cloudflare 官方 15 网段校验的优选 IP/域名自动聚合查询，支持 `VLESS+WS` 复用 443 端口抗晚高峰限速。
- **7 源代理 IP 深度体检与多 Key 自动轮换**：并行交叉查询 7 家国际情报库，核对归属地分歧、住宅家宽属性、代理标记与综合风控分；可选为单情报源配置多把免费 API Key，支持在线测试有效性、额度耗尽自动无缝轮换及每次查询实时显示剩余次数。
- **零 root 一键在线升级与回滚**：面板内置 GitHub Releases 自动检查、SHA256 + ELF 校验、冒烟自检、原子替换重启与一键回滚上一版本。

---

## 一键部署（Ubuntu 20.04+ / Debian 11+）

在干净的 Linux VPS 上执行：

```bash
curl -fsSL https://raw.githubusercontent.com/thzyh/aimili-gateway/main/deploy/vps/install.sh | sudo bash
```

### 常用可选参数

```bash
# 仅执行 512 MiB 小机 OS 层零成本瘦身（停用冗余系统服务 + journald 限流 + zswap + BBR + Swap，立刻多释放 ~80 MiB 物理内存）
curl -fsSL https://raw.githubusercontent.com/thzyh/aimili-gateway/main/deploy/vps/install.sh | sudo bash -s -- --os-slim-only

# 指定直连 HTTPS 域名（自动申请 Let's Encrypt 证书并复用于 Hysteria2；512 MiB 小机安装时默认自动执行 OS 瘦身）
curl -fsSL https://raw.githubusercontent.com/thzyh/aimili-gateway/main/deploy/vps/install.sh | sudo bash -s -- --domain gw.example.com

# 安装指定版本
curl -fsSL https://raw.githubusercontent.com/thzyh/aimili-gateway/main/deploy/vps/install.sh | sudo bash -s -- --version v2.6.1

# 卸载（默认保留 /var/lib/aimili-gateway 数据目录；追加 --purge 彻底清除）
curl -fsSL https://raw.githubusercontent.com/thzyh/aimili-gateway/main/deploy/vps/install.sh | sudo bash -s -- --uninstall
```

安装过程中会交互询问是否配置直连域名（用于自动申请 Let's Encrypt 正式 HTTPS 证书），安装完成后终端会**直接打印控制台地址与初始管理员账号密码**（同时备份在 `/var/lib/aimili-gateway/initial-admin.txt`）。登录后建议立即前往 **系统设置 → 修改管理员密码**。

---

## 在线更新与一键回滚

1. 登录 Web 控制台 → **系统设置** → **检查更新与在线升级**；
2. 点击 **检查更新**，发现新版本后点击 **升级到 v2.x.y**；
3. 网关会自动下载对应架构的 GitHub Release 二进制并完成 **SHA256 校验 → ELF 头部校验 → `--version` 冒烟自检 → 备份旧版 → 原子替换重启**（全程零 root）；
4. 如需回退，点击 **回滚至上一版本** 即可秒级恢复。

---

## 目录结构

```text
.
├── cmd/aimili-gateway-v2/     # 单二进制主入口与启动编排
├── internal/
│   ├── auth/                  # Argon2id 密码哈希与校验
│   ├── store/                 # SQLite WAL 持久化与迁移脚本
│   ├── v2/
│   │   ├── api/               # REST API、SSE 遥测、测速、CF 优选与 7 源 IP 体检
│   │   ├── inbound/           # sing-box 入站（REALITY / Hysteria2 / WS / SOCKS5H）
│   │   ├── pool/              # 节点采集、住宅分级、48h 稳态召回与冷却管理
│   │   ├── router/            # 多出口调度、共享/专属热备与防老化恢复
│   │   ├── subscription/      # v2rayN / Clash / Shadowrocket 原生订阅生成
│   │   ├── tlsutil/           # 自动 ACME 与自签证书管理
│   │   ├── tunnel/            # 纯 Go SoftEther TLS / OpenVPN 双协议隧道引擎
│   │   └── updater/           # 零 root GitHub Release 在线升级与回滚引擎
│   └── webassets/             # 嵌入单二进制的前端编译产物
├── web/                       # Vue 3 + TypeScript + Tailwind CSS v4 控制台源码
├── deploy/vps/install.sh      # 零 root Linux VPS 一键部署脚本
└── .github/workflows/         # CI 门禁与 Tag 自动编译发布 Release 工作流
```

---

## 本地开发与构建

前置环境：Go 1.26+、Node.js 22+。

```bash
# 1. 前端测试与构建（产物自动输出至 internal/webassets/dist）
cd web
npm ci
npm run test
npm run build
cd ..

# 2. 后端全量测试
go test -tags with_quic,with_utls ./...

# 3. 编译 Linux amd64 单二进制
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build \
  -tags with_quic,with_utls -trimpath \
  -ldflags="-s -w -X main.buildVersion=v2.6.0 -X main.buildCommit=$(git rev-parse --short HEAD) -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  -o aimili-gateway-v2-linux-amd64 ./cmd/aimili-gateway-v2
```

### 自动发布正式版本

每当推送符合 `v2.*` 格式的 Git Tag 时，`.github/workflows/release.yml` 会自动执行前后端测试、交叉编译 `linux/amd64` 与 `linux/arm64` 二进制、生成 `SHA256SUMS` 并创建 GitHub Release：

```bash
git tag v2.6.0
git push origin v2.6.0
```
