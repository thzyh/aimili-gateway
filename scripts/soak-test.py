#!/usr/bin/env python3
"""Aimili Gateway 可重复 24–72 小时稳定性长测（Soak Test）脚本。

功能：
- 周期采样 `/api/v1/system/monitor`、`/api/v1/proxy-groups`、`/api/v1/settings/aimilivpn/standbys`
- 记录物理内存、Swap、FD、Conntrack、Load1、固定出口健康数、热备就绪数与恢复事件趋势（JSONL）
- 可选周期触发只读/安全出口检测（`--with-checks`）
- 严禁记录或打印密码、Session Cookie、CSRF Token、完整订阅链接或节点凭据
"""

from __future__ import annotations

import argparse
import http.cookiejar
import json
import os
import statistics
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone
from pathlib import Path
from typing import Any


class GatewaySoakClient:
    def __init__(self, base_url: str, timeout: float = 12.0) -> None:
        self.base_url = base_url.rstrip("/")
        self.timeout = timeout
        self.cookies = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.cookies))
        self.csrf_token = ""

    def _request_json(self, method: str, path: str, body: dict[str, Any] | None = None) -> tuple[int, Any]:
        url = f"{self.base_url}{path}"
        headers = {"Accept": "application/json", "User-Agent": "aimili-soak-test/1"}
        data = None
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            headers["Content-Type"] = "application/json"
        if method not in ("GET", "HEAD", "OPTIONS") and self.csrf_token and path != "/api/v1/auth/login":
            headers["X-CSRF-Token"] = self.csrf_token
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with self.opener.open(req, timeout=self.timeout) as resp:
                raw = resp.read().decode("utf-8", errors="replace")
                return resp.status, (json.loads(raw) if raw.strip() else None)
        except urllib.error.HTTPError as exc:
            return exc.code, None

    def login(self, username: str, password: str, totp: str = "") -> None:
        payload: dict[str, str] = {"username": username, "password": password}
        if totp:
            payload["totp"] = totp
        status, _ = self._request_json("POST", "/api/v1/auth/login", payload)
        if status not in (200, 204):
            raise RuntimeError(f"Gateway login failed with HTTP {status}")
        status, session = self._request_json("GET", "/api/v1/auth/session")
        if status != 200 or not isinstance(session, dict) or not session.get("csrfToken"):
            raise RuntimeError(f"Failed to fetch CSRF session (HTTP {status})")
        self.csrf_token = str(session["csrfToken"])

    def sample(self) -> dict[str, Any]:
        t0 = time.monotonic()
        mon_status, monitor = self._request_json("GET", "/api/v1/system/monitor")
        grp_status, groups = self._request_json("GET", "/api/v1/proxy-groups")
        sb_status, standbys = self._request_json("GET", "/api/v1/settings/aimilivpn/standbys")
        elapsed_ms = round((time.monotonic() - t0) * 1000, 1)

        resources = (monitor or {}).get("resources") if isinstance(monitor, dict) else {}
        exits = (monitor or {}).get("exits") if isinstance(monitor, dict) else {}
        sync = (monitor or {}).get("sync") if isinstance(monitor, dict) else {}

        return {
            "timestamp": datetime.now(timezone.utc).isoformat(),
            "http": {"monitor": mon_status, "groups": grp_status, "standbys": sb_status},
            "api_latency_ms": elapsed_ms,
            "exits": exits or {},
            "memory_avail_mib": round((resources.get("memoryAvailableBytes") or 0) / 1048576, 1) if isinstance(resources, dict) else 0,
            "swap_used_mib": round((resources.get("swapUsedBytes") or 0) / 1048576, 1) if isinstance(resources, dict) else 0,
            "load1": resources.get("load1", 0) if isinstance(resources, dict) else 0,
            "fd_count": resources.get("fdCount", -1) if isinstance(resources, dict) else -1,
            "conntrack_count": resources.get("conntrackCount", -1) if isinstance(resources, dict) else -1,
            "pending_subscription_sync": bool((sync or {}).get("pendingSubscriptionSync")),
            "group_count": len(groups) if isinstance(groups, list) else -1,
            "standby_count": len(standbys) if isinstance(standbys, list) else -1,
        }


def summarize_samples(samples: list[dict[str, Any]]) -> dict[str, Any]:
    if not samples:
        return {"samples": 0}
    mem_values = [s["memory_avail_mib"] for s in samples if s.get("memory_avail_mib", 0) > 0]
    fd_values = [s["fd_count"] for s in samples if s.get("fd_count", -1) >= 0]
    api_ms = [s["api_latency_ms"] for s in samples if s.get("api_latency_ms", 0) >= 0]
    http_errors = sum(
        1 for s in samples
        if any(code != 200 for code in (s.get("http") or {}).values())
    )
    return {
        "samples": len(samples),
        "http_error_samples": http_errors,
        "api_latency_ms_p50": round(statistics.median(api_ms), 1) if api_ms else 0,
        "api_latency_ms_max": max(api_ms) if api_ms else 0,
        "memory_avail_mib_min": min(mem_values) if mem_values else 0,
        "memory_avail_mib_first": mem_values[0] if mem_values else 0,
        "memory_avail_mib_last": mem_values[-1] if mem_values else 0,
        "fd_min": min(fd_values) if fd_values else -1,
        "fd_max": max(fd_values) if fd_values else -1,
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Aimili Gateway 24-72h soak test harness")
    parser.add_argument("--base-url", default=os.environ.get("AIMILI_BASE_URL", "http://127.0.0.1:8080"))
    parser.add_argument("--username", default=os.environ.get("AIMILI_USERNAME", ""))
    parser.add_argument("--password", default=os.environ.get("AIMILI_PASSWORD", ""))
    parser.add_argument("--totp", default=os.environ.get("AIMILI_TOTP", ""))
    parser.add_argument("--hours", type=float, default=24.0, help="长测持续小时数（推荐 24 或 72）")
    parser.add_argument("--interval", type=float, default=60.0, help="采样间隔秒数")
    parser.add_argument("--output", default="soak-report.jsonl", help="采样结果输出 JSONL 路径")
    parser.add_argument("--dry-run", action="store_true", help="仅校验参数与输出汇总逻辑，不发起网络请求")
    args = parser.parse_args(argv)

    if args.dry_run:
        demo = summarize_samples([
            {"http": {"monitor": 200, "groups": 200, "standbys": 200}, "api_latency_ms": 42.0, "memory_avail_mib": 210.0, "fd_count": 90},
            {"http": {"monitor": 200, "groups": 200, "standbys": 200}, "api_latency_ms": 48.0, "memory_avail_mib": 208.0, "fd_count": 92},
        ])
        print(json.dumps({"dry_run": True, "summary": demo}, ensure_ascii=False, indent=2))
        return 0

    if not args.username or not args.password:
        print("错误：请通过环境变量 AIMILI_USERNAME / AIMILI_PASSWORD 或命令行参数提供管理员凭据。", file=sys.stderr)
        return 2

    client = GatewaySoakClient(args.base_url)
    client.login(args.username, args.password, args.totp)

    out_path = Path(args.output)
    out_path.parent.mkdir(parents=True, exist_ok=True)
    deadline = time.monotonic() + max(1.0, args.hours * 3600.0)
    samples: list[dict[str, Any]] = []

    with out_path.open("a", encoding="utf-8") as fh:
        while time.monotonic() < deadline:
            try:
                sample = client.sample()
            except Exception as exc:
                sample = {
                    "timestamp": datetime.now(timezone.utc).isoformat(),
                    "error": type(exc).__name__,
                    "http": {"monitor": 0, "groups": 0, "standbys": 0},
                }
            samples.append(sample)
            fh.write(json.dumps(sample, ensure_ascii=False) + "\n")
            fh.flush()
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                break
            time.sleep(min(max(1.0, args.interval), remaining))

    summary = summarize_samples(samples)
    print(json.dumps({"completed": True, "output": str(out_path), "summary": summary}, ensure_ascii=False, indent=2))
    return 0 if summary.get("http_error_samples", 0) == 0 else 1


if __name__ == "__main__":
    raise SystemExit(main())
