# 任务交接文档

本目录保存 Aimili Gateway 跨会话继续开发时使用的精简交接入口，只记录当前有效状态、实机验证结论、已定案决策与下一阶段入口。

## 当前入口

- [`2026-12-24-v2-refactor-handoff.md`](./2026-12-24-v2-refactor-handoff.md)：v1 基线快照、`xjp` OS 瘦身与 Phase 0 三引擎全量压测结论、已拍板的 v2 方案 A++ 最终决策及 `v2-rewrite` 启动入口（正式架构方案见 [`docs/superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md`](../superpowers/specs/2026-12-24-v2-512mb-refactor-architecture.md)）。

## 使用约束

- 新会话开始时先通读当前交接文档与正式架构方案，再核对本地 Git 与目标主机实时状态；文档与最新实测冲突时以实时事实为准。
- 交接文档严禁包含密码、Cookie、UUID、私钥、随机后台路径或完整订阅链接。
- 提交前建议执行 `git diff --check`。
