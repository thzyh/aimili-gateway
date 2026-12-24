# 运维、稳定性与高可靠架构说明（v1 基线）

> **说明**：本文档记录当前 `main` 分支（v1 多进程形态）的稳定性与运维机制；v2（方案 A++，纯 Go 单二进制）架构与实机压测结论请直接查阅 [`docs/superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md`](./superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md)。

本文档说明 Aimili Gateway v1 在低配 VPS（512 MiB 内存起）上实现长期无人值守运行的核心机制、监控模型、24–72 小时稳定性长测方法以及灰度部署与回滚清单。

## 一、核心稳定性与先建后拆（Make-Before-Break）

1. **高并发代理转发与严格出口隔离（`services/aimili-egress/proxy_server.py`）**
   - 双向数据转发采用 `selectors.DefaultSelector()`，消除 Linux `select.select` 的 1024 FD 上限，保留半关闭（`SHUT_WR`）、部分写重试、背压高水位与空闲超时回收。
   - 严格出站隔离：动态设备解析为空或 `SO_BINDTODEVICE` 不可用时直接拒绝连接并报错，禁止回落至 VPS 默认公网网卡直出。
   - 隧道 DNS 缓存采用有界 `OrderedDict` LRU + TTL 淘汰，避免满容整表清空造成全隧道解析抖动。
   - `ConnRegistry` 支持运行代际（generation）隔离与平滑排空（`drain_generation`），允许新旧连接分代管理。

2. **普通出口动态设备绑定与热备晋升（`services/aimili-egress/vpngate_manager.py`）**
   - 普通槽位与专属备用代理监听均使用动态出站设备引用及 `ready_event` 就绪同步；切换出站 TUN 时不再关闭本地监听端口，消除旧版固定 `1.05s` 停端口空窗。
   - 热备晋升受 `slot_operation_lock` → `standby_operation_lock` 固定锁序保护，晋升后必须实测槽位 SOCKS 链路通过并记录真实正延迟后才标记 `egress_ok=True`；未通过则回收本次提升并继续恢复。
   - 期望策略与当前运行状态解耦：跨国或机房兜底晋升时保留用户原有 `desired_country` / `desired_proxy_type`，并标记 `fallback_active`、`fallback_reason` 与 `fallback_since`。

3. **先建后拆（Make-Before-Break）与资源保护**
   - 健康普通出口手动替换与健康专属热备替换均先在隔离的临时 TUN / 路由表拨号并验证 `check_interface_exit_ip`（强制 `--noproxy * --ipv4`），通过后再原子切换并复测正式 SOCKS 端口，随后在后台异步排空旧代际连接并回收旧隧道。
   - 若新候选拨号或验通失败，或宿主机可用内存低于 `96 MiB`，均保留原健康出口或健康热备不变。

4. **OpenVPN 生命周期与组件级自愈**
   - 长生命周期隧道自动注入 `--persist-tun` 与 `--keepalive 10 45`（若 `.ovpn` 未声明），降低短时重连路由黑洞风险；策略路由清理循环删除同名表残留规则。
   - 健康检查检测到普通槽位 OpenVPN 进程退出时立即触发热备晋升恢复；检测到 TUN 正常但本地 SOCKS 异常时优先仅重启本地 SOCKS 监听，避免误杀健康隧道。

5. **节点质量评分、共享分级冷却与有界恢复状态机**
   - `recovery_policy.py` 使用严格正延迟（`0`/缺失视为未知而非 `0ms`）与可解释 0–100 质量分（贝叶斯平滑成功率、掉线惩罚、正延迟、IP 类型与新鲜度）。
   - `egress_repair.py` 引入跨槽位共享持久 `global_cooldowns`（阶梯退避 `600s → 3600s → 21600s → 86400s`），不随健康切换清空，且将 `resource_pressure`、`probe_target` 与节点自身故障隔离，避免误杀健康节点。
   - `recovery_budget_exhausted` 在冷却期满且宿主机内存充裕时支持有界自动复评；人工显式锁定态（`manual_locked`）不受影响。

6. **后台独立对账与事务边界（`internal/orchestrator/`）**
   - Go 控制面启动 30 秒周期的独立后台对账循环（`StartBackgroundSync`），无需打开浏览器即可持续同步运行态漂移。
   - 主连接事务提交后，若 3x-ui 订阅名称等非关键元数据刷新失败，不再回滚已提交的数据面，而是进入可重试延迟同步队列（指数退避 `5s → 15s → 30s → 60s → 120s`）。
   - 单个故障槽位不再阻断其他健康槽位的对账刷新。

## 二、四层健康模型与运行监控（`/monitor`）

管理界面新增 **运行监控** 页面（`/monitor`），实时调用 `GET /api/v1/system/monitor` 展示四层真实状态与资源水位：

| 层级 | 说明 | 状态语义 |
| --- | --- | --- |
| 1. 公网入口可达性 | 客户端 → 域名 / 端口 / 公网回程 | 服务端本机永远诚实标注为 **未验证**（需外部客户端或独立观测点验证） |
| 2. 3x-ui / Xray 代理服务 | 代理入站、路由与凭据同步 | 基于 3x-ui 探测器的真实状态 |
| 3. VPN 隧道层 | OpenVPN 进程、TUN 设备与策略路由 | 基于活动固定出口聚合 |
| 4. 真实出口链路 | 经指定隧道的 SOCKS 实测结果 | 基于活动出口真实出网探测 |

同时展示 Linux 宿主机真实内存、Swap、磁盘、CPU/Load1、内核 `conntrack`、文件描述符（FD）以及 Go 后台对账与近期事件流；非 Linux 环境无 `/proc` 时明确显示不可用，不生成模拟数据。

## 三、24–72 小时稳定性长测（Soak Test）

项目提供零外部依赖的长测脚本 [`scripts/soak-test.py`](../scripts/soak-test.py)，可用于测试环境持续采样并验证内存、FD、Conntrack 与接口延迟趋势：

```bash
# 本地自检脚本参数与汇总逻辑（不发起网络请求）
python3 scripts/soak-test.py --dry-run

# 针对测试环境执行 24 小时连续采样（每 60 秒记录一条 JSONL）
AIMILI_BASE_URL="https://<your-test-host>" \
AIMILI_USERNAME="<admin>" \
AIMILI_PASSWORD="<password>" \
python3 scripts/soak-test.py --hours 24 --interval 60 --output ./soak-24h.jsonl
```

长测验收建议重点核查：
- `http_error_samples == 0` 且无持续上升的 `fd_max` 或单调下降的 `memory_avail_mib`。
- 模拟单出口进程终止、热备失效、手动替换后，固定公网端口不变、热备及时补齐、无孤儿 OpenVPN 进程或重复 `ip rule`。

## 四、测试节点灰度部署与回滚清单

> **注意**：执行任何远程 VPS 部署前，必须先人工核对当前域名 DNS 解析与 `~/.ssh/config` 主机映射一致（避免误连旧 IP），并获得明确部署授权。

### 部署前核对
1. 核对目标主机 DNS 与 SSH 目标 IP 一致（例如确认当前活跃验证主机 `xjp` 的公网 IP 与配置一致）。
2. 在目标 VPS 备份：
   - `/var/lib/aimili-gateway/`（SQLite 数据库及配置）
   - `/opt/aimili-gateway/` 当前二进制与 Python 出口引擎目录
   - `/etc/x-ui/` 或 3x-ui 数据库备份
3. 校验本地构建的 Linux AMD64 二进制 SHA256 与前端静态资源已正确嵌入。

### 灰度更新步骤
1. 上传新版 `aimili-gateway`、`aimili-gateway-admin` 与 `services/aimili-egress/*.py` 至临时目录并校验 SHA256。
2. 原子替换目标文件，重启 `aimili-egress` 与 `aimili-gateway` 服务。
3. 验证：
   - `systemctl is-active aimili-egress aimili-gateway x-ui caddy`
   - 登录 Web 控制台检查 `/`、`/socks5h`、`/monitor`、`/settings`
   - 核对主连接与全部普通出口公网端口不变、客户端订阅与实际代理连通性（外部客户端测速）。

### 快速回滚步骤
1. 停止 `aimili-gateway` 与 `aimili-egress`。
2. 恢复备份的二进制、Python 出口引擎文件及数据库快照（如发生结构变更）。
3. 重启服务并再次确认 `systemctl status` 及客户端连通性。
