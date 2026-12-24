# 任务交接文档

本目录保存 Aimili Gateway 跨任务窗口继续开发时使用的精简交接资料。交接文档只记录当前有效目标、已验证状态、约束、风险和下一任务入口，不替代正式设计、实施计划或验证记录。

## 当前入口

- `2026-12-24-v2-refactor-handoff.md`：当前本地仓库基线、`xjp` 512 MiB 实机内存诊断、生产保护红线、v2 完全重构调研结论、待决策点及新对话接续入口（正式架构方案见 [`docs/superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md`](../superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md)）。

## 历史交接

- `2026-09-05-current-state-handoff.md`：v1 迭代阶段（2026-09 至 2026-11）的历史交接记录，保留备查，不再作为当前最新入口。
- `2026-08-29-main-switch-protocol-modes-handoff.md`：主连接安全切换与每出口独立协议模式的历史交接；其后续实现已经完成，不再作为当前状态入口。

## 使用方法

新任务应先完整阅读对应交接文档，再重新只读核对本地仓库与生产环境。实际状态与交接快照冲突时，以新任务的最新检查结果为准。

## 验证与限制

- 提交前执行 `git diff --check`。
- 交接文档不得包含密码、Cookie、UUID、私钥、随机后台路径或完整订阅链接。
- 正式设计、实施计划和生产验收分别存放在 `docs/superpowers/specs`、`docs/superpowers/plans` 和 `docs/verification`。
