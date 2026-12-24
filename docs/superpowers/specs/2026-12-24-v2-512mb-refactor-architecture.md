# Aimili Gateway v2：面向 512 MiB 小机的长期完全重构架构方案

- **状态**：待决策（草案已定稿，4 项关键决策点留待新对话由用户拍板后进入 Phase 0）
- **调研与编写日期**：2026-12-24
- **关联交接文档**：[`docs/handoffs/2026-12-24-v2-refactor-handoff.md`](../../handoffs/2026-12-24-v2-refactor-handoff.md)
- **适用目标**：512 MiB 低配 VPS（1 vCPU，458 MiB 可用物理内存）长期无人值守多出口住宅 VPN 网关

---

## 一、`xjp` 512 MiB 实机诊断：为什么旧架构打补丁永远治标不治本？

在 `xjp`（DigitalOcean SGP1，`458 MiB` 可用物理内存 + `1023 MiB` Swap，1 vCPU，3 运行出口 + 3 专属热备，主连接关闭）上的实机进程级剖析如下：

| 进程 / 服务 | 实测物理内存 (RSS) | 实测 Swap | 合计内存占用 | 线程数 | 实际承担的职责 |
|---|---:|---:|---:|---:|---|
| `python3 vpngate_manager.py` | 30.0 MiB | **73.3 MiB** | **103.2 MiB** | **70** | VPN Gate 抓取、拨号调度、SOCKS5 转发 |
| `/usr/local/x-ui/x-ui` | 79.7 MiB | 7.3 MiB | **86.9 MiB** | 14 | 仅用来改 Xray 配置 & 吐出一条订阅链接 |
| `6 × openvpn` 子进程 | 39.4 MiB | 4.2 MiB | **43.6 MiB** | 6 | 3 运行 + 3 热备内核 TUN 隧道（单进程 ~7.6 MiB） |
| `xray-linux-amd64` | 31.1 MiB | 4.2 MiB | **35.2 MiB** | 9 | VLESS / Hysteria2 / Mixed 入站转发 |
| `caddy` | 20.9 MiB | 5.1 MiB | **26.0 MiB** | 7 | 仅给管理面板做 HTTPS 反向代理 |
| `aimili-gateway` (Go 控制面) | **11.7 MiB** | 2.3 MiB | **13.9 MiB** | 9 | **Web UI + SQLite + 认证 + 编排 + 监控（最省内存）** |
| **业务栈总计（10 进程）** | **212.8 MiB** | **96.4 MiB** | **308.8 MiB** | **115** | **叠加 Ubuntu 系统基线 ~130 MiB 后已逼近极限** |

### 历史顽疾的 5 个结构性根因

1. **进程与运行时极度冗余**：为了跑 3 个出口，机器上同时常驻 **Go(Gateway) + Python(AimiliVPN) + Go/Gin(3x-ui) + Go(Xray) + Go(Caddy) + 6 个 C(OpenVPN)**，4 套控制面互相同步，白白消耗近 `250 MiB` 内存。
2. **Python 成为最大内存/线程黑洞**：`vpngate_manager.py` 独占 `103.2 MiB` 且拉起 `70` 个线程；一开测速或批量探测，Swap 换入换出立即拖慢全机所有隧道的 TCP 响应与抖动。
3. **跨进程状态漂移与同步地狱**：`Go ↔ Python` 的 `proxy_type` / 主连接 / 热备晋升漂移、`Go ↔ 3x-ui` 的 Cookie / SQLite / 协议切换 spool + sudo helper，每次出问题都要在多个服务之间做复杂对账与事务回滚。
4. **Linux 内核 TUN + 策略路由 + `SO_BINDTODEVICE` 脆弱性**：每个隧道都要向内核申请 `tunX` 设备、写独立路由表与 `ip rule`、维护 `SO_BINDTODEVICE` 绑定和隧道 DNS；一旦 OpenVPN 重连或异常退出，极易产生路由黑洞、DNS 超时或孤儿进程残留。
5. **3x-ui 与 Caddy 严重大材小用**：`3x-ui`（`86.9 MiB`）和 `caddy`（`26.0 MiB`）合计消耗 **`112.9 MiB`**，却只干了“自动申请 HTTPS 证书”和“给客户端吐订阅配置”两件 Go 原生几十行代码就能完成的事。

---

## 二、GitHub 开源生态源码级调研结论（核查至 2026-12-23）

我们对 GitHub 上最具代表性的 6 个代理内核、Go 用户态 VPN 库与 VPN Gate 自动化项目逐一核查了真实源码与发布版本：

| 项目 | Star / 活跃度 | 许可证 | 实测核心能力 | 可借鉴的精华 / 需规避的短板 |
|---|---|---|---|---|
| **`SagerNet/sing-box`**<br>+ **`SagerNet/sing-openvpn`** | **41,238 ⭐**<br>`v1.14.11` 稳定版<br>(2026-12-23) | GPLv3 | **正式稳定版已内置纯 Go 用户态 `protocol/openvpn`**（gVisor 协议栈，零 `/dev/net/tun`、零 root、内置隧道 `dns_transport`）；同时内置 `VLESS+REALITY(Vision)`、`Hysteria2`、`Mixed/SOCKS5H`、`AnyTLS`、`Trojan` 及 `service/oomkiller`。 | **精华**：`sing-openvpn` 含 ~65 个 Go 文件完整还原 OpenVPN C 语义，显式使用 `certificate-transparency-go/x509` 兼容老旧证书，支持 `TLS 1.0~1.3`、`AES-128-CBC`、`LZO`、`tls_poor_mans_ncp`、`MSS clamp` 与 `renegotiation`。<br>**短板**：不支持 Xray 独占的 `XHTTP (SplitHTTP)`。 |
| **`MetaCubeX/mihomo`** | **36,901 ⭐**<br>`v1.19.35`<br>(2026-12-12) | MIT | 单进程支持 `type: openvpn` 出站 + `sing_vless` / `sing_hysteria2` / `mixed` / `anytls` 入站 + REST Controller API。 | **精华**：已在 VPN Gate 场景有现成落地案例。<br>**短板**：增删节点或测速需重载配置（易波及其他在线出口）；社区反馈其 OpenVPN 栈对部分老旧 VPN Gate 节点兼容率低于官方 OpenVPN。 |
| **`ExpTechTW/proxygate`**<br>+ **`bclswl0827/govpn`** | 10 ⭐ / 9 ⭐<br>(2026-10) | AGPLv3 / MIT | 单 Go 二进制 + 内嵌前端 + 纯 Go 用户态 VPN 库（gVisor），同时支持 **OpenVPN (UDP/TCP)、SoftEther 原生 TLS、SSTP、L2TP/IPsec**，零 root / 零 TUN，事务切换 + 内置测速。 | **精华**：架构思路高度契合小机，且验证了 **SoftEther 原生 TLS** 通道（VPN Gate 服务端原生即 SoftEther，往往比 OpenVPN 更快更稳）。<br>**短板**：库体量小（9 ⭐），不宜作为唯一底层赌注，适合作为**二期可选扩展协议插件**。 |
| **`erick-hj010/vpngate-auto-sub`** | **1,054 ⭐** | MIT | 工程化的 VPN Gate 节点抓取、过滤、质量评估、自动订阅生成与单核 Mihomo 网关模板。 | **精华**：`public-vpn-*` 大学共享节点硬降权；`ip-api /batch`（单请求 100 IP）+ 6h 缓存；`hosting=true` 与 `proxy=true` 分级判定；HTTPS `jsDelivr` 镜像源兜底；同时输出多客户端订阅。 |
| **`toddtuijk-maker/vpngate-maintained`** | 20 ⭐ | MIT | 面向无人值守长期运行的稳定性工程方案（单核稳定托管十余出口）。 | **精华**：**48 小时历史稳态家宽缓存**（`recent >= 3`、近 2 次全通、成功率 ≥ 80%，节点短暂从官方 CSV 消失时仍可复测召回）；**生产路径先验 + `fail-closed` 永不直连泄露**；配置无变更零重载；自适应巡检间隔。 |
| **`ZJH233-tech/vpngate-clean-mihomo`** | 121 ⭐ | MIT | 专注节点 IP 纯净度/风控评分与节点筛选。 | **精华**：多维纯净度评分模型，将 IP 风险标签与延迟/稳定率解耦展示，帮助精准挑出高质量住宅出口。 |

---

## 三、三大完全重构备选架构横向对比

### 方案 A（主推）：纯 Go 单二进制引擎（`aimili-gateway v2` 内嵌 `sing-box` 入站 + `sing-openvpn` 出口池 + `autocert`）

- **进程形态**：**仅 1 个 Go 二进制文件 + 1 个 systemd 服务**，彻底移除 Python、3x-ui、Caddy、Xray、外部 `openvpn` 进程、`/dev/net/tun` 和 Linux 策略路由。
- **核心机制**：在同一个 Go 进程内，入站监听（`VLESS+REALITY Vision` / `Hysteria2` / `SOCKS5H`）永久常驻不重启；每个出口槽位持有一个原子指针 `SlotRouter` 指向内存中的用户态 `sing-openvpn` 隧道实例。换节点、热备互换、单节点测速全部在**进程内独立 goroutine + 独立 gVisor 协议栈**中完成，**完全不重启监听、不惊动其他健康出口**。

### 方案 B（稳妥备选）：极简双进程架构（`aimili-gateway v2` 纯 Go 控制面 + 单进程 `mihomo` 数据面）

- **进程形态**：2 个 Go 进程（`aimili-gateway` ~18 MiB + `mihomo` ~45–55 MiB），移除 Python、3x-ui、Caddy、Xray、外部 `openvpn`。
- **核心短板**：新增未预载候选节点、更换热备或单节点测速时，`mihomo` 重载配置易导致其他健康出口的在途连接被重置；且其 OpenVPN 实现对老旧 VPN Gate 节点兼容率低于 `sing-openvpn`。

### 方案 C（保留 XHTTP 备选）：Go 单体出口控制面（内嵌 `sing-openvpn` 出口池）+ 裸 `xray-core` 入站

- **进程形态**：2 个 Go 进程（`aimili-gateway` 含用户态 OpenVPN 出口池 + 裸 `xray-core` 仅做入站，彻底移除 Python、3x-ui、Caddy、6×openvpn）。
- **核心取舍**：100% 保留 `XHTTP/REALITY`，但需多付约 `+30 ~ 35 MiB` 给 `xray-core` 进程和一层本地回环转发。

### 三大方案 10 维度对比总表

| 评估维度 | 现有 v1 架构 (`xjp` 实测) | **方案 A：纯 Go 单二进制 (`sing-box`+`sing-openvpn`)** | 方案 B：Go 控制面 + `mihomo` | 方案 C：Go 出口池 + 裸 `xray-core` |
|---|---:|---|---|---|
| **总进程数 / 线程数** | 10 进程 / 115 线程 | **1 进程 / ~15 线程** | 2 进程 / ~25 线程 | 2 进程 / ~24 线程 |
| **3出口+3热备 总内存** | **308.8 MiB** (Swap 96M) | **~55 – 80 MiB (0 Swap)** | ~65 – 90 MiB (0 Swap) | ~85 – 110 MiB (0 Swap) |
| **512 MiB 稳定承载上限** | 3 出口 + 3 热备已吃紧 | **6 ~ 10 出口 + 全热备** | 5 ~ 8 出口 + 全热备 | 4 ~ 6 出口 + 全热备 |
| **单槽热切/测速影响其他出口** | 偶尔因 Swap/路由抖动波及 | **零影响（微秒级原子指针切换）** | 改配置重载会打断其他槽位 | **零影响** |
| **旧连接优雅排空 (Draining)** | 受限 | **原生支持（进程内按连接排空）** | 重载即断 | 原生支持 |
| **公网入站协议** | Vision / XHTTP / Hy2 / SOCKS | **Vision / Hy2 / SOCKS5H (+AnyTLS)** | Vision / Hy2 / SOCKS5H | **Vision / XHTTP / Hy2 / SOCKS5H** |
| **隧道 DNS 泄露 & 路由黑洞** | 需靠内核规则严防死守 | **物理不可泄露（gVisor 独立 DNS）** | 较低（独立 DNS） | **物理不可泄露** |
| **OpenVPN 兼容性** | 100% (官方 C `openvpn`) | **高（`sing-openvpn` 复刻 C 语义，Phase 0 实测兜底）** | 中等（部分老节点握手失败） | 高（同方案 A，且易扩展 SoftEther） |
| **运维复杂度 & 所需权限** | 4 服务 + root + sudoers + TUN | **1 二进制 + 零 root (`CAP_NET_BIND_SERVICE`)** | 2 服务 + 零 root | 2 服务 + 零 root |
| **许可证** | MIT | GPLv3（因嵌入 `sing-box`） | MIT | GPLv3（`sing-openvpn`）或 MIT（`govpn`） |

---

## 四、主推方案蓝图：Aimili Gateway v2（方案 A）

### 4.1 单二进制架构图

```mermaid
flowchart LR
    Client["用户客户端 (v2rayN / Clash / Shadowrocket / SOCKS5H)"]
    Browser["浏览器管理台 (HTTPS / autocert)"]

    subgraph SingleBin["Aimili Gateway v2（单 Go 1.26 二进制 · ~65 MiB RSS · 0 Swap · GOMEMLIMIT 硬围栏）"]
        WebUI["内嵌科技风 Vue 3 UI + 鉴权 + 多端订阅生成 (v2rayN / Clash / Shadowrocket)"]
        SubMgr["控制面与状态机 (SQLite · 48h 历史家宽缓存 · 收藏 · 优选评分 · 告警)"]
        Inbound["内嵌 sing-box 入站引擎 (固定端口常驻：VLESS+REALITY Vision / Hysteria2 / SOCKS5H)"]
        Router["SlotRouter 原子路由层 (微秒级 active/standby 指针互换 + 有界连接排空)"]
        Pool["用户态 TunnelPool (sing-openvpn + gVisor 协议栈 + 隧道内置 DNS，预留 SoftEther 插件位)"]
        Probe["隔离探测 & 测速协程 (零子进程 · 用完即 GC 释放)"]

        WebUI <--> SubMgr
        SubMgr --> Router
        SubMgr --> Probe
        SubMgr --> Pool
        Inbound --> Router
        Router --> Pool
    end

    Browser --> WebUI
    Client --> Inbound
    Pool --> VPNGate["VPN Gate 全球住宅/优质出口 (UDP / TCP)"]
    Probe --> VPNGate
```

### 4.2 内存预算对比（实测基线 vs v2 投影）

| 模块 | v1 实测 (`xjp`) | v2 目标架构 | 节省 |
|---|---:|---:|---:|
| Go 控制面 + SQLite + Vue 3 前端 | 13.9 MiB | ~18 MiB（吸收原 Python 业务逻辑） | -4.1 MiB |
| Python 出口管理器 (`aimili-egress`) | **103.2 MiB** | **0 MiB（彻底删除）** | **+103.2 MiB** |
| `3x-ui` 面板 | **86.9 MiB** | **0 MiB（Go 原生生成订阅）** | **+86.9 MiB** |
| `Caddy` 反向代理 | **26.0 MiB** | **0 MiB（Go `acme/autocert` 内置）** | **+26.0 MiB** |
| `Xray-core` 进程 | **35.2 MiB** | 内嵌 `sing-box` 入站 (~15–20 MiB) | +15.2 ~ 20.2 MiB |
| `6 × openvpn` 进程 (3 主 + 3 热备) | **43.6 MiB** | 6 条进程内 `sing-openvpn` (~20–30 MiB) | +13.6 ~ 23.6 MiB |
| **业务栈总占用** | **308.8 MiB (含 96.4 MiB Swap)** | **~55 – 80 MiB RSS (0 MiB Swap)** | **净省 ~230 – 250 MiB** |

### 4.3 七大核心架构升级

1. **微秒级无感切换 & 真正 Make-Before-Break**：每槽位持有 `active atomic.Pointer[Tunnel]` 与 `standby atomic.Pointer[Tunnel]`；新建候选在独立 goroutine + gVisor 栈验真，失败即回收且零中断；热备互换 `< 1 µs` 切换指针并对健康旧连接执行有界排空（Draining）。
2. **物理级出口隔离与零 DNS 泄露**：每条隧道使用独立用户态协议栈及 OpenVPN 下推 `dns_transport`，不操作宿主机路由表，物理杜绝默认路由出站泄露与 `SO_BINDTODEVICE` 超时。
3. **Go 1.26 原生内存硬围栏**：使用 `debug.SetMemoryLimit(200 << 20)` 叠加 `/proc/meminfo` `MemAvailable` 分层优先级调度（运行出口 > 故障恢复/热备晋升 > 健康巡检 > 热备补充 > 候选刷新/测速），低内存时自动延后低优任务。
4. **融合两大 GitHub 项目高价值算法**：
   - `public-vpn-*` 硬降权；
   - 48 小时历史稳态家宽缓存（`recent >= 3`、近 2 次全通、成功率 ≥ 80% 持久化召回）；
   - 官方 API + HTTPS `jsDelivr` 镜像兜底 + `ip-api /batch` 6 小时缓存 + 多维纯净度打分；
   - 生产路径复验 + `fail-closed`；
   - 自适应健康巡检（健康放缓 90~120s，降级提速 15~30s）；
   - 原生输出 **v2rayN / Clash(Mihomo) / Shadowrocket** 三端订阅 + 可选 Webhook / Telegram 告警。
5. **100% 复用现有科技风 Vue 3 前端与用户资产**：保留并精简现有组件体系与交互，兼容迁移 SQLite 收藏、备注、端口与认证配置。
6. **极简单二进制零 Root 部署**：1 个静态编译 Linux AMD64 二进制 + 1 个 systemd unit（`CAP_NET_BIND_SERVICE`）+ Go 内置 `acme/autocert` 自动 HTTPS + 原子自更新。
7. **可插拔 `TunnelProvider` 抽象**：一期主力 `sing-openvpn`，二期可无缝挂载 `govpn` 的 **SoftEther 原生 TLS** 拨号器，进一步提升 VPN Gate 节点速度与抗丢包能力。

---

## 五、4 项取舍与风险对策

1. **`XHTTP/REALITY` 取舍**：方案 A 不支持 Xray 独占的 `XHTTP/REALITY`（支持 `VLESS+REALITY TCP/Vision`、`Hysteria2/QUIC`、`SOCKS5H` 及可选 `AnyTLS`）；强依赖 `XHTTP` 时改选方案 C。
2. **移除 `3x-ui` 后台**：立省 `86.9 MiB` 并消灭 `xui` 跨服务同步故障源；不再保留导航栏「3x-ui 维护」入口。
3. **`sing-openvpn` 实机兼容率闸门（Phase 0）**：禁止纸上谈兵直接全量重写。必须先写 ~200 行独立 Go 压测工具 `cmd/ovpn-bench`，在 `xjp` 上拿 **20 个实时 VPN Gate 节点** 同场对比 `sing-openvpn` 与系统 `openvpn` 的握手成功率（目标 ≥ 85% 或差距 ≤ 5%）、实测 TTFB/下载速度以及 6 隧道并发真实 RSS；实测达标后再进入 Phase 1。
4. **软件许可证**：方案 A 嵌入 `sing-box` / `sing-openvpn` 须遵守 GPLv3。

---

## 六、分阶段实施路线与 `xjp` 零风险迁移策略

全程绝不触碰 `ny` 与 `ny1`，全部实机测试仅在 `xjp` 开展：

| 阶段 | 核心交付物 | 验收门槛 |
|---|---|---|
| **Phase 0：实机 PoC 压测闸门** | 独立 `cmd/ovpn-bench`，在 `xjp` 实测 20 个实时 VPN Gate 节点 | 握手率、吞吐、6 隧道真实 RSS 全部实测达标 |
| **Phase 1：Go 核心隧道引擎与采集池** | `TunnelProvider`、`SlotRouter`（原子热切+排空）、多源采集、48h 家宽缓存、`ip-api /batch`、评分/收藏/冷却状态机 | Go 单测 + 故障注入（断线晋升、换节点失败保原节点、高并发无泄漏）全通 |
| **Phase 2：内嵌 `sing-box` 入站 + 原生订阅 + `autocert`** | `Vision` / `Hysteria2` / `SOCKS5H` 固定端口入站、三端订阅、内置 HTTPS、SQLite 迁移 | 全链路实测畅通，DNS 零泄露 |
| **Phase 3：前端对接与全量联调** | 复用精简现有科技风 Vue 3 前端（增三端订阅切换与内存围栏监控） | 前后端测试 + 浏览器桌面/移动端验收 + `ponytail-review` 审查 |
| **Phase 4：`xjp` 灰度切换与 24h 耐久观察** | 保留 v1 停用态回滚点 → 部署单二进制 v2 → 端口/UUID 兼容验证 | `xjp` 实机 `RSS < 90 MiB`、`Swap = 0 MiB`、客户端延迟与吞吐验收通过 |

---

## 七、待决策点（留待新对话确认）

1. **架构路线**：主推 **方案 A（纯 Go 单二进制）** vs 保留 `XHTTP` 的 **方案 C（+裸 `xray-core`）** vs **方案 B（+`mihomo`）**。
2. **移除 `3x-ui` 与 `Caddy`**：是否确认彻底移除并由网关原生替代。
3. **端口兼容与默认出口数**：`xjp` 是否保留现有固定公网端口与账号/UUID 兼容；活跃出口保持 `3` 条还是扩至 `4 ~ 5` 条。
4. **开发分支方式**：当前仓库开独立分支（如 `v2-rewrite`）还是新建独立仓库。
