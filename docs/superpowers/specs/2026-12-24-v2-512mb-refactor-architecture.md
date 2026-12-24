# Aimili Gateway v2：面向 512 MiB 小机的纯 Go 单二进制架构方案（方案 A++）

- **状态**：全面定案（Phase 0 压测通过，方案 A++ 与科技风前端最终方案均已由用户拍板，准备在 `v2-rewrite` 分支实施）
- **更新日期**：2026-12-24
- **关联交接文档**：[`docs/handoffs/2026-12-24-v2-refactor-handoff.md`](../../handoffs/2026-12-24-v2-refactor-handoff.md)
- **适用目标**：512 MiB 低配 VPS（1 vCPU，458 MiB 物理内存，当前验证主机 `xjp`）长期无人值守多出口住宅 VPN 网关

---

## 一、重构动因：v1 多进程瓶颈与实机瘦身基线

v1 架构在 512 MiB 小机上同时拼接 Go 控制面 + 13,488 行 Python 出口引擎（`aimili-egress`）+ `3x-ui` + `xray-core` + `Caddy` + 6×`openvpn` 子进程，共 10 进程 / 115 线程，合计占用 **`308.8 MiB`（含 `96.4 MiB` Swap）**；围绕 `3x-ui` 的胶水与协议事务代码超过 4,800 行，导致跨进程状态漂移、Swap 抖动与内核策略路由/DNS 黑洞频发。

通过先在 `xjp` 执行 OS 层零成本瘦身（停用 `multipathd` / `ModemManager` / `udisks2` / `unattended-upgrades` / `rsyslog` / `do-agent` / `polkit`，启用内核原生 `zswap(zstd)` + `512 MiB` 兜底 Swap），宿主机可用物理内存已由 `273 MiB` 提升至 **`341 ~ 352 MiB`**，为 v2 单二进制提供了极为充裕的物理内存空间。

---

## 二、Phase 0 三引擎实机压测铁证（决定底层技术选型）

2026-12-24 在 `xjp` 上使用同一批 20 个实时 VPN Gate 住宅/志愿者节点，完成三引擎同场横评、6 隧道并发负载、100 次建拆防泄漏与 2.5 小时（150 分钟）跨重协商耐久测试：

| 引擎 | 20 节点连通率 | 100 次建拆成功率 | 峰值下载 | 6 隧道峰值 RSS / 1 vCPU | 百次建拆 RSS 净增 / 协程泄漏 | 2.5h 裸连耐久实测 |
|---|---:|---:|---:|---:|---:|---|
| **`govpn-softether`**（SoftEther 原生 TLS） | **18 / 20 (90%)** | **97 / 100 (97%)** | **17.83 Mbps** | **24.2 MiB** / 11.7% | **+0.6 MiB / +0** | 62m / 105m 存在 1h+ 会话老化，需主动刷新 |
| **`govpn-openvpn`**（OpenVPN） | 5 / 20 (25%) | 65 / 100 (65%) | 15.06 Mbps | 23.1 MiB / 4.8% | **+0.5 MiB / +0** | 1 路 150/150 (100%)，1 路 55m 断连自动清路由 |
| **`sing-openvpn`**（OpenVPN） | 5 / 20 (25%) | 59 / 100 (59%) | 13.30 Mbps | 23.1 MiB / 11.7% | **+0.6 MiB / +0** | 1 路 149/150，1 路精确在 **120.0m 整** 静默假死 |

- **2.5 小时 6 隧道长跑内存**：全程峰值 **`25.2 MiB RSS`、`0.0 MiB Swap`**，结束回落至 `22.2 MiB`，彻底证实纯 Go 用户态 gVisor 路线无内存泄漏风险。
- **关键选型修正**：VPN Gate 服务端底层即 SoftEther Server，其 OpenVPN 兼容层频繁返回 `AUTH_FAILED`；改以 **`bclswl0827/govpn`（SoftEther 原生 TLS 主力 + OpenVPN 自动回退）** 作为统一出口引擎，可将有效住宅节点池放大 3 倍以上，同时避免单独引入 `sing-openvpn`。

---

## 三、已定案架构蓝图：方案 A++（纯 Go 单二进制引擎）

```mermaid
flowchart LR
    Client["客户端 (v2rayN / Clash / Shadowrocket / SOCKS5H)"]
    Browser["浏览器科技风控制台 (HTTPS / autocert)"]

    subgraph SingleBin["Aimili Gateway v2（单 Go 1.26 二进制 · 预计 50~75 MiB RSS · 0 Swap）"]
        WebUI["内嵌全新科技风前端 + 鉴权 + 原生三端订阅 (v2rayN / Clash / Shadowrocket)"]
        Ctrl["控制面与状态机 (SQLite · 48h 历史家宽库 · 收藏 · 评分 · 主动 45m 刷新 · 告警)"]
        Inbound["薄嵌入 sing-box 入站 (VLESS+REALITY Vision / Hysteria2 / SOCKS5H + AnyTLS)"]
        SlotOut["自定义 SlotOutbound + SlotRouter (微秒级 active/standby 指针切换 + 有界排空)"]
        Pool["govpn 双协议出口池 (SoftEther 原生 TLS 主力 + OpenVPN 自动回退 · 私有 gVisor 栈)"]
        Probe["L0/L1/L2 分层漏斗探测 & 1 vCPU 并发信号量"]

        WebUI <--> Ctrl
        Ctrl --> SlotOut
        Ctrl --> Probe
        Ctrl --> Pool
        Inbound --> SlotOut
        SlotOut --> Pool
    end

    Browser --> WebUI
    Client --> Inbound
    Pool --> VPNGate["VPN Gate 住宅/志愿者出口 (SoftEther TLS / OpenVPN)"]
    Probe --> VPNGate
```

### 七大核心设计原则（融合实机验证与生态精华）

1. **彻底移除历史外部重型依赖**：不再依赖 `3x-ui`、`Caddy` 与原 `aimili-vpngate`（`services/aimili-egress` Python/OpenVPN）；全栈收敛为 1 个静态 Linux AMD64 二进制 + 1 个零 root systemd unit（`CAP_NET_BIND_SERVICE`）。
2. **`govpn` 双协议出口池 + 45 分钟主动无感刷新**：
   - 每个节点优先探测并拨号 **SoftEther 原生 TLS**（90% 连通率），不可用时自动回退 **OpenVPN**；
   - 针对 2.5h 耐久测试发现的 1h~2h 公共节点 DHCP/会话老化问题，每条在线隧道运行满 **45~50 分钟**后，后台在同节点或热备上无感建立新 session 验真，`< 1 µs` 原子切换指针并排空旧连接（Make-Before-Break）；探活连续 2 次超时或报 `no route to host` 立即毫秒级切热备。
3. **默认 4 条活跃出口 + 可切换热备模式**：
   - 默认运行 **4 条活跃出口**；
   - 原生支持在 **共享热备池（如 N+1 / N+2，极致省内存）** 与 **1:1 专属热备** 之间自由切换。
4. **薄嵌入 `sing-box` 入站 + 自定义 `SlotOutbound`（零重载热切）**：
   - 仅复用 `sing-box` 入站协议（`VLESS+REALITY Vision` / `Hysteria2` / `SOCKS5H`，可选 `AnyTLS`），不加载 GeoIP/GeoSite、ClashAPI 或外部规则引擎；
   - 通过 `outbound.Registry` 注册自定义 `SlotOutbound` 对接 `SlotRouter`，通过独立接口层隔离上游 API 变动；单槽切换公网协议时仅局部重建该槽位 Listener，零中断其他健康出口。
5. **证书复用与原生三端订阅**：
   - 有直连域名时通过 Go `acme/autocert` 自动签发并续期 TLS 证书，**面板 HTTPS 与 `Hysteria2` 入站直接复用同一张有效证书**（客户端免 `insecure=1`）；无域名或经反代时自动回退自签/手动证书。
   - 网关原生持久化 REALITY 密钥、UUID、端口与订阅 Token，原生输出 **v2rayN / Clash(Mihomo) / Shadowrocket** 三端订阅与本地二维码。
6. **内存 + 1 vCPU 双围栏与三层探测漏斗**：
   - 内存：`GOMEMLIMIT` 硬围栏 + `/proc/meminfo` 分层调度 + 限制单隧道 gVisor TCP 收发缓冲上限；
   - CPU：严格限制 **后台握手并发 ≤ 2、带宽测速并发 = 1**，活跃业务高吞吐期间自动降频后台探测；
   - 探测漏斗：`L0`（CSV + `public-vpn-*` 降权 + 48h 历史稳态家宽库 + `ip-api /batch` 6h 缓存）→ `L1`（轻量 TCP/UDP 端口 RTT 筛除死节点）→ `L2`（仅对 Top 候选单并发拉起临时隧道验真并立即释放）。
7. **科技风前端彻底重塑（最终定案，零 VPS 运行负担）**：
   - **技术栈**：保留轻量 `Vue 3 + Vite 7 + TypeScript`，引入按需原子样式与轻量图标，手写轻量 SVG 波形图与环形遥测（不引入 ECharts / WebGL），预压缩（`.gz`/`.br`）嵌入 Go 二进制。
   - **视觉与布局组合**：
     - **整体配色与光效（方案二 Cyber-HUD 体系）**：深邃暗夜蓝黑底（`#040814`）+ 微细网格 + 霓虹冰青（`#00F0FF`）与电光翡翠绿（`#00FF9D`）微光边框与状态呼吸灯；
     - **核心控件布局（方案三 Bento 玻璃卡片体系）**：顶部紧凑悬浮导航与 VPS 内存/Swap/出口状态胶囊；左侧 2×2 活跃出口玻璃卡片（含迷你实时波形图、协议标签、换节点/测速快捷操作）及下方「共享/1:1 热备池」切换条；右侧常驻「一键三端订阅（v2rayN / Clash / Shadowrocket）+ 本地二维码 + 健康度环形图」卡片；
     - **候选节点池（方案一全宽单列紧凑数据表）**：单列全宽表格展示，包含状态/收藏星标、国家与节点信息、质量分进度条、协议徽章、延迟与快捷操作（不使用双列）；
     - **语言规范**：全部界面文案、状态标签、按钮、提示与错误信息统一使用**简体中文**。
   - **零 VPS 损耗策略**：全部动画由浏览器本地 GPU 合成（CSS `transform`/`opacity`、脉冲呼吸点、边框微流光）；前后端采用单条轻量 SSE 增量推送（3~5 秒节流，页面切后台自动暂停）。

---

## 四、内存预算对比（v1 实测 vs v2 方案 A++）

| 模块 | v1 实测 | v2 方案 A++（基于 Phase 0 实机数据投影） |
|---|---:|---:|
| Go 控制面 + SQLite + 前端 + 原生订阅 + `autocert` | 13.9 MiB | ~18 – 22 MiB |
| Python 出口管理器 (`aimili-egress`) + `3x-ui` + `Caddy` | **216.1 MiB** | **0 MiB（彻底删除）** |
| 入站引擎（v1 `xray-core` → v2 薄嵌入 `sing-box`） | 35.2 MiB | ~12 – 18 MiB |
| 6 条出口/热备隧道（v1 6×`openvpn` → v2 `govpn` gVisor） | 43.6 MiB | **~20 – 25 MiB（Phase 0 实测峰值 25.2 MiB）** |
| **业务栈总占用** | **308.8 MiB (含 96.4M Swap)** | **~50 – 75 MiB RSS (0 MiB Swap)** |

---

## 五、分阶段实施路线（`v2-rewrite` 分支）

| 阶段 | 核心交付物 | 验收标准 |
|---|---|---|
| **Phase 0（已完成）** | `xjp` OS 瘦身 + 三引擎 20 节点横评 / 百次建拆 / 2.5h 耐久测试 | 已全部通过，确立 `govpn` 双协议核心与 45m 主动刷新策略 |
| **Phase 1：核心隧道引擎与采集调度** | `govpn` 双协议 `TunnelProvider`、`SlotRouter`（原子切指针+排空+45m 刷新）、共享/1:1 热备切换、L0/L1/L2 漏斗与 48h 家宽库 | Go 单测 + 故障注入与防泄漏回归全通 |
| **Phase 2：薄嵌入 `sing-box` 入站 + 订阅 + `autocert`** | 4 默认出口固定端口入站、自定义 `SlotOutbound`、三端订阅与证书复用 | 全链路实测通畅、DNS 零泄露、协议单槽热切无感 |
| **Phase 3：全新科技风前端落地与联调** | 按选定效果图完成新控制台实现、低频 SSE/JSON 遥测、三端订阅与二维码 | 前端单测 + 构建 + 真实浏览器桌面/移动端验收 + `ponytail-review` |
| **Phase 4：`xjp` 全新实机部署与 24h 耐久验收** | 单二进制零 root systemd 部署、4 活跃出口 + 热备实跑 24h | `RSS < 90 MiB`、`Swap = 0`、跨 1h/2h 主动刷新零断流 |
