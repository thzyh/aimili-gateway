# Aimili Gateway 现状快照与 v2 完全重构交接文档（2026-12-24）

本文档为跨对话窗口继续开展 **Aimili Gateway v2（面向 512 MiB 小机的长期完全重构）** 的权威交接入口。新对话开始时应先完整通读本文档与正式架构方案 [`docs/superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md`](../superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md)，再只读核对本地 Git 与目标主机实时状态。

---

## 一、项目现状快照（v1 基线）

- **本地仓库路径**：`D:\CodexProject\Github\aimili-gateway`
- **远程仓库**：`https://github.com/thzyh/aimili-gateway.git`（分支 `main`）
- **最新业务基线提交**：`1fabb7b`（紧随本次文档提交之前；此前均已测试、部署至 `xjp` 并推送到 `origin/main`）
- **现有技术栈（v1）**：
  - 控制面：`Go 1.26` + 纯 Go SQLite（`modernc.org/sqlite`）+ 内嵌 `Vue 3` 静态资源（`internal/webassets`）
  - 出口引擎：`Python 3`（`services/aimili-egress/vpngate_manager.py`）+ 系统 `openvpn` 子进程 + Linux TUN + 策略路由
  - 入站与订阅：`3x-ui` + `xray-core`
  - 面板 HTTPS 反代：`Caddy`

### v1 近期已完成并上线 `xjp` 的核心功能（v2 须完整保留或平滑继承）

1. **科技风紧凑前端控制台（`6a68c1b`、`1fabb7b`）**：
   - 深/浅色与跟随系统主题、38px 紧凑顶部概览条、固定出口与热备卡片分离、运行监控页（`/monitor`）、高级设置页、本地浏览器二维码生成。
   - 已修复热备卡片收藏星标重复显示；测速结果条与刷新提示的手动关闭状态已持久化至 `localStorage`，刷新不重复弹出。
2. **固定出口与一对一专属热备（含提前互换）**：
   - 支持手动/自动热备晋升、主/普通出口与专属热备一键互换（零额外拨号、低内存峰值）、先建后拆替换弹窗、拆分「更换出口」与「更换热备」入口。
   - 支持在高级设置关闭主连接并自定义普通出口数量（当前 `xjp` 为 3 普通出口 + 主连接关闭）。
3. **节点收藏与住宅优先刷新策略（`9dc8ed0`、`7e38b01`）**：
   - 收藏节点持久化管理、刷新优先探测保护、在候选节点池顶部置顶展示；刷新与容量裁剪严格执行住宅优先，剩余空位允许高分机房补齐并可被新住宅顶替。
4. **全链路实时测速与候选单节点按需测速（`8709071`、`6a68c1b`）**：
   - 运行出口与专属热备支持按需流式下载测速（TTFB、实际下载速度、近 15 分钟 DNS 超时次数与诊断结论）。
   - 候选节点池支持单节点按需拉起临时隧道测速并自动回收（`POST /control/v1/candidates/speedtest`，`xjp` 实测通过且退出后完整回收临时隧道）。
5. **公网协议切换与 Hysteria2/QUIC 支持（`66e75dd`）**：
   - 逻辑出口可独立切换 `TCP/Vision`、`XHTTP/REALITY` 或 `Hysteria2/QUIC`；`mixed/SOCKS5H` 与公网端口保持不变。

---

## 二、VPS 环境现状与生产红线

### 1. 当前验证主机：`xjp`

- **SSH 别名**：`ssh xjp`（DigitalOcean SGP1，Ubuntu 24.04 x86_64，1 vCPU，512 MiB 标称内存 / `458 MiB` 可用物理内存 + `1023 MiB` Swap）
- **当前运行状态（2026-12-24 实测）**：
  - 已部署至最新业务提交 `1fabb7b`（4 项 systemd 服务 `active`：Gateway / AimiliVPN / x-ui / Caddy）
  - 运行配置：主连接关闭、3 条普通运行出口 + 3 条一对一专属热备（共 6 条 OpenVPN 隧道）、候选池容量上限 72
- **实机进程级内存与 Swap 占用画像（驱动本次 v2 重构的核心证据）**：

| 进程 / 服务 | 物理内存 (RSS) | Swap | 合计 | 线程数 | 问题定位 |
|---|---:|---:|---:|---:|---|
| `python3 vpngate_manager.py` | 30.0 MiB | **73.3 MiB** | **103.2 MiB** | **70** | 头号内存与 Swap 抖动源 |
| `/usr/local/x-ui/x-ui` | 79.7 MiB | 7.3 MiB | **86.9 MiB** | 14 | 仅用于写 Xray 配置与提供订阅 |
| `6 × openvpn` | 39.4 MiB | 4.2 MiB | **43.6 MiB** | 6 | 独立内核 TUN 与策略路由负担 |
| `xray-linux-amd64` | 31.1 MiB | 4.2 MiB | **35.2 MiB** | 9 | 入站转发进程 |
| `caddy` | 20.9 MiB | 5.1 MiB | **26.0 MiB** | 7 | 仅用于面板 HTTPS 反代 |
| `aimili-gateway` (Go 控制面) | **11.7 MiB** | 2.3 MiB | **13.9 MiB** | 9 | **最轻量模块，应成为 v2 唯一载体** |
| **业务栈合计（10 进程）** | **212.8 MiB** | **96.4 MiB** | **308.8 MiB** | **115** | 叠加系统基线 ~130 MiB 后已逼近极限 |

### 2. 生产保护红线（严格遵守）

- **`ny` 与 `ny1` 严禁触碰**：未经用户明确针对该主机授权，禁止执行任何部署、配置修改、服务重启或探测写入。
- **零敏感信息入库**：所有交接、方案、提交和日志均不得记录密码、Cookie、令牌、UUID、私钥、随机后台路径或完整订阅链接。
- **不擅自签发 Release**：源码提交/推送与创建签名发布包分离；未经明确同意不得创建 Tag、GitHub Release 或修改一键正式发布入口。

---

## 三、历史顽疾总结（v2 重构必须从根上消灭）

1. **4 套运行时拼接导致 512 MiB 内存捉襟见肘**：Go + Python + 3x-ui + Xray + Caddy + 6×OpenVPN 合计消耗 `308.8 MiB`（`96.4 MiB` Swap），一并发探测或测速即因 Swap 换入换出拖垮全机隧道吞吐。
2. **跨进程状态同步与事务回滚地狱**：`Go ↔ Python`（出口类型/主连接/热备晋升漂移）与 `Go ↔ 3x-ui`（Cookie、SQLite、协议切换 spool + sudo helper）是绝大多数生产故障的源头。
3. **Linux 内核 TUN + 策略路由 + `SO_BINDTODEVICE` 脆弱性**：重连、退出或异常崩溃时易留存孤儿进程、路由黑洞或推送 DNS 超时。
4. **3x-ui 与 Caddy 严重过度消耗**：合计占用 `112.9 MiB`，却仅承担 HTTPS 证书续期与订阅输出两项 Go 原生即可轻量化完成的职责。

---

## 四、v2 架构调研结论与主推方案摘要

详细调研事实、三大备选方案（方案 A / 方案 B / 方案 C）对比表、Mermaid 架构图、内存投影及分阶段实施计划，完整记录在：

- 正式架构设计文档：[`docs/superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md`](../superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md)

核心调研结论与推荐方向：

- **主推方案 A（纯 Go 单二进制引擎）**：`aimili-gateway v2` 单个 Go 1.26 二进制内嵌 `sing-box` 入站协议（`VLESS+REALITY Vision` / `Hysteria2` / `SOCKS5H`）+ `sing-openvpn` 用户态出口池（gVisor 协议栈 + 隧道内置 DNS，零 `/dev/net/tun`、零 root、零策略路由）+ Go 原生 `acme/autocert`（取代 Caddy）+ 原生三端订阅生成（v2rayN / Clash / Shadowrocket，取代 3x-ui）+ 100% 复用现有科技风 Vue 3 前端。
- **内存收益**：业务总占用预计从 **`308.8 MiB`（96.4 MiB Swap）降至 `55 ~ 80 MiB`（0 Swap）**，在 512 MiB 小机上可稳定承载 **6 ~ 10 条出口 + 专属热备**。
- **核心算法融合**：完整吸收 `erick-hj010/vpngate-auto-sub` 与 `toddtuijk-maker/vpngate-maintained` 精华（`public-vpn-*` 硬降权、48 小时历史稳态家宽缓存、`ip-api /batch` 6h 缓存、生产路径复验与 `fail-closed`、自适应巡检、三端订阅与轻量告警）。
- **前置安全闸门（Phase 0）**：全量重写前，必须先在 `xjp` 用独立轻量 PoC 工具实测 20 个实时 VPN Gate 节点的 `sing-openvpn` 握手兼容率、吞吐与真实 RSS，达标后再启动正式重构。
- **备选对照**：若必须保留 Xray 独占的 `XHTTP/REALITY`，可改选 **方案 C（纯 Go 出口池 + 裸 `xray-core` 入站，约 `85 ~ 110 MiB`）**。

---

## 五、当前未选定的 4 个决策点（留待新对话拍板）

以下 4 项均**尚未选定**，请在新对话开始时由用户拍板后再启动 Phase 0 与编码：

1. **架构路线**：选主推的 **方案 A（纯 Go 单二进制，不支持 `XHTTP`）**，还是保留 `XHTTP/REALITY` 选 **方案 C（+裸 `xray-core`）**，或 **方案 B（+`mihomo`）**？
2. **移除 `3x-ui` 与 `Caddy`**：是否确认完全移除 `3x-ui`（改为网关原生多端订阅）与 `Caddy`（改为 Go 内置 `autocert` HTTPS）？
3. **端口兼容与默认出口数**：`xjp` 升级后是否无缝保留现有公网端口与账号/UUID 兼容？默认活跃出口维持 `3` 条还是扩充到 `4 ~ 5` 条？
4. **仓库与分支策略**：在当前仓库开独立分支（如 `v2-rewrite`）开发验收后合入 `main`，还是新建独立仓库？

---

## 六、新对话开场提示词参考

开启新对话后，可直接发送以下内容快速接续，无需重复前序上下文：

```text
请先阅读 D:\CodexProject\Github\aimili-gateway 中的 AGENTS.md、
docs/handoffs/2026-12-24-v2-refactor-handoff.md 和
docs/superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md，
核对当前本地 Git 状态后，我们针对文档中的 4 个待决策点拍板，并按 Phase 0 实机 PoC 压测闸门启动 Aimili Gateway v2 完全重构。
注意：不触碰 ny 和 ny1，所有实机验证仅限 xjp。
```
