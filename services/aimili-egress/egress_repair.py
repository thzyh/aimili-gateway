"""持久化每个出口的自动修复状态与跨槽位共享分级冷却表。"""

from __future__ import annotations

import json
import threading
import time
from pathlib import Path
from typing import Any, Callable
import recovery_policy

MAX_GLOBAL_COOLDOWNS = 512
MAX_COOLDOWN_SECONDS = 86400
NON_NODE_FAILURE_SCOPES = frozenset({"resource_pressure", "probe_target"})


class RepairStore:
    """持久化出口修复状态机与共享候选冷却，避免健康切换清空坏节点记录。"""

    def __init__(self, path: Path, now: Callable[[], float] = time.time):
        self.path = path
        self.now = now
        self.lock = threading.RLock()

    def _read(self) -> dict[str, Any]:
        try:
            document = json.loads(self.path.read_text(encoding="utf-8"))
        except (OSError, UnicodeDecodeError, json.JSONDecodeError):
            return {"version": 1, "egresses": {}, "global_cooldowns": {}}
        if not isinstance(document, dict) or not isinstance(document.get("egresses"), dict):
            return {"version": 1, "egresses": {}, "global_cooldowns": {}}
        if not isinstance(document.get("global_cooldowns"), dict):
            document["global_cooldowns"] = {}
        return document

    def _write(self, document: dict[str, Any]) -> None:
        self.path.parent.mkdir(parents=True, exist_ok=True)
        temporary = self.path.with_suffix(self.path.suffix + ".tmp")
        temporary.write_text(
            json.dumps(document, ensure_ascii=False, indent=2),
            encoding="utf-8",
        )
        temporary.replace(self.path)

    def _prune_global_cooldowns(self, document: dict[str, Any], now: float) -> dict[str, dict[str, Any]]:
        raw = document.get("global_cooldowns")
        if not isinstance(raw, dict):
            raw = {}
        pruned: dict[str, dict[str, Any]] = {}
        for candidate_id, entry in raw.items():
            cid = str(candidate_id or "").strip()
            if not cid or not isinstance(entry, dict):
                continue
            until = float(entry.get("until") or 0)
            updated = float(entry.get("updated_at") or until)
            # 保留尚未到期的冷却，以及 24 小时内的历史失败阶梯以便连续失败升级退避
            if until > now or (now - updated < MAX_COOLDOWN_SECONDS and int(entry.get("failures") or 0) > 0):
                pruned[cid] = dict(entry)
        if len(pruned) > MAX_GLOBAL_COOLDOWNS:
            ordered = sorted(
                pruned.items(),
                key=lambda item: (float(item[1].get("until") or 0), float(item[1].get("updated_at") or 0)),
                reverse=True,
            )
            pruned = dict(ordered[:MAX_GLOBAL_COOLDOWNS])
        document["global_cooldowns"] = pruned
        return pruned

    def get(self, egress: str) -> dict[str, Any]:
        with self.lock:
            row = self._read()["egresses"].get(str(egress), {})
            return dict(row) if isinstance(row, dict) else {}

    def claim(self, egress: str, candidate_id: str, country: str) -> bool:
        """领取本次故障唯一的自动修复机会；已经领取或待人工时返回 False。"""
        key = str(egress)
        candidate_id = str(candidate_id or "").strip()
        country = str(country or "").strip().upper()
        with self.lock:
            document = self._read()
            current = document["egresses"].get(key, {})
            unresolved = (
                isinstance(current, dict)
                and current.get("status") in {"repairing", "manual_required"}
            )
            if unresolved:
                return False
            document["egresses"][key] = {
                "status": "repairing",
                "failed_candidate_id": candidate_id,
                "country": country,
                "attempt_count": 1,
                "attempted_at": self.now(),
                "replacement_candidate_id": "",
                "error_code": "",
            }
            self._write(document)
            return True

    def require_manual(
        self,
        egress: str,
        error_code: str,
        replacement_candidate_id: str = "",
        *,
        manual_locked: bool = False,
    ) -> None:
        with self.lock:
            document = self._read()
            current = document["egresses"].setdefault(str(egress), {})
            now = self.now()
            update_fields: dict[str, Any] = {
                "status": "manual_required",
                "attempt_count": max(1, int(current.get("attempt_count") or 0)),
                "replacement_candidate_id": str(replacement_candidate_id or ""),
                "error_code": str(error_code or "auto_repair_failed"),
                "finished_at": now,
            }
            if manual_locked:
                update_fields["manual_locked"] = True
            if update_fields["error_code"] == "recovery_budget_exhausted":
                update_fields["exhausted_at"] = now
            current.update(update_fields)
            self._write(document)

    def wait_for_standby(self, egress: str, candidate_id: str, country: str, *, allow_healthy: bool = False) -> bool:
        """幂等记录等待热备；周期检查不能重置故障时间预算。"""
        with self.lock:
            document = self._read()
            row = document['egresses'].get(egress, {})
            if row.get('status') in ('waiting_standby', 'manual_required'):
                return False
            if (
                row.get('status') == 'healthy'
                and not allow_healthy
                and str(row.get('candidate_id') or '').strip() != str(candidate_id or '').strip()
            ):
                return False
            document['egresses'][egress] = dict(
                status='waiting_standby', failed_candidate_id=candidate_id,
                country=country, started_at=self.now(), attempt_count=0,
                error_code='recovery_pending', recovery_version=2,
            )
            self._write(document)
            return True

    def requeue_for_standby(self, egress: str, candidate_id: str, country: str) -> bool:
        """将旧版一次性失败状态安全转交给已经就绪的专属备用。"""
        with self.lock:
            document = self._read()
            row = document["egresses"].get(str(egress), {})
            if (not isinstance(row, dict) or row.get("status") != "manual_required"
                    or row.get("recovery_version") == 2
                    or row.get("manual_locked") is True
                    or row.get("error_code") not in {"replacement_failed", "no_same_country_candidate", "repair_interrupted"}):
                return False
            document["egresses"][str(egress)] = dict(
                status="waiting_standby", failed_candidate_id=str(candidate_id or row.get("failed_candidate_id") or ""),
                country=str(country or row.get("country") or "").upper(), started_at=self.now(),
                attempt_count=0, error_code="recovery_pending", recovery_version=2,
                previous_error_code=str(row.get("error_code") or ""),
            )
            self._write(document)
            return True

    def reevaluate_budget_exhausted(
        self,
        egress: str,
        *,
        cooldown_seconds: int = 1800,
    ) -> bool:
        """仅对系统预算耗尽态执行有界冷却复评；绝不解锁人工显式锁定态。"""
        key = str(egress)
        with self.lock:
            document = self._read()
            row = document["egresses"].get(key, {})
            if not isinstance(row, dict) or row.get("status") != "manual_required":
                return False
            if row.get("manual_locked") is True:
                return False
            if row.get("error_code") != "recovery_budget_exhausted":
                return False
            now = self.now()
            exhausted_at = float(
                row.get("exhausted_at")
                or row.get("finished_at")
                or row.get("attempted_at")
                or 0
            )
            if exhausted_at > 0 and now - exhausted_at < max(60, int(cooldown_seconds)):
                return False
            row.update({
                "status": "retry_wait",
                "started_at": now,
                "attempt_count": 0,
                "next_attempt_at": now,
                "error_code": "budget_reevaluated",
                "reevaluation_count": int(row.get("reevaluation_count") or 0) + 1,
                "recovery_version": 2,
            })
            document["egresses"][key] = row
            self._write(document)
            return True

    def begin_round(self, egress: str, country: str, settings: dict) -> bool:
        with self.lock:
            document = self._read()
            row = document['egresses'].get(egress, {})
            now = self.now()
            if row.get('status') in ('manual_required', 'repairing'):
                return False
            if row.get('status') == 'healthy':
                row = {}
            started = row.get('started_at', now)
            if now - started >= settings['recoveryBudgetSeconds']:
                row.update(
                    status='manual_required',
                    error_code='recovery_budget_exhausted',
                    next_attempt_at=0,
                    exhausted_at=now,
                    finished_at=now,
                )
                document['egresses'][egress] = row
                self._write(document)
                return False
            if row.get('next_attempt_at', 0) > now:
                return False
            row.update(status='repairing', country=country, started_at=started,
                       attempted_at=now, recovery_version=2)
            document['egresses'][egress] = row
            self._write(document)
            return True

    def finish_round(self, egress: str, settings: dict, error_code: str) -> dict:
        with self.lock:
            document = self._read()
            row = document['egresses'].setdefault(egress, {})
            now = self.now()
            result = recovery_policy.failed_round(dict(
                startedAt=row.get('started_at', now),
                attempt=row.get('attempt_count', 0),
            ), now, settings, error_code)
            update_fields: dict[str, Any] = dict(
                status=result['status'],
                started_at=result['startedAt'],
                attempt_count=result['attempt'],
                next_attempt_at=result['nextAttemptAt'],
                error_code=result['lastErrorCode'],
                recovery_version=2,
            )
            if result['status'] == 'manual_required':
                update_fields['finished_at'] = now
                if result['lastErrorCode'] == 'recovery_budget_exhausted' or now - result['startedAt'] >= settings['recoveryBudgetSeconds']:
                    update_fields['exhausted_at'] = now
            row.update(update_fields)
            self._write(document)
            return dict(row)

    def cool_candidate(
        self,
        egress: str,
        candidate_id: str,
        seconds: int,
        *,
        scope: str = "node_global",
        reason: str = "",
    ) -> float:
        """记录候选冷却：区分节点自身故障（跨槽位分级冷却）与宿主机资源/探针问题（不误杀节点）。"""
        cid = str(candidate_id or "").strip()
        if not cid or scope in NON_NODE_FAILURE_SCOPES:
            return 0.0
        base_seconds = max(30, int(seconds or 600))
        with self.lock:
            document = self._read()
            now = self.now()
            row = document['egresses'].setdefault(str(egress), {})
            cooldowns = {key: until for key, until in row.get('cooldowns', {}).items() if until > now}

            if scope == "slot_policy":
                duration = min(base_seconds, 300)
                until = now + duration
                cooldowns[cid] = until
                row['cooldowns'] = cooldowns
                self._write(document)
                return until

            global_cooldowns = self._prune_global_cooldowns(document, now)
            prev = global_cooldowns.get(cid, {})
            failures = int(prev.get("failures") or 0) + 1
            multipliers = (1, 6, 36, 144)
            multiplier = multipliers[min(failures - 1, len(multipliers) - 1)]
            duration = min(MAX_COOLDOWN_SECONDS, base_seconds * multiplier)
            until = now + duration
            global_cooldowns[cid] = {
                "until": until,
                "failures": failures,
                "reason": str(reason or scope),
                "updated_at": now,
            }
            cooldowns[cid] = until
            row['cooldowns'] = cooldowns
            self._write(document)
            return until

    def record_candidate_success(self, candidate_id: str) -> None:
        """节点恢复成功后逐步解除全局冷却惩罚。"""
        cid = str(candidate_id or "").strip()
        if not cid:
            return
        with self.lock:
            document = self._read()
            global_cooldowns = document.get("global_cooldowns")
            if isinstance(global_cooldowns, dict) and cid in global_cooldowns:
                global_cooldowns.pop(cid, None)
                self._write(document)

    def active_cooldowns(self, egress: str = "") -> dict[str, float]:
        """合并返回全局与单出口的未过期冷却映射 {candidate_id: until}。"""
        with self.lock:
            document = self._read()
            now = self.now()
            merged: dict[str, float] = {}
            global_raw = document.get("global_cooldowns")
            if isinstance(global_raw, dict):
                for cid, entry in global_raw.items():
                    if not isinstance(entry, dict):
                        continue
                    until = float(entry.get("until") or 0)
                    if until > now:
                        merged[str(cid)] = until
            if egress:
                row = document["egresses"].get(str(egress), {})
                local_raw = row.get("cooldowns") if isinstance(row, dict) else {}
                if isinstance(local_raw, dict):
                    for cid, until in local_raw.items():
                        val = float(until or 0)
                        if val > now:
                            merged[str(cid)] = max(merged.get(str(cid), 0.0), val)
            return merged

    def is_candidate_cooled(self, candidate_id: str, egress: str = "") -> bool:
        cid = str(candidate_id or "").strip()
        if not cid:
            return False
        return cid in self.active_cooldowns(egress)

    def recover_interrupted(self) -> list[str]:
        """把上次进程中断时未结束的自动修复转为人工处理或新版可恢复状态。"""
        recovered: list[str] = []
        with self.lock:
            document = self._read()
            for key, current in document["egresses"].items():
                if not isinstance(current, dict) or current.get("status") != "repairing":
                    continue
                if current.get('recovery_version') == 2:
                    current.update(status='retry_wait', next_attempt_at=self.now(), error_code='recovery_resumed')
                    recovered.append(str(key))
                    continue
                current.update({
                    "status": "manual_required",
                    "attempt_count": max(1, int(current.get("attempt_count") or 0)),
                    "error_code": "repair_interrupted",
                    "finished_at": self.now(),
                })
                recovered.append(str(key))
            if recovered:
                self._write(document)
        return recovered

    def mark_healthy(self, egress: str, candidate_id: str) -> None:
        with self.lock:
            document = self._read()
            current = document["egresses"].get(str(egress), {})
            cid = str(candidate_id or "")
            if (
                isinstance(current, dict)
                and current.get("status") == "healthy"
                and str(current.get("candidate_id") or "") == cid
            ):
                return
            document["egresses"][str(egress)] = {
                "status": "healthy",
                "candidate_id": cid,
                "attempt_count": 0,
                "error_code": "",
                "healthy_at": self.now(),
            }
            # 保留全局冷却表，仅清理当前已验证健康的候选自身
            if cid and isinstance(document.get("global_cooldowns"), dict):
                document["global_cooldowns"].pop(cid, None)
            self._write(document)

    def clear(self, egress: str) -> None:
        with self.lock:
            document = self._read()
            if document["egresses"].pop(str(egress), None) is not None:
                self._write(document)
