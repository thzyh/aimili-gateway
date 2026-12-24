# Aimili Gateway 现状快照与 v2 完全重构交接文档（2026-12-24）

本文档为跨会话推进 **Aimili Gateway v2（方案 A++，面向 512 MiB 小机的纯 Go 单二进制完全重构）** 的权威交接入口。正式架构蓝图见 [`docs/superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md`](../superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md)。

---

## 一、项目现状与外部依赖定论

- **本地仓库路径**：`D:\Antigravity\项目\aimili-gateway`
- **远程仓库**：`https://github.com/thzyh/aimili-gateway.git`（基线分支 `main`）
- **本机构建适配**：Windows 宿主机采用 Docker `golang:1.26-alpine` 交叉编译 Linux AMD64 静态二进制；前端使用本机 Node.js / Vite 构建。
- **原外部依赖处置结论（v2 方案 A++）**：
  - **`3x-ui`**：**彻底不再依赖、不再需要**。原入站与订阅职责完全由内嵌 `sing-box` 入站引擎 + Go 原生三端订阅（v2rayN / Clash / Shadowrocket）取代。
  - **`aimili-vpngate`（已并入仓库的 `services/aimili-egress`）**：**彻底不再依赖、不再需要**。原 13,488 行 Python 管理器与系统 `openvpn` 子进程完全由纯 Go `bclswl0827/govpn`（SoftEther 原生 TLS 主力 + OpenVPN 自动回退）取代。
  - **`Caddy`**：**彻底不再依赖、不再需要**。改为 Go 原生 `acme/autocert` 自动 HTTPS（并把证书直接复用于 `Hysteria2` 入站，同时保留无域名/反代自签回退）。

---

## 二、`xjp` 实机优化与 Phase 0 全量压测铁证（2026-12-24 实测）

### 1. `xjp` 当前环境（已瘦身，零业务残留）

- **主机规格**：DigitalOcean SGP1，Ubuntu 24.04.5 LTS x86_64，1 vCPU，`458 MiB` 物理内存。
- **已完成 OS 层零成本瘦身**：
  - 停用并禁用 `multipathd`、`ModemManager`、`udisks2`、`unattended-upgrades`、`rsyslog`、`do-agent`、`polkit`；限制 `systemd-journald`（磁盘 50M / 内存 16M）。
  - 启用内核原生 **`zswap`（`zstd` 压缩，最大池 25%）** + **`512 MiB /swapfile`**（`vm.swappiness=10`）。
  - **实测效果**：可用物理内存从 `273 MiB` 提升至 **`341 ~ 352 MiB`**（立省 **~80 MiB**），日常 `Swap = 0 MiB`。

### 2. 升级版 Phase 0 三引擎全量压测成绩（驱动方案定案的核心依据）

在 `xjp` 上使用同一批 20 个实时 VPN Gate 住宅/志愿者节点，完成三引擎横评、6 隧道并发负载、100 次建拆防泄漏与 2.5 小时跨重协商耐久测试：

| 引擎 | 20 节点连通率 | 100 次建拆成功率 | 6 隧道峰值 RSS / 1 vCPU | 百次建拆 RSS 净增 / 协程泄漏 | 2.5h（150m）裸连耐久观察 |
|---|---:|---:|---:|---:|---|
| **`govpn-softether`**（SoftEther 原生 TLS） | **18 / 20 (90%)** | **97 / 100 (97%)** | **24.2 MiB** / 11.7% | **+0.6 MiB / +0** | 峰值带宽 17.83 Mbps；62m/105m 存在 1h+ 会话老化，需 45m 主动刷新 |
| **`govpn-openvpn`**（OpenVPN） | 5 / 20 (25%) | 65 / 100 (65%) | 23.1 MiB / 4.8% | **+0.5 MiB / +0** | 1 路 150/150 (100%)，1 路 55m 断连后自动清路由报错 |
| **`sing-openvpn`**（OpenVPN） | 5 / 20 (25%) | 59 / 100 (59%) | 23.1 MiB / 11.7% | **+0.6 MiB / +0** | 1 路 149/150，1 路精确在 **120.0m 整** 静默假死 |

- **2.5 小时 6 隧道并发总内存曲线**：起点 `22.5 MiB` → 峰值 **`25.2 MiB`** → 结束 `22.2 MiB`，全程 **`0.0 MiB Swap`**，零泄漏。
- **核心结论**：放弃仅押注 `sing-openvpn`，出口层统一采用 **`bclswl0827/govpn`（SoftEther 原生 TLS 主力 + OpenVPN 自动回退 + 45m 主动无感会话刷新）**。

---

## 三、已拍板的 4 项最终决策（定案）

1. **架构路线**：**方案 A++（纯 Go 单二进制）**——控制面/SQLite/前端 + `govpn` 双协议出口池 + 薄嵌入 `sing-box` 入站（`VLESS+REALITY Vision` / `Hysteria2` / `SOCKS5H` + 可选 `AnyTLS`，自定义 `SlotOutbound` 零重载）+ `autocert` + 原生三端订阅。
2. **彻底移除外部重型组件**：确认彻底移除 `3x-ui`、`Caddy` 及原 Python `services/aimili-egress` 体系。
3. **出口与热备策略**：默认 **4 条活跃出口**，默认支持在 **共享热备池（如 N+1/N+2）** 与 **1:1 专属热备** 之间切换。
4. **分支策略**：在当前仓库开 **`v2-rewrite`** 分支开发验收后合入 `main`。
5. **科技风前端最终视觉与技术定案**：保留 `Vue 3 + Vite 7 + TypeScript`；采用 **方案二暗夜蓝黑霓虹青配色 + 方案三 Bento 控件布局（左 2×2 活跃出口 + 共享/专属热备条，右一键三端订阅与二维码/健康环）+ 方案一全宽单列候选节点池**；全部界面描述与提示统一使用**简体中文**；全本地 GPU 轻动效 + 低频 SSE 增量推送，确保零 VPS 性能拖累。

---

## 四、当前阶段与下一步入口

- **已完成**：OS 瘦身、Phase 0 全量压测、69 份过时历史文档清理、`AGENTS.md` 精简适配、方案 A++ 与科技风前端全套定案（已提交并推送 `main`）。
- **下一步**：在 `v2-rewrite` 分支确认正式 Go/npm 依赖授权后，按 Phase 1 → Phase 2 → Phase 3 → Phase 4 推进实现与 `xjp` 实机验收。
