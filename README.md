# Aimili Gateway

Aimili Gateway 是自托管的 VPN 出口和代理管理面板。它统一管理 OpenVPN 出口，并通过 3x-ui/Xray 提供节点订阅与 SOCKS5H 代理。

- 管理主连接、普通出口和专属热备用，支持出口检测、先建后拆换节点、本地二维码导出和故障自动接管。
- 按国家刷新候选节点，查看真实出口 IP 与分层延迟；在 **运行监控**（`/monitor`）查看四层健康模型、VPS 资源水位和后台对账事件，在 **高级设置** 中调整候选池容量与恢复策略。
- 管理 SOCKS5H 来源限制、统一账户和 TOTP，在网页检测并安装签名更新。

详细稳定性机制、四层健康监控、24–72 小时稳定性长测（`scripts/soak-test.py`）及灰度发布与回滚清单见 [运维与高可靠架构说明](docs/operations-and-reliability.md)。

## VPS 一键部署

在空白的 Ubuntu 24.04（x86_64）VPS 上执行：

```bash
curl -fsSL https://raw.githubusercontent.com/thzyh/aimili-gateway/main/deploy/vps/install.sh | sudo bash
```

- **访问方式**：默认使用本机公网 IP 和本地 CA。使用域名时，先将 DNS A 记录指向 VPS 公网 IPv4，并开放 TCP 80、443。
- **SOCKS5H 来源限制**：直接回车关闭限制，输入客户端公网 IPv4 则仅允许该来源。两种模式都需要代理账号密码。
- **部署结果**：默认 4 个普通出口加 1 个主连接。安装器验证发布包签名，尝试启用并持久化 BBR，并在首次交互安装成功后显示网页地址和管理员凭据。

安装日志位于 `/var/log/aimili-gateway/install.log`。非交互参数见 [VPS 命令手册](docs/commands.md#首次一键部署会问什么)。

## 通用管理命令 `aimili`

部署完成后，在 VPS 的 SSH 终端运行：

```bash
aimili
```

| 选项 | 操作 |
| --- | --- |
| `1` / `2` | 查看部署状态、访问地址和当前版本 |
| `3` / `4` | 查看服务状态和日志 |
| `5` | 管理账户和 TOTP。查看当前密码时，在账户菜单选 `1` 并输入“显示” |
| `6` | 更换已解析的域名。操作前核对安装入口与本机版本，会短暂重启服务 |
| `7` / `8` | 确认后重启指定服务，或查看网页更新说明 |
| `0` | 退出 |

脚本可用 `aimili status --json` 和 `aimili version --json` 读取状态和版本，去掉 `--json` 可查看文字输出。完整菜单及域名切换步骤见 [VPS 命令手册](docs/commands.md#安装后的统一管理)。

## 日常更新

登录网页后进入 **高级设置 → 检测更新**。发现签名新版本后，确认安装即可查看进度。更新可能短暂中断代理，失败时更新器会尝试回滚。更新受阻时查阅 [升级路径](docs/upgrade.md)。

在已有部署上重跑一键命令会进入安装流程，可能重写受管配置并重启服务。日常升级使用网页更新，更换域名使用 `aimili` 菜单。

## 本地开发

后端使用 Go 1.26 和 SQLite，前端使用 Vue。首次构建时先生成 Go 二进制要嵌入的前端资源。

```bash
npm ci --prefix web
npm test --prefix web
npm run build --prefix web
go test -race ./...
go build ./cmd/aimili-gateway ./cmd/aimili-gateway-admin
```

控制台入口在 [`cmd/aimili-gateway`](cmd/aimili-gateway)，出口引擎在 [`services/aimili-egress`](services/aimili-egress)，部署脚本在 [`deploy/vps`](deploy/vps)。
