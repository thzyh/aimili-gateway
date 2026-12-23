#!/usr/bin/env python3
from __future__ import annotations

import base64
import collections
import csv
import functools
import hmac
import ipaddress
import json
import os
import queue
import re
import select
import secrets
import shlex
import signal
import socket
import statistics
import subprocess
import threading
import time
import urllib.parse
import urllib.request
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any
import concurrent.futures
import sys
import uuid

# Prefer IPv4 resolution to avoid slow AAAA DNS timeouts (e.g. in WSL),
# but fall back to system default (IPv6) if IPv4 resolution fails.
# This ensures pure-IPv6 VPS (with NAT64/clatd) can still function.
_orig_getaddrinfo = socket.getaddrinfo
def _ipv4_getaddrinfo(host, port, family=0, type=0, proto=0, flags=0):
    if family == 0:
        if isinstance(host, str) and ":" in host:
            return _orig_getaddrinfo(host, port, socket.AF_INET6, type, proto, flags)
        # Try IPv4 first for speed; fall back to system default (allows IPv6/NAT64)
        try:
            results = _orig_getaddrinfo(host, port, socket.AF_INET, type, proto, flags)
            if results:
                return results
        except socket.gaierror:
            pass
        return _orig_getaddrinfo(host, port, 0, type, proto, flags)
    return _orig_getaddrinfo(host, port, family, type, proto, flags)
socket.getaddrinfo = _ipv4_getaddrinfo

class DualStackHTTPServer(ThreadingHTTPServer):
    def __init__(self, server_address, RequestHandlerClass, bind_and_activate=True):
        host, port = server_address
        if ":" in host or host == "":
            self.address_family = socket.AF_INET6
        else:
            self.address_family = socket.AF_INET

        try:
            super().__init__(server_address, RequestHandlerClass, bind_and_activate)
        except OSError as e:
            if self.address_family == socket.AF_INET6:
                fallback_host = "0.0.0.0" if host in ("::", "") else "127.0.0.1"
                print(f"[警告] 绑定 Web 管理后台 IPv6 {host}:{port} 失败 ({e})，正在尝试回退至 IPv4 {fallback_host} ...", flush=True)
                # 关闭第一次失败时可能已创建的 socket
                try:
                    self.socket.close()
                except Exception:
                    pass
                self.address_family = socket.AF_INET
                super().__init__((fallback_host, port), RequestHandlerClass, bind_and_activate)
            else:
                raise e

    def server_bind(self):
        if self.address_family == socket.AF_INET6:
            try:
                self.socket.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
            except OSError:
                pass
        super().server_bind()

import vpn_utils
import proxy_server
import control_api
import egress_repair
import node_pool
import capacity
import recovery_policy
import favorites
from main_assignment import MainAssignmentCoordinator

def env_int(name: str, default: int, min_value: int | None = None, max_value: int | None = None) -> int:
    raw = os.environ.get(name)
    try:
        value = int(raw) if raw not in (None, "") else default
    except (TypeError, ValueError):
        print(f"[配置警告] 环境变量 {name}={raw!r} 不是有效整数，使用默认值 {default}", flush=True)
        value = default
    if min_value is not None and value < min_value:
        print(f"[配置警告] 环境变量 {name}={value} 小于允许值 {min_value}，使用默认值 {default}", flush=True)
        return default
    if max_value is not None and value > max_value:
        print(f"[配置警告] 环境变量 {name}={value} 大于允许值 {max_value}，使用默认值 {default}", flush=True)
        return default
    return value

def bounded_int(value: Any, default: int, min_value: int | None = None, max_value: int | None = None) -> int:
    try:
        parsed = int(value)
    except (TypeError, ValueError):
        return default
    if min_value is not None and parsed < min_value:
        return default
    if max_value is not None and parsed > max_value:
        return default
    return parsed

API_URL = "https://www.vpngate.net/api/iphone/"
# 正常情况下每 6 小时维护一次候选池；维护与协议切换冲突时由
# COLLECTOR_BUSY_RETRY_SECONDS 在 10 分钟后重试，避免高频维护长期占用变更窗口。
FETCH_INTERVAL_SECONDS = env_int("FETCH_INTERVAL_SECONDS", 21600, 1)
CHECK_INTERVAL_SECONDS = env_int("CHECK_INTERVAL_SECONDS", 21600, 1)
_legacy_max_scan_rows = env_int("MAX_SCAN_ROWS", 300, 1)
MAX_FETCH_ROWS = env_int("MAX_FETCH_ROWS", _legacy_max_scan_rows, 1)
_legacy_target_valid_nodes = env_int("TARGET_VALID_NODES", 64, 1, 256)
TARGET_VALID_POOL_SIZE = env_int("TARGET_VALID_POOL_SIZE", _legacy_target_valid_nodes, 1, 256)
TARGET_VALID_NODES = TARGET_VALID_POOL_SIZE
MAX_VALID_POOL_SIZE = env_int("MAX_VALID_POOL_SIZE", 150, TARGET_VALID_POOL_SIZE, 512)
NODE_TEST_BATCH_SIZE = env_int("NODE_TEST_BATCH_SIZE", 10, 1)
PROBE_FAILURE_COOLDOWN_SECONDS = env_int("PROBE_FAILURE_COOLDOWN_SECONDS", 1800, 1)
REPAIR_CANDIDATE_PROBE_LIMIT = env_int("REPAIR_CANDIDATE_PROBE_LIMIT", 8, 1, 20)
REPAIR_CANDIDATE_FRESH_SECONDS = env_int("REPAIR_CANDIDATE_FRESH_SECONDS", 120, 10, 600)
OPENVPN_TEST_TIMEOUT_SECONDS = env_int("OPENVPN_TEST_TIMEOUT_SECONDS", 35, 1)
OPENVPN_CONNECT_RETRY_MAX = env_int("OPENVPN_CONNECT_RETRY_MAX", 3, 1, 10)
OPENVPN_TEST_CONCURRENCY = env_int("OPENVPN_TEST_CONCURRENCY", 4, 1, 16)
MAX_OPENVPN_PROBES = env_int("MAX_OPENVPN_PROBES", 2, 1, 8)
OPENVPN_PROBE_SUCCESS_ROUNDS = env_int("OPENVPN_PROBE_SUCCESS_ROUNDS", 2, 1, 3)
TCP_PRESCREEN_CONCURRENCY = env_int("TCP_PRESCREEN_CONCURRENCY", 100, 1, 512)
TEST_ROUTE_TABLE_BASE = 61000
EGRESS_PROBE_TIMEOUT_SECONDS = env_int("EGRESS_PROBE_TIMEOUT_SECONDS", 8, 1, 30)
EGRESS_PROBE_URLS = tuple(
    url.strip()
    for url in os.environ.get(
        "EGRESS_PROBE_URLS",
        "https://www.gstatic.com/generate_204,https://cp.cloudflare.com/generate_204",
    ).split(",")
    if url.strip()
)
EGRESS_IP_CHECK_URLS = tuple(
    url.strip()
    for url in os.environ.get(
        "EGRESS_IP_CHECK_URLS",
        "https://api.ipify.org,https://icanhazip.com",
    ).split(",")
    if url.strip()
)
COLLECTOR_INITIAL_DELAY_SECONDS = env_int("COLLECTOR_INITIAL_DELAY_SECONDS", 0, 0)
COLLECTOR_FAILURE_BACKOFF_SECONDS = env_int("COLLECTOR_FAILURE_BACKOFF_SECONDS", 30, 30)
COLLECTOR_BUSY_RETRY_SECONDS = env_int("COLLECTOR_BUSY_RETRY_SECONDS", 600, 30)
COLLECTOR_HEALTHY_POOL_WATERMARK = env_int("COLLECTOR_HEALTHY_POOL_WATERMARK", 80, 10)
COLLECTOR_HEALTHY_POOL_RETRY_SECONDS = env_int("COLLECTOR_HEALTHY_POOL_RETRY_SECONDS", 1800, 60)

# ---- 多出口（住宅 IP 槽位）配置 ----
# 每个槽位 = 一条独立 OpenVPN 隧道(tun{DEV_BASE+i}) + 独立策略路由表({TABLE_BASE+i}) + 独立本地代理端口({PORT_BASE+i})
# 默认槽位数为 0 表示沿用传统单出口模式；可在 Web UI 运行时调整槽位数。
# Technical address/route-table range.  The user-facing safe limit is
# recalculated from live host facts by capacity.limits_for().
MAX_EXIT_SLOTS = env_int("MAX_EXIT_SLOTS", 16, 1, 64)
DEFAULT_EXIT_SLOTS = env_int("MULTI_EXIT_SLOTS", 0, 0, 64)
# tun 设备基准号：测速使用 tun2..tun99，主连接用 tun0，槽位从 tun120 起，彻底避开冲突
SLOT_DEV_BASE = env_int("SLOT_DEV_BASE", 120, 100, 900)
SLOT_TABLE_BASE = env_int("SLOT_TABLE_BASE", 200, 101, 60000)
SLOT_PORT_BASE = env_int("SLOT_PORT_BASE", 17928, 1024, 60000)
# 多出口槽位代理默认仅绑回环：3x-ui 与本项目同机，槽位端口无需也不应暴露公网，
# 与主代理的 LOCAL_PROXY_HOST 解耦，避免主代理对公网开放时连带暴露所有住宅出口。
SLOT_PROXY_HOST = os.environ.get("SLOT_PROXY_HOST", "127.0.0.1")
SLOT_PROCESS_MARKER = "AIMILI_SLOT"
STANDBY_PROCESS_MARKER = "AIMILI_STANDBY"
EXIT_SLOTS_CHECK_INTERVAL = env_int("EXIT_SLOTS_CHECK_INTERVAL", 30, 5)
# 槽位出口连通性健康检测：真实经 socks 端口 curl 一次，验证节点是否真转发流量
SLOT_EGRESS_CHECK_INTERVAL = env_int("SLOT_EGRESS_CHECK_INTERVAL", 45, 10)
SLOT_EGRESS_FAIL_THRESHOLD = env_int("SLOT_EGRESS_FAIL_THRESHOLD", 3, 1)
SLOT_BAD_NODE_COOLDOWN = env_int("SLOT_BAD_NODE_COOLDOWN", 600, 60)
MANAGED_SLOT_CANDIDATE_ATTEMPTS = 4
DEDICATED_STANDBY_COUNT = 2
# The old release reserved two standby records.  Runtime allocation is now
# derived from the active targets (main + every active slot); this remains a
# hard address-space limit for compatibility with existing device/table IDs.
DEDICATED_STANDBY_MAX = MAX_EXIT_SLOTS + 1
DEDICATED_STANDBY_CHECK_INTERVAL = env_int("DEDICATED_STANDBY_CHECK_INTERVAL", 30, 10)
DEDICATED_STANDBY_FAIL_THRESHOLD = env_int("DEDICATED_STANDBY_FAIL_THRESHOLD", 2, 1)
DEDICATED_STANDBY_CANDIDATE_ATTEMPTS = 4
STANDBY_DEV_BASE = SLOT_DEV_BASE + MAX_EXIT_SLOTS
STANDBY_TABLE_BASE = SLOT_TABLE_BASE + MAX_EXIT_SLOTS
STANDBY_PORT_BASE = SLOT_PORT_BASE + MAX_EXIT_SLOTS
# 主连接(7928)出口加固：与多出口槽位对齐。
#   - 连续失败阈值：避免单次抖动即切换，减少无谓漂移。
#   - 坏节点冷却：切走“握手成功但不转发”的假活节点后，冷却期内不再选回它，防止 flapping。
# 二者共同保证主连接切换后落到“真能转发”的节点，配合下游连接重置根治“切换后需重启 Xray”。
MAIN_EGRESS_FAIL_THRESHOLD = env_int("MAIN_EGRESS_FAIL_THRESHOLD", 3, 1)
MAIN_BAD_NODE_COOLDOWN = env_int("MAIN_BAD_NODE_COOLDOWN", 600, 60)
OPENVPN_CMD = os.environ.get("OPENVPN_CMD", "openvpn")
OPENVPN_AUTH_USER = os.environ.get("OPENVPN_AUTH_USER", "vpn")
OPENVPN_AUTH_PASS = os.environ.get("OPENVPN_AUTH_PASS", "vpn")
LOCAL_PROXY_HOST = os.environ.get("LOCAL_PROXY_HOST", "127.0.0.1")
LOCAL_PROXY_PORT = env_int("LOCAL_PROXY_PORT", 7928, 1, 65535)
LOCAL_PROXY_REQUIRED_URL = os.environ.get("LOCAL_PROXY_REQUIRED_URL", "").strip()
UI_HOST = os.environ.get("UI_HOST", "::")
UI_PORT = env_int("UI_PORT", 8787, 1, 65535)
INVALID_BACKOFF_SECONDS = env_int("INVALID_BACKOFF_SECONDS", 30 * 60, 1)
CANDIDATE_FAILURE_CODES = frozenset(
    {"candidate_dial_failed", "candidate_egress_failed"}
)


class CandidateUnavailableError(RuntimeError):
    """只表示已经由 AimiliVPN 证明的候选自身故障。"""

    def __init__(self, reason_code: str, *, persisted: bool = False):
        if reason_code not in CANDIDATE_FAILURE_CODES:
            raise ValueError("invalid candidate failure code")
        super().__init__(reason_code)
        self.reason_code = reason_code
        self.persisted = persisted


def _candidate_failure_response(
    reason_code: str,
    fallback_code: str,
) -> dict[str, Any]:
    if reason_code in CANDIDATE_FAILURE_CODES:
        return {
            "ok": False,
            "error_code": reason_code,
            "candidate_rejected": True,
        }
    return {
        "ok": False,
        "error_code": fallback_code,
        "candidate_rejected": False,
    }

ROOT_DIR = Path(sys.executable).resolve().parent if globals().get("__compiled__") else Path(__file__).resolve().parent
DATA_DIR = Path(os.environ["VPNGATE_DATA_DIR"]).resolve() if os.environ.get("VPNGATE_DATA_DIR") else ROOT_DIR / "vpngate_data"
CONFIG_DIR = DATA_DIR / "configs"
NODES_FILE = DATA_DIR / "nodes.json"
STATE_FILE = DATA_DIR / "state.json"
AUTH_FILE = DATA_DIR / "vpngate_auth.txt"
UPSTREAM_PROXY_AUTH_FILE = DATA_DIR / "upstream_proxy_auth.txt"
BLACKLIST_FILE = DATA_DIR / "blacklist.json"
SLOTS_FILE = DATA_DIR / "slots.json"
COUNTRY_CATALOG_FILE = DATA_DIR / "country_catalog.json"
POOL_METADATA_FILE = DATA_DIR / "pool_metadata.json"
MAIN_ASSIGNMENT_FILE = DATA_DIR / "main_assignment.json"
EGRESS_REPAIR_FILE = DATA_DIR / "egress_repair.json"
STANDBYS_FILE = DATA_DIR / "standbys.json"
RECOVERY_SETTINGS_FILE = DATA_DIR / "recovery_settings.json"
CAPACITY_FILE = DATA_DIR / "capacity.json"

_capacity_lock = threading.RLock()
_capacity_settings: dict[str, int] = {}

lock = threading.RLock()
mutation_lock = threading.RLock()
# All main-connection mutations, including background standby promotion, share
# this lease.  It is an RLock because promotion may call the decorated
# stop/reset helpers from the same worker thread.
main_recovery_lock = threading.RLock()
maintenance_lock = threading.Lock()
maintenance_probe_active = threading.Event()
maintenance_scan_active = threading.Event()
pool_resume_requested = threading.Event()
main_connection_in_progress = threading.Event()
country_refresh_requested = threading.Event()
main_assignment_requested = threading.Event()
country_refresh_lock = threading.RLock()
country_refresh_state: dict[str, Any] = {
    "state": "idle",
    "country": "",
    "phase": "",
    "catalogCount": 0,
    "officialCount": 0,
    "countryCandidateCount": 0,
    "testedCount": 0,
    "passedCount": 0,
    "failedCount": 0,
    "revalidatedCount": 0,
    "newUsableCount": 0,
    "usableCount": 0,
    "retainedCount": 0,
    "validCount": 0,
    "preservedCount": 0,
    "startedAt": 0.0,
    "finishedAt": 0.0,
    "errorCode": "",
}
active_sessions: dict[str, float] = {}
active_openvpn_process: subprocess.Popen[str] | None = None
active_openvpn_node_id = ""
active_openvpn_identity: dict[str, Any] = {}
active_openvpn_device = "tun0"
active_openvpn_table = 100
active_openvpn_config_path = ""
is_connecting = True
last_active_ping_time = 0.0
last_active_latency = 0
# 主连接(7928)出口加固运行时状态
main_egress_fail_count = 0                       # 出口连续失败计数，达到 MAIN_EGRESS_FAIL_THRESHOLD 才切换
main_bad_nodes: dict[str, float] = {}            # node_id -> 冷却到期时间（出口不通的坏节点，暂时排除）
main_proxy_registry = proxy_server.ConnRegistry()  # 主代理活跃下游连接登记，切换成功后强制下游重连
main_assignment_coordinator = MainAssignmentCoordinator(MAIN_ASSIGNMENT_FILE)
egress_repair_store = egress_repair.RepairStore(EGRESS_REPAIR_FILE)
FAVORITES_FILE = DATA_DIR / "favorites.json"
favorite_store = favorites.FavoriteStore(FAVORITES_FILE)
standby_manual_pins_lock = threading.Lock()
standby_manual_pins: set[int] = set()
standby_favorite_replace_cooldown: dict[int, float] = {}
last_favorite_standby_upgrade_at: float = 0.0
FAVORITE_STANDBY_COOLDOWN_SECONDS = env_int("FAVORITE_STANDBY_COOLDOWN_SECONDS", 1800, 60, 86400)
FAVORITE_STANDBY_GLOBAL_INTERVAL_SECONDS = env_int("FAVORITE_STANDBY_GLOBAL_INTERVAL_SECONDS", 120, 10, 3600)
FAVORITE_STANDBY_MIN_FREE_BYTES = env_int("FAVORITE_STANDBY_MIN_FREE_MIB", 112, 64, 1024) * 1024 * 1024
main_assignment_thread = threading.local()
_initial_slot_count = env_int("MULTI_EXIT_SLOTS", 0, 0, 16)
# 网页持久化的出口数量优先于首次部署留下的环境默认值。
try:
    _saved_slots_config = json.loads((DATA_DIR / "ui_auth.json").read_text(encoding="utf-8"))
    if isinstance(_saved_slots_config, dict):
        _initial_slot_count = bounded_int(_saved_slots_config.get("exit_slot_count"), _initial_slot_count, 0, MAX_EXIT_SLOTS)
except (OSError, ValueError):
    pass
_initial_facts = capacity.read_host_facts()
_initial_capacity_slots = capacity.limits_for(
    capacity.HostFacts(
        _initial_facts.memory_total_bytes,
        _initial_facts.memory_total_bytes,
        _initial_facts.cpu_count,
        0.0,
    ),
    _initial_slot_count,
).regular_exit_slots_max
MAX_OPENVPN_PROCESSES = env_int("MAX_OPENVPN_PROCESSES", max(9, _initial_capacity_slots * 2 + 3), 4, 64)
openvpn_capacity = threading.BoundedSemaphore(MAX_OPENVPN_PROCESSES)
openvpn_probe_capacity = threading.BoundedSemaphore(MAX_OPENVPN_PROBES)
candidate_reservation_lock = threading.RLock()
pending_candidate_ids: set[str] = set()


def pending_candidate_snapshot() -> set[str]:
    with candidate_reservation_lock:
        return set(pending_candidate_ids)


def candidate_ip_identity(node: dict[str, Any] | None) -> str:
    """Return the real numeric exit identity used for cross-node deduplication."""
    if not isinstance(node, dict):
        return ""
    for field in ("exit_ip", "ip", "remote_host"):
        value = str(node.get(field) or "").strip()
        if not value:
            continue
        try:
            return str(ipaddress.ip_address(value))
        except ValueError:
            continue
    return ""


def candidate_ip_identities(candidate_ids: set[str]) -> set[str]:
    ids = {str(candidate_id or "").strip() for candidate_id in candidate_ids}
    ids.discard("")
    if not ids:
        return set()
    return {
        identity
        for node in read_nodes()
        if str(node.get("id") or "").strip() in ids
        and (identity := candidate_ip_identity(node))
    }


def candidate_conflicts_with_ids(node: dict[str, Any], candidate_ids: set[str]) -> bool:
    candidate_id = str(node.get("id") or "").strip()
    normalized_ids = {str(item or "").strip() for item in candidate_ids}
    if candidate_id and candidate_id in normalized_ids:
        return True
    identity = candidate_ip_identity(node)
    return bool(identity and identity in candidate_ip_identities(normalized_ids))


def reserve_candidate(candidate_id: str, used_ids: set[str]) -> bool:
    candidate_id = str(candidate_id or "").strip()
    if not candidate_id:
        return False
    # Pool writers also read pending reservations while holding the pool lock.
    with lock, candidate_reservation_lock:
        reserved_ids = set(used_ids) | pending_candidate_ids
        candidate = next(
            (node for node in read_nodes() if str(node.get("id") or "").strip() == candidate_id),
            {"id": candidate_id},
        )
        if candidate_conflicts_with_ids(candidate, reserved_ids):
            return False
        pending_candidate_ids.add(candidate_id)
        return True


def release_candidate_reservation(candidate_id: str) -> None:
    with candidate_reservation_lock:
        pending_candidate_ids.discard(str(candidate_id or "").strip())

last_collector_heartbeat = 0.0
last_checker_heartbeat = 0.0
last_pinger_heartbeat = 0.0
server_start_time = time.time()

def ensure_dirs() -> None:
    DATA_DIR.mkdir(exist_ok=True, parents=True)
    CONFIG_DIR.mkdir(exist_ok=True, parents=True)
    refresh_capacity_limits()
    if not AUTH_FILE.exists():
        AUTH_FILE.write_text(f"{OPENVPN_AUTH_USER}\n{OPENVPN_AUTH_PASS}\n", encoding="utf-8")
        try:
            AUTH_FILE.chmod(0o600)
        except OSError:
            pass

def upstream_proxy_auth_file() -> str | None:
    username, password = vpn_utils.get_upstream_proxy_auth()
    if username is None:
        return None
    try:
        DATA_DIR.mkdir(exist_ok=True, parents=True)
        UPSTREAM_PROXY_AUTH_FILE.write_text(f"{username}\n{password or ''}\n", encoding="utf-8")
        try:
            UPSTREAM_PROXY_AUTH_FILE.chmod(0o600)
        except OSError:
            pass
        return str(UPSTREAM_PROXY_AUTH_FILE)
    except Exception as exc:
        print(f"[上游代理认证] 写入认证文件失败: {exc}", flush=True)
        return None

_nodes_read_cache_lock = threading.Lock()
_nodes_read_cache_key: tuple[str, int, int, str, int, int] | None = None
_nodes_read_cache_items: list[dict[str, Any]] = []


def _invalidate_nodes_read_cache() -> None:
    global _nodes_read_cache_key, _nodes_read_cache_items
    with _nodes_read_cache_lock:
        _nodes_read_cache_key = None
        _nodes_read_cache_items = []


def write_json(path: Path, data: Any) -> None:
    with lock:
        tmp = path.with_suffix(path.suffix + ".tmp")
        tmp.write_text(json.dumps(data, ensure_ascii=False, indent=2), encoding="utf-8")
        tmp.replace(path)
    if path in (NODES_FILE, BLACKLIST_FILE):
        _invalidate_nodes_read_cache()

def read_json(path: Path, default: Any) -> Any:
    with lock:
        try:
            return json.loads(path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError):
            return default


def _active_regular_slot_count() -> int:
    try:
        cfg = read_json(DATA_DIR / "ui_auth.json", {})
        if not isinstance(cfg, dict):
            return DEFAULT_EXIT_SLOTS
        active = cfg.get("exit_slot_active")
        if isinstance(active, list):
            return len([item for item in active if isinstance(item, int) and item >= 0])
        return max(0, min(MAX_EXIT_SLOTS, int(cfg.get("exit_slot_count", DEFAULT_EXIT_SLOTS))))
    except (TypeError, ValueError):
        return DEFAULT_EXIT_SLOTS


def _capacity_limits() -> capacity.CapacityLimits:
    return capacity.limits_for(
        capacity.read_host_facts(), _active_regular_slot_count(), MAX_OPENVPN_PROCESSES
    )


def _load_capacity_settings() -> dict[str, int]:
    saved = read_json(CAPACITY_FILE, {})
    if not isinstance(saved, dict):
        saved = {}
    # 使用旧缓存上限迁移，原 64/48 补池目标不再作为容量。
    try:
        value = int(saved.get("candidatePoolCapacity", saved.get("maxValidNodeCount", 200)))
    except (TypeError, ValueError):
        value = 200
    return {"candidatePoolCapacity": max(16, min(512, value))}


def refresh_capacity_limits() -> capacity.CapacityLimits:
    """资源压力控制探测，不因短暂压力裁剪现有缓存或改写用户容量。"""
    global TARGET_VALID_POOL_SIZE, TARGET_VALID_NODES, MAX_VALID_POOL_SIZE
    limits = _capacity_limits()
    with _capacity_lock:
        if not _capacity_settings:
            _capacity_settings.update(_load_capacity_settings())
        value = _capacity_settings.get("candidatePoolCapacity") or _capacity_settings.get("maxValidNodeCount") or 200
        TARGET_VALID_POOL_SIZE = TARGET_VALID_NODES = MAX_VALID_POOL_SIZE = max(16, min(512, value))
    return limits


def main_connection_enabled() -> bool:
    return bool(load_ui_config().get("connection_enabled", True))


def capacity_snapshot() -> dict[str, Any]:
    limits = refresh_capacity_limits()
    with _capacity_lock:
        settings = {
            "targetValidNodeCount": TARGET_VALID_POOL_SIZE,
            "maxValidNodeCount": MAX_VALID_POOL_SIZE,
        }
    slots = get_exit_slot_config()
    main_enabled = main_connection_enabled()
    with exit_slots_lock:
        ready_slots = sum(
            bool(exit_slots.get(slot, {}).get("egress_ok"))
            and exit_slots.get(slot, {}).get("status") in ("up", "ready")
            for slot in slots.get("active", [])
        )
    nodes = read_json(NODES_FILE, [])
    current_valid = len([item for item in nodes if isinstance(item, dict) and item.get("probe_status") == "available"])
    return {
        "candidatePoolCapacity": settings["maxValidNodeCount"],
        "targetValidNodeCount": settings["targetValidNodeCount"],
        "maxValidNodeCount": settings["maxValidNodeCount"],
        "currentValidNodeCount": current_valid,
        "regularExitSlots": len(slots.get("active", [])),
        "readyRegularExitSlots": ready_slots,
        "regularExitSlotsMax": limits.regular_exit_slots_max,
        "mainEnabled": main_enabled,
        "logicalExits": len(slots.get("active", [])) + (1 if main_enabled else 0),
        "limits": limits.as_dict(),
        "autoManaged": True,
    }


def _recovery_settings() -> dict[str, Any]:
    """Read persisted recovery knobs, falling back safely after a bad edit."""
    raw = read_json(RECOVERY_SETTINGS_FILE, {})
    values = dict(recovery_policy.DEFAULTS)
    if isinstance(raw, dict):
        values.update({key: raw[key] for key in recovery_policy.DEFAULTS if key in raw})
    try:
        return recovery_policy.validate(values)
    except ValueError:
        return dict(recovery_policy.DEFAULTS)


def recovery_settings_snapshot() -> dict[str, Any]:
    values = _recovery_settings()
    active = standby_slot_indices()
    main_enabled = main_connection_enabled()
    active_targets = recovery_policy.targets(active, include_main=main_enabled)
    limits = _capacity_limits()
    return {
        "settings": values,
        "bounds": {key: list(value) for key, value in recovery_policy.BOUNDS.items()},
        "activeTargets": active_targets,
        "activeTargetCount": len(active_targets),
        "standbyTargetCount": len(active_targets),
        "regularExitSlotsMax": limits.regular_exit_slots_max,
        "autoManaged": True,
        "ipQualityStatus": "not_implemented",
    }


def update_recovery_settings(values: Any) -> dict[str, Any]:
    if not isinstance(values, dict):
        return {"ok": False, "error_code": "invalid_recovery_settings"}
    try:
        normalized = recovery_policy.validate(values)
    except (TypeError, ValueError):
        return {"ok": False, "error_code": "invalid_recovery_settings"}
    try:
        write_json(RECOVERY_SETTINGS_FILE, normalized)
    except OSError:
        return {"ok": False, "error_code": "recovery_settings_storage_failed"}
    log_to_json("INFO", "Recovery", "故障恢复参数已更新（IP 质量检测仍未启用）")
    return {"ok": True, **recovery_settings_snapshot()}


def _slot_expansion_ready(new_slots: int) -> bool:
    """Do not advertise new public exits until the privileged install laid out ports."""
    try:
        transaction = json.loads(Path("/etc/aimili-gateway/protocol-transaction.json").read_text(encoding="utf-8"))
        allowed = set(transaction["allowedPorts"])
        status = subprocess.run(["ufw", "status"], capture_output=True, text=True, timeout=5, check=True).stdout
    except (OSError, ValueError, KeyError, subprocess.SubprocessError):
        return False
    for slot in range(new_slots):
        if 20000 + slot not in allowed:
            return False
        if f"{20000 + slot}/tcp" not in status or f"{30000 + slot}/tcp" not in status:
            return False
    return True


def _apply_main_connection_enabled(enabled: bool) -> dict[str, Any]:
    global last_active_ping_time, last_active_latency, main_egress_fail_count, is_connecting
    desired = bool(enabled)
    current = main_connection_enabled()
    if desired == current:
        return {"ok": True, "changed": False}
    if not desired:
        if not _acquire_runtime_mutation(allow_main_repair=True):
            return {"ok": False, "error_code": "operation_busy"}
        try:
            ui_cfg = load_ui_config()
            ui_cfg["connection_enabled"] = False
            try:
                _write_ui_config_atomic(ui_cfg)
            except OSError:
                return {"ok": False, "error_code": "capacity_storage_failed"}
            stop_active_openvpn()
            with lock:
                nodes = read_nodes()
                for item in nodes:
                    item["active"] = False
                write_json(NODES_FILE, sort_all_nodes(nodes))
            egress_repair_store.clear("main")
            main_egress_fail_count = 0
            last_active_ping_time = 0.0
            last_active_latency = 0
            is_connecting = False
            set_state(
                active_openvpn_node_id="",
                proxy_ok=False,
                proxy_ip="",
                proxy_latency_ms=0,
                proxy_error="",
                is_connecting=False,
                last_check_message="主连接已在高级设置中关闭",
                active_node_latency="已关闭",
            )
            standby_lock = standby_operation_lock(0)
            with standby_lock:
                tear_down_dedicated_standby(0)
                egress_repair_store.clear("standby:0")
                dedicated_standby_fail_counts[0] = 0
                write_dedicated_standby_state()
            recovery_event("main", "main_disabled")
            log_to_json("INFO", "Main", "主连接及主连接专属热备已在高级设置中关闭，释放 2 条 OpenVPN 隧道")
            return {"ok": True, "changed": True}
        finally:
            _release_runtime_mutation()

    ui_cfg = load_ui_config()
    ui_cfg["connection_enabled"] = True
    try:
        _write_ui_config_atomic(ui_cfg)
    except OSError:
        return {"ok": False, "error_code": "capacity_storage_failed"}
    egress_repair_store.clear("main")
    egress_repair_store.clear("standby:0")
    main_egress_fail_count = 0
    dedicated_standby_fail_counts[0] = 0
    set_state(last_check_message="主连接已重新启用，正在准备隧道...")
    recovery_event("main", "main_enabled")
    log_to_json("INFO", "Main", "主连接已在高级设置中重新启用，将在后台建立主隧道与专属热备")
    def _rebootstrap_main() -> None:
        try:
            bootstrap_main_connection()
        except Exception as exc:
            log_to_json("WARNING", "Main", f"重新启用主连接初始化异常: {exc}")
        try:
            maintain_dedicated_standbys_once()
        except Exception as exc:
            log_to_json("WARNING", "Recovery", f"重新启用主连接后维护热备异常: {exc}")
    threading.Thread(target=_rebootstrap_main, name="main-reenable", daemon=True).start()
    return {"ok": True, "changed": True}


def update_capacity(
    target: Any = None,
    emergency: Any = None,
    regular_slots: Any = None,
    main_enabled: Any = None,
) -> dict[str, Any]:
    """原子更新容量目标与主连接开关；上限由当前 VPS 资源自动计算，不能人为突破。"""
    global TARGET_VALID_POOL_SIZE, TARGET_VALID_NODES, MAX_VALID_POOL_SIZE
    limits = refresh_capacity_limits()
    current_slots = _active_regular_slot_count()
    current_main_enabled = main_connection_enabled()
    if main_enabled is not None and not isinstance(main_enabled, bool):
        return {"ok": False, "error_code": "invalid_capacity"}
    try:
        requested_slots = current_slots if regular_slots is None else int(regular_slots)
        requested_target = requested_emergency = int(
            emergency if emergency is not None else target if target is not None else MAX_VALID_POOL_SIZE
        )
    except (TypeError, ValueError):
        return {"ok": False, "error_code": "invalid_capacity"}
    if requested_slots < capacity.MIN_REGULAR_SLOTS or requested_slots > limits.regular_exit_slots_max:
        return {"ok": False, "error_code": "capacity_limit_exceeded", "limits": limits.as_dict()}
    if requested_slots > MAX_EXIT_SLOTS:
        return {"ok": False, "error_code": "capacity_limit_exceeded", "limits": limits.as_dict()}
    if not 16 <= requested_emergency <= 512 or (
        requested_emergency > MAX_VALID_POOL_SIZE and requested_emergency > limits.emergency_valid_nodes_max
    ):
        return {"ok": False, "error_code": "capacity_limit_exceeded", "limits": limits.as_dict()}
    if requested_slots > current_slots and not _slot_expansion_ready(requested_slots):
        return {"ok": False, "error_code": "capacity_upgrade_required"}
    old_target = TARGET_VALID_POOL_SIZE
    if requested_slots != current_slots:
        result = set_exit_slot_config(count=requested_slots)
        if isinstance(result, dict) and result.get("ok") is False:
            return result
        if not isinstance(result, dict) or result.get("count") != requested_slots:
            return {"ok": False, "error_code": "capacity_storage_failed"}
    with _capacity_lock:
        previous = dict(_capacity_settings)
        desired = {"candidatePoolCapacity": requested_emergency}
        try:
            write_json(CAPACITY_FILE, desired)
        except OSError:
            if requested_slots != current_slots:
                rolled_back = set_exit_slot_config(count=current_slots)
                if not isinstance(rolled_back, dict) or rolled_back.get("count") != current_slots:
                    return {"ok": False, "error_code": "repair_required"}
            _capacity_settings.clear()
            _capacity_settings.update(previous)
            return {"ok": False, "error_code": "capacity_storage_failed"}
        _capacity_settings.update(desired)
        TARGET_VALID_POOL_SIZE = requested_target
        TARGET_VALID_NODES = requested_target
        MAX_VALID_POOL_SIZE = requested_emergency
    if main_enabled is not None and main_enabled != current_main_enabled:
        main_result = _apply_main_connection_enabled(main_enabled)
        if not main_result.get("ok"):
            with _capacity_lock:
                _capacity_settings.clear()
                _capacity_settings.update(previous)
                TARGET_VALID_POOL_SIZE = old_target
                TARGET_VALID_NODES = old_target
                MAX_VALID_POOL_SIZE = old_target
                try:
                    write_json(CAPACITY_FILE, previous or {"candidatePoolCapacity": old_target})
                except OSError:
                    pass
            if requested_slots != current_slots:
                set_exit_slot_config(count=current_slots)
            return main_result
    if requested_slots != current_slots:
        threading.Thread(target=supervise_exit_slots_once, daemon=True).start()
        threading.Thread(target=maintain_dedicated_standbys_once, daemon=True).start()
    if requested_target > old_target:
        schedule_valid_pool_replenishment("高级设置更新有效节点目标")
    return capacity_snapshot()


def default_pool_metadata() -> dict[str, Any]:
    return {
        "schemaVersion": 1,
        "maintenanceRound": 0,
        "manualProtectedIds": [],
        "manualProtectionExpiresRound": 0,
        "officialCandidateCount": 0,
        "officialCountryCount": 0,
        "observedAt": 0.0,
        "lastRefresh": {},
    }


def load_pool_metadata() -> dict[str, Any]:
    raw = read_json(POOL_METADATA_FILE, {})
    if not isinstance(raw, dict) or raw.get("schemaVersion") != 1:
        return default_pool_metadata()
    result = default_pool_metadata()
    result.update({key: raw[key] for key in result if key in raw})
    if not isinstance(result["manualProtectedIds"], list):
        result["manualProtectedIds"] = []
    if not isinstance(result["lastRefresh"], dict):
        result["lastRefresh"] = {}
    return result


def store_pool_metadata(metadata: dict[str, Any]) -> None:
    safe = default_pool_metadata()
    safe.update({key: metadata[key] for key in safe if key in metadata})
    write_json(POOL_METADATA_FILE, safe)

import hashlib
import random

def generate_random_password() -> str:
    import string
    chars = string.ascii_letters + string.digits
    while True:
        pwd = "".join(random.choices(chars, k=12))
        # Ensure it contains at least one lowercase, one uppercase, and one digit
        has_lower = any(c.islower() for c in pwd)
        has_upper = any(c.isupper() for c in pwd)
        has_digit = any(c.isdigit() for c in pwd)
        if has_lower and has_upper and has_digit:
            return pwd

def generate_random_username() -> str:
    import string
    chars = string.ascii_letters + string.digits
    while True:
        uname = "".join(random.choices(chars, k=12))
        # Ensure it starts with a letter and contains at least one lowercase, one uppercase, and one digit
        if uname[0].isalpha():
            has_lower = any(c.islower() for c in uname)
            has_upper = any(c.isupper() for c in uname)
            has_digit = any(c.isdigit() for c in uname)
            if has_lower and has_upper and has_digit:
                return uname

def load_ui_config() -> dict[str, Any]:
    with lock:
        auth_file = DATA_DIR / "ui_auth.json"
        config = {
            "username": "",
            "secret_path": "EJsW2EeBo9lY",
            "password": "",
            "host": UI_HOST,
            "port": UI_PORT,
            "proxy_port": LOCAL_PROXY_PORT,
            "routing_mode": "auto",
            "force_country": "",
            "routing_ip_type": "all",
            "connection_enabled": True,
            "fixed_node_id": "",
            "favorite_node_ids": [],
            "fav_fail_fallback": True
        }
        updated = False
        if auth_file.exists():
            try:
                data = json.loads(auth_file.read_text(encoding="utf-8"))
                for key, val in data.items():
                    config[key] = val
                for key in ["host", "port", "proxy_port", "routing_mode", "force_country", "routing_ip_type", "connection_enabled", "fixed_node_id", "favorite_node_ids", "fav_fail_fallback"]:
                    if key not in data:
                        updated = True
            except Exception:
                pass

        if not config.get("username"):
            config["username"] = generate_random_username()
            updated = True

        if not config.get("password"):
            config["password"] = generate_random_password()
            updated = True

        normalized_port = bounded_int(config.get("port"), UI_PORT, 1, 65535)
        if normalized_port != config.get("port"):
            config["port"] = normalized_port
            updated = True

        normalized_proxy_port = bounded_int(config.get("proxy_port"), LOCAL_PROXY_PORT, 1024, 65535)
        if normalized_proxy_port == normalized_port:
            fallback_proxy_port = LOCAL_PROXY_PORT if LOCAL_PROXY_PORT != normalized_port else 7928
            if fallback_proxy_port == normalized_port:
                fallback_proxy_port = 7929
            normalized_proxy_port = fallback_proxy_port
        if normalized_proxy_port != config.get("proxy_port"):
            config["proxy_port"] = normalized_proxy_port
            updated = True

        if not auth_file.exists() or updated:
            try:
                DATA_DIR.mkdir(exist_ok=True, parents=True)
                auth_file.write_text(json.dumps(config, ensure_ascii=False, indent=2), encoding="utf-8")
            except Exception:
                pass

        return config

def managed_account_status() -> dict[str, Any]:
    ui_cfg = load_ui_config()
    return {
        "username": str(ui_cfg.get("username") or ""),
        "totpSupported": False,
    }

def _valid_managed_credentials(username: str, password: str) -> bool:
    if not 1 <= len(username) <= 64 or username != username.strip():
        return False
    if any(ord(character) < 0x20 or ord(character) == 0x7F for character in username):
        return False
    if not 12 <= len(password) <= 256 or password != password.strip():
        return False
    return not any(ord(character) < 0x20 or ord(character) == 0x7F for character in password)

def _write_ui_config_atomic(config: dict[str, Any]) -> None:
    DATA_DIR.mkdir(exist_ok=True, parents=True)
    auth_file = DATA_DIR / "ui_auth.json"
    temporary = auth_file.with_name(f".{auth_file.name}.{secrets.token_hex(8)}.tmp")
    descriptor = -1
    try:
        descriptor = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(descriptor, "w", encoding="utf-8") as destination:
            descriptor = -1
            json.dump(config, destination, ensure_ascii=False, indent=2)
            destination.write("\n")
            destination.flush()
            os.fsync(destination.fileno())
        os.replace(temporary, auth_file)
    finally:
        if descriptor >= 0:
            os.close(descriptor)
        try:
            temporary.unlink()
        except FileNotFoundError:
            pass

def update_managed_account(username: str, password: str) -> dict[str, Any]:
    username = str(username or "")
    password = str(password or "")
    if not _valid_managed_credentials(username, password):
        return {"ok": False, "error_code": "invalid_credentials"}
    with lock:
        ui_cfg = load_ui_config()
        ui_cfg["username"] = username
        ui_cfg["password"] = password
        _write_ui_config_atomic(ui_cfg)
        active_sessions.clear()
    return {"ok": True}

def verify_managed_account(username: str, password: str) -> dict[str, Any]:
    ui_cfg = load_ui_config()
    expected_username = str(ui_cfg.get("username") or "")
    expected_password = str(ui_cfg.get("password") or "")
    username_matches = hmac.compare_digest(str(username or ""), expected_username)
    password_matches = hmac.compare_digest(str(password or ""), expected_password)
    if username_matches and password_matches:
        return {"ok": True}
    return {"ok": False, "error_code": "credentials_rejected"}

def issue_managed_ui_session() -> dict[str, Any]:
    expires_at = time.time() + 300
    token = secrets.token_urlsafe(32)
    with lock:
        active_sessions[token] = expires_at
    return {
        "cookieName": "session",
        "sessionToken": token,
        "expiresAt": expires_at,
    }

# 初始化时优先从 ui_auth.json 加载保存的代理出站端口和网页端口配置以覆盖环境变量
try:
    _init_cfg = load_ui_config()
    if "proxy_port" in _init_cfg:
        LOCAL_PROXY_PORT = bounded_int(_init_cfg["proxy_port"], LOCAL_PROXY_PORT, 1024, 65535)
    if "port" in _init_cfg:
        UI_PORT = bounded_int(_init_cfg["port"], UI_PORT, 1, 65535)
    if "host" in _init_cfg:
        UI_HOST = _init_cfg["host"]
except Exception:
    pass

def get_session_token(password: str, username: str = "admin") -> str:
    salt = "aimilivpn_secure_salt_2026"
    return hashlib.sha256((username + ":" + password + salt).encode("utf-8")).hexdigest()

_last_cleanup_time = 0.0

def cleanup_old_logs(logs_dir: Path) -> None:
    global _last_cleanup_time
    now = time.time()
    with lock:
        if now - _last_cleanup_time < 3600:
            return
        _last_cleanup_time = now
    try:
        three_days_sec = 3 * 24 * 60 * 60
        for path in logs_dir.glob("*.json"):
            match = re.match(r"^(\d{4}-\d{2}-\d{2})\.json$", path.name)
            if match:
                date_str = match.group(1)
                try:
                    file_time = time.mktime(time.strptime(date_str, "%Y-%m-%d"))
                    today_str = time.strftime("%Y-%m-%d", time.localtime())
                    today_time = time.mktime(time.strptime(today_str, "%Y-%m-%d"))
                    if today_time - file_time >= three_days_sec:
                        with lock:
                            path.unlink()
                        print(f"[清理] 已删除3天前的旧日志文件: {path.name}", flush=True)
                except Exception:
                    if now - path.stat().st_mtime > three_days_sec:
                        with lock:
                            path.unlink()
        # 体积兜底：若按日 JSON 日志总计超过 20 MiB，清理最旧的非当日日志
        max_total_bytes = bounded_int(
            os.environ.get("VPNGATE_JSON_LOGS_MAX_BYTES"),
            20 * 1024 * 1024,
            1 * 1024 * 1024,
            512 * 1024 * 1024,
        )
        today_name = f"{time.strftime('%Y-%m-%d', time.localtime())}.json"
        dated_files = sorted(
            (p for p in logs_dir.glob("*.json") if re.match(r"^\d{4}-\d{2}-\d{2}\.json$", p.name)),
            key=lambda p: p.name,
        )
        total_size = 0
        sizes: list[tuple[Path, int]] = []
        for p in dated_files:
            try:
                sz = p.stat().st_size
                total_size += sz
                sizes.append((p, sz))
            except OSError:
                continue
        for p, sz in sizes:
            if total_size <= max_total_bytes:
                break
            if p.name == today_name:
                continue
            try:
                with lock:
                    p.unlink(missing_ok=True)
                total_size -= sz
                print(f"[清理] 日志目录超出上限，已删除旧日志: {p.name}", flush=True)
            except OSError:
                pass
    except Exception as e:
        print(f"[清理错误] 清理旧日志失败: {e}", flush=True)

def log_to_json(level: str, module: str, message: str) -> None:
    try:
        logs_dir = DATA_DIR / "logs"
        logs_dir.mkdir(exist_ok=True, parents=True)
        date_str = time.strftime("%Y-%m-%d", time.localtime())
        log_file = logs_dir / f"{date_str}.json"
        entry = {
            "timestamp": time.strftime("%Y-%m-%d %H:%M:%S", time.localtime()),
            "level": level,
            "module": module,
            "message": message
        }
        with lock:
            with open(log_file, "a", encoding="utf-8") as f:
                f.write(json.dumps(entry, ensure_ascii=False) + "\n")
        cleanup_old_logs(logs_dir)
    except Exception as e:
        print(f"[Log Error] Failed to write JSON log: {e}", flush=True)

def set_state(**updates: Any) -> None:
    state = get_state()
    state.update(updates)
    write_json(STATE_FILE, state)

def _file_stat_sig(path: Path) -> tuple[str, int, int]:
    try:
        st = path.stat()
        return (str(path), st.st_mtime_ns, st.st_size)
    except OSError:
        return (str(path), 0, -1)


def read_nodes() -> list[dict[str, Any]]:
    global _nodes_read_cache_key, _nodes_read_cache_items
    nodes_sig = _file_stat_sig(NODES_FILE)
    bl_sig = _file_stat_sig(BLACKLIST_FILE)
    cache_key = (*nodes_sig, *bl_sig)
    # 仅在真实磁盘文件存在且未发生变化时命中缓存（避免影响 mock read_json 的测试）
    if nodes_sig[2] >= 0:
        with _nodes_read_cache_lock:
            if _nodes_read_cache_key == cache_key:
                return [dict(item) for item in _nodes_read_cache_items]
    raw = read_json(NODES_FILE, [])
    if not isinstance(raw, list):
        return []
    blacklisted_ids = set(load_blacklist())
    filtered = [
        item
        for item in raw
        if isinstance(item, dict)
        and str(item.get("id") or "").strip() not in blacklisted_ids
    ]
    if nodes_sig[2] >= 0:
        after_sig = (*_file_stat_sig(NODES_FILE), *_file_stat_sig(BLACKLIST_FILE))
        if after_sig == cache_key:
            with _nodes_read_cache_lock:
                _nodes_read_cache_key = cache_key
                _nodes_read_cache_items = [dict(item) for item in filtered]
    return filtered


def cleanup_unreferenced_node_configs(
    nodes: list[dict[str, Any]] | None = None,
) -> dict[str, int]:
    """删除已不在候选池中的普通节点配置，保留槽位和正在使用的临时配置。"""
    CONFIG_DIR.mkdir(exist_ok=True, parents=True)
    current_nodes = read_nodes() if nodes is None else nodes
    referenced: set[Path] = set()
    for node in current_nodes:
        raw_path = str(node.get("config_file") or "").strip()
        if not raw_path:
            continue
        path = Path(raw_path)
        try:
            resolved = path.resolve()
        except OSError:
            continue
        if resolved.parent == CONFIG_DIR.resolve():
            referenced.add(resolved)
    runtime_ids = {str(active_openvpn_node_id or "").strip()}
    try:
        runtime_ids.update(reserved_slot_candidate_ids())
    except Exception:
        pass
    for candidate_id in runtime_ids:
        if not candidate_id:
            continue
        try:
            referenced.add((CONFIG_DIR / f"{safe_name(candidate_id)}.ovpn").resolve())
        except OSError:
            continue

    removed_files = 0
    removed_bytes = 0
    for path in CONFIG_DIR.glob("*.ovpn"):
        if path.name.startswith("."):
            continue
        try:
            resolved = path.resolve()
            if resolved in referenced:
                continue
            size = path.stat().st_size
            path.unlink()
            removed_files += 1
            removed_bytes += size
        except OSError:
            continue
    return {"removedFiles": removed_files, "removedBytes": removed_bytes}


def manual_required_candidate_ids() -> set[str]:
    """返回已经确认故障并等待人工处理的候选，避免继续计入健康节点池。"""
    result: set[str] = set()
    for key in [
        "main",
        *(f"slot:{index}" for index in range(MAX_EXIT_SLOTS)),
        *(f"standby:{index}" for index in standby_target_indices()),
    ]:
        row = egress_repair_store.get(key)
        if row.get("status") != "manual_required":
            continue
        for field in ("failed_candidate_id", "replacement_candidate_id"):
            candidate_id = str(row.get(field) or "").strip()
            if candidate_id:
                result.add(candidate_id)
    return result

def get_state() -> dict[str, Any]:
    global active_openvpn_node_id, is_connecting
    state = read_json(STATE_FILE, {})
    state.pop("password", None)
    state["active_openvpn_node_id"] = active_openvpn_node_id
    state["is_connecting"] = is_connecting
    state.setdefault("api_url", API_URL)
    state.setdefault("target_valid_nodes", TARGET_VALID_NODES)
    state.setdefault("fetch_interval_seconds", FETCH_INTERVAL_SECONDS)
    state.setdefault("check_interval_seconds", CHECK_INTERVAL_SECONDS)
    _proxy_display = f"[{LOCAL_PROXY_HOST}]" if ":" in LOCAL_PROXY_HOST else LOCAL_PROXY_HOST
    state["local_proxy"] = f"http://{_proxy_display}:{LOCAL_PROXY_PORT}"
    state.setdefault("last_fetch_status", "not_started")
    state.setdefault("last_check_message", "")
    state.setdefault("blacklisted_nodes", 0)

    # Pre-populate settings inputs in UI
    ui_cfg = load_ui_config()
    state["username"] = ui_cfg.get("username", "admin")
    state["port"] = ui_cfg.get("port", 8787)
    state["secret_path"] = ui_cfg.get("secret_path", "EJsW2EeBo9lY")
    state["password_set"] = bool(ui_cfg.get("password"))
    state["proxy_port"] = ui_cfg.get("proxy_port", 7928)
    state["routing_mode"] = ui_cfg.get("routing_mode", "auto")
    state["force_country"] = ui_cfg.get("force_country", "")
    state["routing_ip_type"] = ui_cfg.get("routing_ip_type", "all")
    state["routing_isp"] = ui_cfg.get("routing_isp", "")
    state["connection_enabled"] = ui_cfg.get("connection_enabled", True)
    state["fixed_node_id"] = ui_cfg.get("fixed_node_id", "")
    state["favorite_node_ids"] = ui_cfg.get("favorite_node_ids", [])
    state["fav_fail_fallback"] = ui_cfg.get("fav_fail_fallback", True)

    return state

def safe_main_status() -> dict[str, Any]:
    """Return the non-secret main egress status for Gateway."""
    state = get_state()
    enabled = main_connection_enabled()
    if not enabled:
        return {
            "enabled": False,
            "candidate_id": "",
            "country": "",
            "country_name": "",
            "proxy_type": "",
            "exit_ip": "",
            "port": int(state.get("proxy_port") or LOCAL_PROXY_PORT),
            "egress_ok": False,
            "active": False,
            "repair_status": "",
            "auto_repair_attempted": False,
            "last_error_code": "",
        }
    # The state file is durable UI metadata, while the process object is the
    # source of truth for a live main tunnel.  A failed reconnect can leave the
    # previous ``proxy_ok`` value in state.json for a short time; exposing that
    # value without a running process produced the contradictory API response
    # ``active=false, egress_ok=true`` and made Gateway render a stale fault.
    running = active_openvpn_running()
    active_id = str(active_openvpn_node_id or "") if running else ""
    active = next((node for node in read_nodes() if str(node.get("id") or "") == active_id), {})
    # Catalog maintenance may evict a live node. Its dial-time identity belongs
    # to the running tunnel, not to the replenishable candidate catalog.
    if not active and active_openvpn_identity.get("id") == active_id:
        active = dict(active_openvpn_identity)
    repair = egress_repair_store.get("main")
    main_egress_ok = bool(running and active_id and state.get("proxy_ok"))
    main_runtime = {
        "id": active_id,
        "egress_ok": main_egress_ok,
        "checked_at": (
            state.get("last_check_at")
            or state.get("checked_at")
            or state.get("updated_at")
            or 0
        ),
    }
    return {
        "enabled": True,
        "candidate_id": active_id,
        "country": str(active.get("country_short") or active.get("country") or "").upper() if active else "",
        "country_name": str(active.get("country") or "") if active else "",
        "proxy_type": normalize_proxy_type(active.get("ip_type")) if active else "",
        **({"ip_quality": str(active.get("quality") or "").strip().lower()} if active and str(active.get("quality") or "").strip() else {}),
        **(_node_quality_fields(main_runtime, active) if active else {}),
        **(_favorite_fields_for_node(active) if active else {}),
        "exit_ip": str(state.get("proxy_ip") or "") if running and state.get("proxy_ok") else "",
        "port": int(state.get("proxy_port") or LOCAL_PROXY_PORT),
        "egress_ok": main_egress_ok,
        "active": bool(running and active_id),
        **_speedtest_fields_for("main", active_id, current_main_device() if running else ""),
        "repair_status": repair.get("status", ""),
        "auto_repair_attempted": int(repair.get("attempt_count") or 0) > 0,
        "last_error_code": repair.get("error_code", ""),
    }


def main_assignment_snapshot() -> dict[str, Any]:
    """返回不含节点配置与认证材料的主切换状态。"""
    return main_assignment_coordinator.snapshot()


def main_mutation_allowed() -> bool:
    return main_assignment_coordinator.mutation_allowed()


def _acquire_runtime_mutation(*, assignment_action: bool = False, allow_main_repair: bool = False) -> bool:
    # Serialize manual main changes with automatic standby promotion.  The
    # re-entrant lock keeps nested decorated helpers safe in one thread.
    if not main_recovery_lock.acquire(blocking=False):
        return False
    if not mutation_lock.acquire(blocking=False):
        main_recovery_lock.release()
        return False
    refresh_authorized = bool(
        getattr(main_assignment_thread, "country_refresh_authorized", False)
    )
    with country_refresh_lock:
        refresh_running = country_refresh_state.get("state") == "running"
    if assignment_action:
        allowed = main_assignment_coordinator.assignment_action_allowed()
    elif allow_main_repair:
        allowed = main_assignment_coordinator.background_mutation_allowed()
    else:
        allowed = main_mutation_allowed()
    allowed = allowed and (not refresh_running or refresh_authorized)
    if not allowed:
        mutation_lock.release()
        main_recovery_lock.release()
        return False
    return True


def _release_runtime_mutation() -> None:
    mutation_lock.release()
    main_recovery_lock.release()


def _mutation_guard(
    busy_result: Any = None,
    *,
    raise_busy: bool = False,
    allow_main_repair: bool = False,
):
    def decorate(function):
        @functools.wraps(function)
        def guarded(*args, **kwargs):
            authorized = bool(getattr(main_assignment_thread, "authorized", False))
            if not _acquire_runtime_mutation(
                assignment_action=authorized,
                allow_main_repair=allow_main_repair,
            ):
                if raise_busy:
                    raise RuntimeError("主连接或 mutation lease 正在进行，请稍后再试")
                return dict(busy_result) if isinstance(busy_result, dict) else busy_result
            try:
                return function(*args, **kwargs)
            finally:
                _release_runtime_mutation()
        return guarded
    return decorate


def _slot_mutation_guard(busy_result: Any = None):
    """槽位操作只服从短时协议维护租约，不受主连接故障状态影响。"""
    def decorate(function):
        @functools.wraps(function)
        def guarded(*args, **kwargs):
            if not main_assignment_coordinator.assignment_action_allowed():
                return dict(busy_result) if isinstance(busy_result, dict) else busy_result
            authorized = bool(
                getattr(main_assignment_thread, "country_refresh_authorized", False)
            )
            with country_refresh_lock:
                refresh_running = country_refresh_state.get("state") == "running"
            if refresh_running and not authorized:
                return dict(busy_result) if isinstance(busy_result, dict) else busy_result
            return function(*args, **kwargs)
        return guarded
    return decorate


def _acquire_assignment_boundary() -> bool:
    if not _acquire_runtime_mutation(assignment_action=True):
        return False
    if not maintenance_lock.acquire(blocking=False):
        _release_runtime_mutation()
        return False
    if not exit_slots_supervise_lock.acquire(blocking=False):
        maintenance_lock.release()
        _release_runtime_mutation()
        return False
    return True


def _release_assignment_boundary() -> None:
    exit_slots_supervise_lock.release()
    maintenance_lock.release()
    _release_runtime_mutation()


def main_reserved_candidate_ids() -> set[str]:
    reserved = main_assignment_coordinator.reserved_candidate_ids()
    active_id = str(active_openvpn_node_id or "").strip()
    if active_id:
        reserved.add(active_id)
    reserved.update(dedicated_standby_candidate_ids())
    reserved.update(pending_candidate_snapshot())
    return reserved


def current_main_device() -> str:
    return str(active_openvpn_device or "tun0")


def current_main_table() -> int:
    return int(active_openvpn_table or 100)


def _main_connection_snapshot() -> dict[str, Any]:
    active_id = str(active_openvpn_node_id or "").strip()
    active = next(
        (item for item in read_nodes() if str(item.get("id") or "").strip() == active_id),
        {},
    )
    ui_cfg = load_ui_config()
    return {
        "candidate_id": active_id,
        "country": str(active.get("country_short") or "").strip().upper(),
        "proxy_type": normalize_proxy_type(active.get("ip_type")),
        "connection_enabled": bool(ui_cfg.get("connection_enabled", True)),
        "routing_mode": str(ui_cfg.get("routing_mode") or "auto"),
        "routing_ip_type": str(ui_cfg.get("routing_ip_type") or "all"),
        "fixed_node_id": str(ui_cfg.get("fixed_node_id") or ""),
        "restorable": bool(active_id and active and str(active.get("config_text") or "").strip()),
    }


def _main_validation() -> dict[str, bool]:
    result = check_proxy_health()
    proxy_ok = result.get("ok") is True
    return {
        # check_proxy_health 使用 socks5h 请求域名，成功同时证明代理 DNS 和真实出口。
        "dns_verified": proxy_ok,
        "exit_verified": proxy_ok and bool(str(result.get("ip") or "").strip()),
        "available": proxy_ok and active_openvpn_running(),
    }


def _stage_main_candidate(candidate_id: str) -> dict[str, bool]:
    main_assignment_thread.authorized = True
    try:
        try:
            connect_node(candidate_id)
        except CandidateUnavailableError as exc:
            if not exc.persisted:
                mark_candidate_unavailable(candidate_id, exc.reason_code)
            main_assignment_thread.candidate_failure_code = exc.reason_code
            raise
        validation = _main_validation()
        if not all(validation.values()):
            tunnel_running = active_openvpn_running()
            tunnel_egress_ok = False
            if tunnel_running:
                tunnel_egress_ok, _exit_ip = check_interface_exit_ip(current_main_device())
            if not tunnel_egress_ok:
                reason_code = (
                    "candidate_egress_failed"
                    if tunnel_running
                    else "candidate_dial_failed"
                )
                mark_candidate_unavailable(candidate_id, reason_code)
                main_assignment_thread.candidate_failure_code = reason_code
        return validation
    finally:
        main_assignment_thread.authorized = False


def _restore_main_candidate(previous: dict[str, Any]) -> dict[str, bool]:
    global is_connecting
    previous_id = str(previous.get("candidate_id") or "").strip()
    if not previous_id:
        return {"dns_verified": False, "exit_verified": False, "available": False}
    ui_cfg = load_ui_config()
    for key in (
        "connection_enabled",
        "routing_mode",
        "routing_ip_type",
        "fixed_node_id",
    ):
        if key in previous:
            ui_cfg[key] = previous[key]
    _write_ui_config_atomic(ui_cfg)
    with lock:
        is_connecting = False
    main_assignment_thread.authorized = True
    try:
        connect_node(previous_id)
        return _main_validation()
    finally:
        main_assignment_thread.authorized = False


def _stage_main_assignment_unlocked(
    candidate_id: str,
    country: str,
    proxy_type: str,
    expected_current_candidate_id: str,
    idempotency_key: str,
) -> dict[str, Any]:
    candidate_id = str(candidate_id or "").strip()
    country = str(country or "").strip().upper()
    proxy_type = normalize_proxy_type(proxy_type)
    expected = str(expected_current_candidate_id or "").strip()
    idempotency_key = str(idempotency_key or "").strip()
    if (
        not candidate_id
        or len(candidate_id) > 256
        or not re.fullmatch(r"[A-Z]{2}", country)
        or not proxy_type
        or not 8 <= len(idempotency_key) <= 256
    ):
        return {"ok": False, "error_code": "invalid_request"}
    candidate = next(
        (item for item in read_nodes() if str(item.get("id") or "").strip() == candidate_id),
        None,
    )
    if candidate is None:
        return {"ok": False, "error_code": "candidate_not_found"}
    if candidate.get("probe_status") != "available":
        return {"ok": False, "error_code": "candidate_unavailable"}
    if (
        str(candidate.get("country_short") or "").strip().upper() != country
        or normalize_proxy_type(candidate.get("ip_type")) != proxy_type
    ):
        return {"ok": False, "error_code": "candidate_mismatch"}
    if candidate_conflicts_with_ids(
        candidate, main_reserved_candidate_ids() | reserved_slot_candidate_ids()
    ):
        return {"ok": False, "error_code": "candidate_in_use"}
    main_assignment_thread.candidate_failure_code = ""
    result = main_assignment_coordinator.stage(
        candidate_id=candidate_id,
        country=country,
        proxy_type=proxy_type,
        expected_current_candidate_id=expected,
        idempotency_key=idempotency_key,
        current=_main_connection_snapshot(),
        slot_candidate_ids=reserved_slot_candidate_ids(),
        stage_candidate=_stage_main_candidate,
        restore_previous=_restore_main_candidate,
    )
    failure_code = str(
        getattr(main_assignment_thread, "candidate_failure_code", "") or ""
    )
    main_assignment_thread.candidate_failure_code = ""
    if result.get("ok") is False and failure_code in CANDIDATE_FAILURE_CODES:
        result = dict(result)
        result["error_code"] = failure_code
        result["candidate_rejected"] = True
    return result


def stage_main_assignment(
    candidate_id: str,
    country: str,
    proxy_type: str,
    expected_current_candidate_id: str,
    idempotency_key: str,
) -> dict[str, Any]:
    # A background pool scan can take minutes. Let a manual assignment stop it
    # after the current probe batch, then acquire the normal exclusive boundary.
    with country_refresh_lock:
        if country_refresh_state.get("state") == "running":
            return {"ok": False, "error_code": "operation_busy"}
    waiting_for_probe = maintenance_probe_active.is_set()
    if waiting_for_probe:
        main_assignment_requested.set()
    deadline = time.monotonic() + 60 if waiting_for_probe else 0
    while not _acquire_assignment_boundary():
        if not waiting_for_probe or time.monotonic() >= deadline:
            if waiting_for_probe:
                main_assignment_requested.clear()
            return {"ok": False, "error_code": "operation_busy"}
        time.sleep(0.1)
    if waiting_for_probe:
        main_assignment_requested.clear()
    try:
        return _stage_main_assignment_unlocked(
            candidate_id,
            country,
            proxy_type,
            expected_current_candidate_id,
            idempotency_key,
        )
    finally:
        _release_assignment_boundary()


def commit_main_assignment(operation_id: str) -> dict[str, Any]:
    if not _acquire_runtime_mutation(assignment_action=True):
        return {"ok": False, "error_code": "operation_busy"}
    try:
        return main_assignment_coordinator.commit(str(operation_id or "").strip())
    finally:
        _release_runtime_mutation()


def rollback_main_assignment(operation_id: str) -> dict[str, Any]:
    if not _acquire_assignment_boundary():
        return {"ok": False, "error_code": "operation_busy"}
    try:
        return main_assignment_coordinator.rollback(
            str(operation_id or "").strip(),
            _restore_main_candidate,
        )
    finally:
        _release_assignment_boundary()


def repair_commit_main_assignment(operation_id: str) -> dict[str, Any]:
    if not _acquire_assignment_boundary():
        return {"ok": False, "error_code": "operation_busy"}
    try:
        return main_assignment_coordinator.repair_commit(
            str(operation_id or "").strip(),
            _stage_repair_main_candidate,
        )
    finally:
        _release_assignment_boundary()


def _stage_repair_main_candidate(candidate_id: str) -> dict[str, bool]:
    global is_connecting
    with lock:
        is_connecting = False
    if str(active_openvpn_node_id or "").strip() == str(candidate_id or "").strip():
        validation = _main_validation()
        if all(validation.values()):
            return validation
    validation = _stage_main_candidate(candidate_id)
    deadline = time.monotonic() + 20
    while (
        not all(validation.values())
        and str(active_openvpn_node_id or "").strip() == str(candidate_id or "").strip()
        and active_openvpn_running()
        and time.monotonic() < deadline
    ):
        time.sleep(1)
        validation = _main_validation()
    return validation


def repair_replace_main_assignment(
    operation_id: str,
    candidate_id: str,
    country: str,
    proxy_type: str,
) -> dict[str, Any]:
    candidate_id = str(candidate_id or "").strip()
    country = str(country or "").strip().upper()
    proxy_type = normalize_proxy_type(proxy_type)
    if not _acquire_assignment_boundary():
        return {"ok": False, "error_code": "operation_busy"}
    try:
        candidate = next(
            (item for item in read_nodes() if str(item.get("id") or "").strip() == candidate_id),
            None,
        )
        if candidate is None:
            return {"ok": False, "error_code": "candidate_not_found"}
        if candidate.get("probe_status") != "available":
            return {"ok": False, "error_code": "candidate_unavailable"}
        if candidate_id in reserved_slot_candidate_ids():
            return {"ok": False, "error_code": "candidate_in_use"}
        if (
            str(candidate.get("country_short") or "").strip().upper() != country
            or normalize_proxy_type(candidate.get("ip_type")) != proxy_type
        ):
            return {"ok": False, "error_code": "candidate_mismatch"}
        return main_assignment_coordinator.repair_replace(
            str(operation_id or "").strip(),
            candidate_id,
            country,
            proxy_type,
            _stage_repair_main_candidate,
        )
    finally:
        _release_assignment_boundary()


def recover_main_assignment() -> dict[str, Any]:
    if not _acquire_assignment_boundary():
        return {"ok": False, "error_code": "operation_busy"}
    try:
        return main_assignment_coordinator.recover(_restore_main_candidate)
    finally:
        _release_assignment_boundary()


def acquire_mutation_lease(idempotency_key: str) -> dict[str, Any]:
    if not mutation_lock.acquire(blocking=False):
        return {"ok": False, "error_code": "operation_busy"}
    try:
        return main_assignment_coordinator.acquire_mutation_lease(idempotency_key)
    finally:
        mutation_lock.release()


def renew_mutation_lease(lease_id: str) -> dict[str, Any]:
    if not mutation_lock.acquire(blocking=False):
        return {"ok": False, "error_code": "operation_busy"}
    try:
        return main_assignment_coordinator.renew_mutation_lease(lease_id)
    finally:
        mutation_lock.release()


def release_mutation_lease(lease_id: str) -> dict[str, Any]:
    if not mutation_lock.acquire(blocking=False):
        return {"ok": False, "error_code": "operation_busy"}
    try:
        return main_assignment_coordinator.release_mutation_lease(lease_id)
    finally:
        mutation_lock.release()


def main_assignment_recovery_loop() -> None:
    while True:
        recover_main_assignment()
        time.sleep(5)


def _restore_main_from_dedicated_standby() -> bool:
    """Promote the main hot standby when startup has no live main process.

    A service restart intentionally clears the in-memory runtime maps before
    the standby supervisor is started.  Without this bootstrap path the
    supervisor would dial ``standby:0`` successfully, but no code would ever
    promote it, leaving Gateway with a ready tunnel that was not the main
    connection.  Dial at most one main standby here; the normal supervisor
    continues maintaining it after startup.
    """
    if active_openvpn_running():
        return True
    if not load_ui_config().get("connection_enabled", True):
        return False
    config = next(
        (row for row in dedicated_standby_config_snapshot() if row.get("target") == "main"),
        None,
    )
    if not config:
        return False
    index = int(config.get("index") or 0)
    standby_repair = egress_repair_store.get(f"standby:{index}")
    if standby_repair.get("status") == "manual_required":
        return False
    operation_lock = standby_operation_lock(index)
    if not operation_lock.acquire(blocking=False):
        return False
    try:
        with dedicated_standby_lock:
            runtime = dict(dedicated_standbys.get(index) or {})
        process = runtime.get("process")
        if process is None or process.poll() is not None or not runtime.get("egress_ok"):
            if not provision_dedicated_standby(index):
                return False
    finally:
        operation_lock.release()
    # Promotion acquires the same per-standby lock and must happen after the
    # provisioning lock is released.
    return promote_dedicated_standby_to_main()


def bootstrap_main_connection() -> dict[str, Any]:
    """Recover a persisted transaction, then restore the last healthy main before pool maintenance."""
    global is_connecting
    recovery = recover_main_assignment()
    if recovery.get("state") != "idle":
        return recovery
    if active_openvpn_running():
        return {"ok": True, "state": "active"}

    ui_cfg = load_ui_config()
    if not ui_cfg.get("connection_enabled", True):
        with lock:
            is_connecting = False
        return {"ok": True, "state": "disabled"}

    reserved = reserved_slot_candidate_ids()
    preferred = next(
        (
            node
            for node in read_nodes()
            if node.get("active")
            and node.get("probe_status") == "available"
            and str(node.get("id") or "").strip() not in reserved
        ),
        None,
    )
    with lock:
        is_connecting = False
    if preferred is not None:
        try:
            connect_node(str(preferred.get("id") or ""))
            return {"ok": True, "state": "connected"}
        except Exception as exc:
            log_to_json("WARNING", "VPN", f"启动时恢复旧主连接失败，将使用健康候选回退: {exc}")
            if _restore_main_from_dedicated_standby():
                return {"ok": True, "state": "connected"}
    elif _restore_main_from_dedicated_standby():
        return {"ok": True, "state": "connected"}
    auto_switch_node()
    connected = active_openvpn_running()
    if not connected and _restore_main_from_dedicated_standby():
        return {"ok": True, "state": "connected"}
    return {
        "ok": bool(connected),
        "state": "connected" if connected else "pending",
    }

def safe_name(value: str) -> str:
    value = re.sub(r"[^A-Za-z0-9_.-]+", "_", value.strip())
    return value.strip("._") or "node"

def clear_active_connection_state(message: str) -> None:
    global active_openvpn_process, active_openvpn_node_id
    global active_openvpn_device, active_openvpn_table, active_openvpn_config_path
    stop_process(active_openvpn_process)
    active_openvpn_process = None
    active_openvpn_node_id = ""
    active_openvpn_device = "tun0"
    active_openvpn_table = 100
    active_openvpn_config_path = ""
    with lock:
        nodes = read_nodes()
        for item in nodes:
            item["active"] = False
        write_json(NODES_FILE, sort_all_nodes(nodes))
    set_state(
        active_openvpn_node_id="",
        is_connecting=False,
        active_node_latency="无活动连接",
        proxy_ok=False,
        proxy_ip="",
        proxy_latency_ms=0,
        proxy_error=message,
        last_check_message=message,
    )

def parse_int(value: Any) -> int:
    try:
        return int(value)
    except (TypeError, ValueError):
        return 0

def proxy_basic_auth_header(username: str, password: str) -> str:
    token = base64.b64encode(f"{username}:{password}".encode("utf-8")).decode("ascii")
    return f"Proxy-Authorization: Basic {token}\r\n"

def recv_exact_from_socket(sock: socket.socket, size: int) -> bytes:
    data = b""
    while len(data) < size:
        chunk = sock.recv(size - len(data))
        if not chunk:
            raise RuntimeError("Unexpected EOF while reading proxy response")
        data += chunk
    return data

def read_http_response_head(sock: socket.socket, limit: int = 65536) -> bytes:
    data = b""
    while b"\r\n\r\n" not in data:
        chunk = sock.recv(4096)
        if not chunk:
            break
        data += chunk
        if len(data) > limit:
            raise RuntimeError("Proxy response header too large")
    if b"\r\n\r\n" not in data:
        raise RuntimeError("Incomplete HTTP proxy response header")
    return data

def socks5_address_bytes(host: str) -> tuple[int, bytes]:
    try:
        return 1, socket.inet_aton(host)
    except OSError:
        pass
    try:
        return 4, socket.inet_pton(socket.AF_INET6, host)
    except OSError:
        pass
    host_bytes = host.encode("idna")
    if len(host_bytes) > 255:
        raise RuntimeError("SOCKS5 target host name is too long")
    return 3, bytes([len(host_bytes)]) + host_bytes

def read_socks5_connect_reply(sock: socket.socket) -> None:
    header = recv_exact_from_socket(sock, 4)
    if header[0] != 5:
        raise RuntimeError("Invalid SOCKS5 reply version")
    atyp = header[3]
    if atyp == 1:
        recv_exact_from_socket(sock, 4)
    elif atyp == 3:
        domain_len = recv_exact_from_socket(sock, 1)[0]
        recv_exact_from_socket(sock, domain_len)
    elif atyp == 4:
        recv_exact_from_socket(sock, 16)
    else:
        raise RuntimeError(f"Invalid SOCKS5 reply address type: {atyp}")
    recv_exact_from_socket(sock, 2)
    if header[1] != 0:
        raise RuntimeError(f"SOCKS5 connection request rejected, code={header[1]}")

def format_host_port(host: str, port: int) -> str:
    return f"[{host}]:{port}" if ":" in host and not host.startswith("[") else f"{host}:{port}"

def fetch_api_text_via_proxy(url: str, ptype: str, phost: str, pport: int, use_ssl_verify: bool = True) -> str:
    import socket
    import ssl
    import urllib.parse

    parsed = urllib.parse.urlsplit(url)
    domain = parsed.hostname or "www.vpngate.net"
    port = parsed.port or (443 if parsed.scheme == "https" else 80)
    is_https = parsed.scheme == "https"
    path = parsed.path or "/"
    if parsed.query:
        path += "?" + parsed.query

    is_ipv6 = ":" in phost
    af = socket.AF_INET6 if is_ipv6 else socket.AF_INET
    s = None
    try:
        s = socket.socket(af, socket.SOCK_STREAM)
        s.settimeout(12)
        s.connect((phost, pport))
        proxy_user, proxy_pass = vpn_utils.get_upstream_proxy_auth()
        if ptype == "socks":
            # SOCKS5 Handshake
            if proxy_user is not None:
                s.sendall(b"\x05\x02\x00\x02")
            else:
                s.sendall(b"\x05\x01\x00")
            resp = recv_exact_from_socket(s, 2)
            if len(resp) < 2 or resp[0] != 5:
                raise RuntimeError("SOCKS5 authentication failed or unsupported")
            if resp[1] == 2:
                if proxy_user is None:
                    raise RuntimeError("SOCKS5 proxy requires username/password authentication")
                user_bytes = proxy_user.encode("utf-8")
                pass_bytes = (proxy_pass or "").encode("utf-8")
                if len(user_bytes) > 255 or len(pass_bytes) > 255:
                    raise RuntimeError("SOCKS5 proxy credentials are too long")
                s.sendall(b"\x01" + bytes([len(user_bytes)]) + user_bytes + bytes([len(pass_bytes)]) + pass_bytes)
                auth_resp = recv_exact_from_socket(s, 2)
                if len(auth_resp) < 2 or auth_resp[1] != 0:
                    raise RuntimeError("SOCKS5 username/password authentication failed")
            elif resp[1] != 0:
                raise RuntimeError("SOCKS5 authentication method unsupported")
            # SOCKS5 Connect
            atyp, addr_bytes = socks5_address_bytes(domain)
            req = b"\x05\x01\x00" + bytes([atyp]) + addr_bytes + port.to_bytes(2, 'big')
            s.sendall(req)
            read_socks5_connect_reply(s)
            # If HTTPS, wrap socket with SSL
            if is_https:
                ctx = ssl.create_default_context() if use_ssl_verify else ssl._create_unverified_context()
                s = ctx.wrap_socket(s, server_hostname=domain)
        else: # http proxy
            if is_https:
                # HTTP CONNECT tunnel
                authority = format_host_port(domain, port)
                auth_header = proxy_basic_auth_header(proxy_user, proxy_pass or "") if proxy_user is not None else ""
                req_str = f"CONNECT {authority} HTTP/1.1\r\nHost: {authority}\r\nUser-Agent: Mozilla/5.0 vpngate-openvpn-manager/2.0\r\n{auth_header}Proxy-Connection: Keep-Alive\r\n\r\n"
                s.sendall(req_str.encode('ascii'))
                resp = read_http_response_head(s)
                status_line = resp.split(b"\r\n", 1)[0].decode("utf-8", errors="replace")
                status_parts = status_line.split()
                status_code = int(status_parts[1]) if len(status_parts) >= 2 and status_parts[1].isdigit() else 0
                if status_code != 200:
                    raise RuntimeError(f"HTTP CONNECT tunnel failed: {status_line}")
                # Wrap socket with SSL
                ctx = ssl.create_default_context() if use_ssl_verify else ssl._create_unverified_context()
                s = ctx.wrap_socket(s, server_hostname=domain)
            else:
                # Direct HTTP request through proxy: request URI must be absolute
                pass

        # Send HTTP GET request
        if ptype == "http" and not is_https:
            request_uri = url
        else:
            request_uri = path

        req_headers = (
            f"GET {request_uri} HTTP/1.1\r\n"
            f"Host: {domain}\r\n"
            f"User-Agent: Mozilla/5.0 vpngate-openvpn-manager/2.0\r\n"
            f"Accept: text/plain,*/*\r\n"
            f"{proxy_basic_auth_header(proxy_user, proxy_pass or '') if ptype == 'http' and not is_https and proxy_user is not None else ''}"
            f"Connection: close\r\n\r\n"
        )
        s.sendall(req_headers.encode('utf-8'))

        # Read response
        response_data = b""
        while True:
            chunk = s.recv(4096)
            if not chunk:
                break
            response_data += chunk
            if len(response_data) > 10 * 1024 * 1024: # max 10MB safety guard
                break
    finally:
        if s is not None:
            try:
                s.close()
            except Exception:
                pass

    # Parse HTTP response
    header_end = response_data.find(b"\r\n\r\n")
    if header_end == -1:
        raise RuntimeError("Invalid HTTP response format")

    headers_part = response_data[:header_end].decode('utf-8', errors='replace')
    body_part = response_data[header_end+4:]

    # Check for HTTP status code
    lines = headers_part.splitlines()
    if not lines:
        raise RuntimeError("Empty response headers")
    status_line = lines[0]
    status_parts = status_line.split()
    if len(status_parts) >= 2:
        try:
            status_code = int(status_parts[1])
            if status_code != 200:
                raise RuntimeError(f"HTTP Server returned status {status_code}: {status_line}")
        except ValueError:
            pass

    # Handle chunked transfer encoding
    is_chunked = False
    for line in lines[1:]:
        if ":" in line:
            k, v = line.split(":", 1)
            if k.strip().lower() == "transfer-encoding" and "chunked" in v.lower():
                is_chunked = True
                break

    if is_chunked:
        decoded = b""
        idx = 0
        while idx < len(body_part):
            c_end = body_part.find(b"\r\n", idx)
            if c_end == -1:
                break
            chunk_size_str = body_part[idx:c_end].split(b";")[0].strip()
            try:
                chunk_size = int(chunk_size_str, 16)
            except ValueError:
                break
            if chunk_size == 0:
                break
            idx = c_end + 2
            decoded += body_part[idx : idx + chunk_size]
            idx += chunk_size + 2
        body_part = decoded

    return body_part.decode('utf-8', errors='replace')

def fetch_api_text_via_interface(
    url: str,
    interface: str,
    use_ssl_verify: bool = True,
) -> str:
    """通过现有 TUN 获取官方列表，避免本地网络对目标 TLS 的干扰。"""
    if not re.fullmatch(r"[A-Za-z0-9_.:-]+", interface):
        raise ValueError(f"无效的网络接口: {interface}")
    command = [
        "curl",
        "--silent",
        "--show-error",
        "--fail",
        "--location",
        "--ipv4",
        "--noproxy",
        "*",
        "--interface",
        interface,
        "--connect-timeout",
        "8",
        "--max-time",
        "25",
    ]
    if url.startswith("https://") and not use_ssl_verify:
        command.append("--insecure")
    command.append(url)
    completed = subprocess.run(
        command,
        capture_output=True,
        text=True,
        timeout=27,
    )
    if completed.returncode != 0:
        detail = (completed.stderr or "curl 请求失败").strip().splitlines()[-1]
        raise RuntimeError(f"经 {interface} 获取 API 失败: {detail[-180:]}")
    return completed.stdout


def fetch_api_text(url: str | None = None, use_ssl_verify: bool = True) -> str:
    if url is None:
        url = API_URL

    ptype, phost, pport = vpn_utils.get_upstream_proxy()
    if ptype and phost and pport:
        try:
            print(f"[fetch_api_text] 监测到上游代理 ({ptype}://{phost}:{pport})，尝试通过代理获取 API...", flush=True)
            return fetch_api_text_via_proxy(url, ptype, phost, pport, use_ssl_verify)
        except Exception as e:
            print(f"[fetch_api_text] 通过代理获取 API 失败: {e}，尝试使用直连/默认系统代理...", flush=True)
            log_to_json("WARNING", "Main", f"使用代理 {ptype}://{phost}:{pport} 获取 API 失败: {e}")

    request = urllib.request.Request(
        url,
        headers={
            "User-Agent": "Mozilla/5.0 vpngate-openvpn-manager/2.0",
            "Accept": "text/plain,*/*",
        },
    )
    try:
        if url.startswith("https://") and not use_ssl_verify:
            import ssl
            ctx = ssl._create_unverified_context()
            with urllib.request.urlopen(request, timeout=12, context=ctx) as response:
                return response.read().decode("utf-8", errors="replace")
        with urllib.request.urlopen(request, timeout=12) as response:
            return response.read().decode("utf-8", errors="replace")
    except Exception as direct_error:
        if active_openvpn_running() and policy_routing_ready("tun0", 100):
            try:
                print("[fetch_api_text] 直连失败，尝试经现有主隧道 tun0 获取 API...", flush=True)
                return fetch_api_text_via_interface(url, "tun0", use_ssl_verify)
            except Exception as tunnel_error:
                log_to_json(
                    "WARNING",
                    "Main",
                    f"经主隧道 tun0 获取 API 失败: {tunnel_error}",
                )
        raise direct_error

def parse_vpngate_rows(text: str) -> list[dict[str, str]]:
    lines = [line for line in text.splitlines() if line and not line.startswith("*")]
    if lines and lines[0].startswith("#"):
        lines[0] = lines[0][1:]
    return list(csv.DictReader(lines))


def build_country_catalog(
    rows: list[dict[str, str]], observed_at: float | None = None
) -> list[dict[str, Any]]:
    """从原始目录生成不含节点配置的国家统计。"""
    timestamp = time.time() if observed_at is None else observed_at
    counts: dict[str, dict[str, Any]] = {}
    for row in rows:
        code = str(row.get("CountryShort") or "").strip().upper()
        if not re.fullmatch(r"[A-Z]{2}", code):
            continue
        country_long = str(row.get("CountryLong") or "").strip()
        name = vpn_utils.COUNTRY_TRANSLATIONS.get(country_long, country_long or code)
        item = counts.setdefault(
            code,
            {"code": code, "name": name, "candidateCount": 0, "observedAt": timestamp},
        )
        item["candidateCount"] += 1
    return [counts[code] for code in sorted(counts)]


def store_country_catalog(rows: list[dict[str, str]]) -> None:
    catalog = build_country_catalog(rows)
    write_json(COUNTRY_CATALOG_FILE, catalog)
    metadata = load_pool_metadata()
    metadata.update(
        officialCandidateCount=sum(item["candidateCount"] for item in catalog),
        officialCountryCount=len(catalog),
        observedAt=max((item["observedAt"] for item in catalog), default=0.0),
    )
    store_pool_metadata(metadata)


def country_catalog_snapshot() -> list[dict[str, Any]]:
    refresh_capacity_limits()
    raw = read_json(COUNTRY_CATALOG_FILE, [])
    if not isinstance(raw, list):
        return []
    nodes = read_nodes()
    valid_nodes = [item for item in nodes if item.get("probe_status") == "available"]
    stats = recovery_policy.country_statistics(
        nodes, time.time(), _recovery_settings()["freshnessSeconds"]
    )
    stats_by_code = {row["code"]: row for row in stats}
    valid_country_count = len({str(item.get("country_short") or "").upper() for item in valid_nodes if item.get("country_short")})
    official_total = sum(max(0, parse_int(item.get("candidateCount"))) for item in raw if isinstance(item, dict))
    result: list[dict[str, Any]] = []
    for item in raw:
        if not isinstance(item, dict):
            continue
        code = str(item.get("code") or "").strip().upper()
        if not re.fullmatch(r"[A-Z]{2}", code):
            continue
        available = stats_by_code.get(code, {})
        result.append(
            {
                "code": code,
                "name": str(item.get("name") or code),
                "candidateCount": max(0, parse_int(item.get("candidateCount"))),
                "observedAt": float(item.get("observedAt") or 0),
                "officialCandidateTotal": official_total,
                "validNodeCount": len(valid_nodes),
                "validCountryCount": valid_country_count,
                "targetValidNodeCount": TARGET_VALID_POOL_SIZE,
                "maxValidNodeCount": MAX_VALID_POOL_SIZE,
                "dialableCount": int(available.get("dialableCount") or 0),
                "freshEgressCount": int(available.get("freshEgressCount") or 0),
                "residentialCount": int(available.get("residentialCount") or 0),
                "datacenterCount": int(available.get("datacenterCount") or 0),
                "checkedAt": float(available.get("checkedAt") or 0),
                "ipQualityPassCount": None,
                "ipQualityStatus": "not_implemented",
            }
        )
    return sorted(result, key=lambda row: (
        -int(row.get("freshEgressCount") or 0),
        -int(row.get("dialableCount") or 0),
        -int(row.get("residentialCount") or 0),
        row["code"],
    ))

def decode_config(encoded: str) -> str:
    return base64.b64decode(encoded.encode("ascii"), validate=False).decode("utf-8", errors="replace")

def load_blacklist() -> dict[str, dict[str, Any]]:
    now = time.time()
    raw = read_json(BLACKLIST_FILE, {})
    if not isinstance(raw, dict):
        return {}
    cleaned: dict[str, dict[str, Any]] = {}
    changed = False
    for key, entry in raw.items():
        if not isinstance(entry, dict):
            changed = True
            continue
        until = float(entry.get("until", 0) or 0)
        if until and until > now:
            cleaned[str(key)] = entry
        else:
            changed = True
    if changed:
        write_json(BLACKLIST_FILE, cleaned)
    return cleaned

def mark_blacklisted(node: dict[str, Any], message: str) -> None:
    node_id = str(node.get("id") or "").strip()
    if not node_id:
        return
    blacklist = load_blacklist()
    now = time.time()
    blacklist[node_id] = {
        "id": node_id,
        "ip": node.get("ip") or node.get("remote_host") or "",
        "country": node.get("country", ""),
        "reason": message,
        "marked_at": now,
        "until": now + INVALID_BACKOFF_SECONDS,
    }
    write_json(BLACKLIST_FILE, blacklist)


def mark_candidate_unavailable(
    candidate_id: str,
    reason_code: str,
    now: float | None = None,
) -> bool:
    """持久淘汰已由本服务证明拨号或出口失败的候选。"""
    candidate_id = str(candidate_id or "").strip()
    reason_code = str(reason_code or "").strip()
    if not candidate_id or reason_code not in CANDIDATE_FAILURE_CODES:
        return False
    checked_at = time.time() if now is None else float(now)
    with lock:
        nodes = read_nodes()
        failed: dict[str, Any] | None = None
        updated: list[dict[str, Any]] = []
        for item in nodes:
            current = dict(item)
            if str(current.get("id") or "").strip() == candidate_id:
                current["probe_status"] = "unavailable"
                current["probe_message"] = reason_code
                current["last_probe_at"] = checked_at
                current["probed_at"] = checked_at
                current.pop("exit_ip", None)
                current.pop("exit_ip_checked_at", None)
                failed = current
            updated.append(current)
        if failed is None:
            return False

        blacklist = load_blacklist()
        blacklist[candidate_id] = {
            "id": candidate_id,
            "ip": failed.get("ip") or failed.get("remote_host") or "",
            "country": failed.get("country") or "",
            "reason": reason_code,
            "reason_code": reason_code,
            "marked_at": checked_at,
            "until": checked_at + INVALID_BACKOFF_SECONDS,
        }
        protected_ids = node_pool.protected_node_ids(
            active_openvpn_node_id,
            list(reserved_slot_candidate_ids()),
        )
        protected_ids.update(main_assignment_coordinator.reserved_candidate_ids())
        rebalanced = node_pool.rebalance_valid_pool(
            updated, [], protected_ids, set(), limit=MAX_VALID_POOL_SIZE
        )
        if (
            candidate_id not in {str(item.get("id") or "") for item in rebalanced}
            and len(rebalanced) < MAX_VALID_POOL_SIZE
        ):
            rebalanced.append(failed)
        write_json(BLACKLIST_FILE, blacklist)
        write_json(NODES_FILE, rebalanced)
    return True

def row_to_node(row: dict[str, str], config_text: str) -> dict[str, Any]:
    ip = row.get("IP", "")
    country_short = row.get("CountryShort", "")
    remote_host, remote_port, proto = vpn_utils.parse_remote(config_text, ip)
    node_id = safe_name("_".join([country_short or "XX", ip or remote_host, str(remote_port), proto]))
    config_path = CONFIG_DIR / f"{node_id}.ovpn"

    country_long = row.get("CountryLong", "")
    country_zh = vpn_utils.COUNTRY_TRANSLATIONS.get(country_long, vpn_utils.COUNTRY_TRANSLATIONS.get(country_long.strip(), country_long))
    return {
        "id": node_id,
        "country": country_zh,
        "country_short": country_short,
        "host_name": row.get("HostName", ""),
        "ip": ip,
        "score": parse_int(row.get("Score")),
        "ping": parse_int(row.get("Ping")),
        "speed": parse_int(row.get("Speed")),
        "sessions": parse_int(row.get("NumVpnSessions")),
        "owner": "",
        "asn": "",
        "as_name": "",
        "location": "",
        "ip_type": "",
        "quality": "",
        "latency_ms": 0,
        "config_file": str(config_path),
        "config_text": config_text,
        "proto": proto,
        "remote_host": remote_host,
        "remote_port": remote_port,
        "fetched_at": time.time(),
        "probe_status": "not_checked",
        "probe_message": "",
        "probed_at": 0,
    }

def _prefer_residential_refresh() -> bool:
    return bool(_recovery_settings().get("preferResidentialRefresh", True))


def fetch_candidates(
    country: str = "", *, scan_limit: int | None = None, ignore_cooldown: bool = False, pre_enrich: bool = True,
) -> list[dict[str, Any]]:
    blacklist = load_blacklist()
    candidates: list[dict[str, Any]] = []
    seen_ips = set()
    fetch_succeeded = False

    # 检查本地是否有节点缓存，以确定最大重试尝试次数
    has_cache = len(cached_nodes()) > 0
    max_attempts = 1 if has_cache else 2

    # 尝试 URLs 队列: 1. HTTPS(验证证书) 2. HTTPS(不验证证书) 3. HTTP
    attempts_targets = [
        (API_URL, True),
        (API_URL, False)
    ]
    if API_URL.startswith("https://"):
        attempts_targets.append((API_URL.replace("https://", "http://"), True))

    log_to_json("INFO", "Main", "开始拉取官方 API 节点列表...")

    last_err = None
    for url, verify_ssl in attempts_targets:
        for i in range(max_attempts):
            if i > 0:
                time.sleep(1.5)
            try:
                msg = f"尝试拉取 {url} (SSL验证: {verify_ssl}, 第 {i+1} 次尝试)..."
                print(f"[fetch_candidates] {msg}", flush=True)
                log_to_json("INFO", "Main", msg)
                api_text = fetch_api_text(url, verify_ssl)
                rows = parse_vpngate_rows(api_text)
                try:
                    store_country_catalog(rows)
                except OSError as catalog_error:
                    log_to_json("WARNING", "Main", f"保存国家目录失败: {catalog_error}")
                normalized_country = str(country or "").strip().upper()
                if normalized_country:
                    rows = node_pool.filter_country_rows(rows, normalized_country)
                fetch_succeeded = True
                for row in rows:
                    if len(candidates) >= (MAX_FETCH_ROWS if scan_limit is None else scan_limit):
                        break
                    ip = row.get("IP", "")
                    if not ip or ip in seen_ips:
                        continue
                    encoded = row.get("OpenVPN_ConfigData_Base64", "")
                    if not encoded:
                        continue
                    try:
                        config_text = decode_config(encoded)
                        node = row_to_node(row, config_text)
                    except Exception as row_exc:
                        print(f"[fetch_candidates] 跳过损坏的节点配置记录: {row_exc}", flush=True)
                        log_to_json("WARNING", "Main", f"跳过损坏的节点配置记录: {row_exc}")
                        continue
                    entry = blacklist.get(node["id"])
                    if not ignore_cooldown and entry and float(entry.get("until", 0) or 0) > time.time():
                        continue
                    candidates.append(node)
                    seen_ips.add(ip)
                break
            except Exception as e:
                last_err = e
                print(f"[fetch_candidates] 拉取失败 (URL: {url}, 验证: {verify_ssl}): {e}", flush=True)
                log_to_json("WARNING", "Main", f"拉取失败 (URL: {url}, 验证: {verify_ssl}): {e}")
        if fetch_succeeded:
            break

    if not fetch_succeeded:
        err_code, diag_msg = vpn_utils.diagnose_api_failure(API_URL)
        full_err_msg = f"获取官方 API 节点最终失败: {last_err} | 诊断结果: {diag_msg}"
        print(f"[错误代码 {err_code}] {full_err_msg}", flush=True)
        log_to_json("ERROR", "Main", f"[错误代码 {err_code}] {full_err_msg}")
        set_state(
            last_fetch_status="error",
            last_fetch_error_code=err_code,
            last_fetch_message=diag_msg
        )
        if last_err:
            raise RuntimeError(diag_msg) from last_err
        else:
            raise RuntimeError(diag_msg)

    if pre_enrich and candidates and _prefer_residential_refresh():
        try:
            vpn_utils.enrich_ip_info(candidates, max_batches=3)
        except Exception as enrich_exc:
            print(f"[fetch_candidates] 拨号前批量预分类 IP 失败（已降级忽略）: {enrich_exc}", flush=True)

    set_state(
        last_fetch_at=time.time(),
        last_fetch_status="ok",
        last_fetch_message=f"Fetched {len(candidates)} unique candidates across multiple attempts.",
        blacklisted_nodes=len(blacklist),
    )
    log_to_json("INFO", "Main", f"成功获取官方 API 节点，共 {len(candidates)} 个候选节点")
    return candidates

def cached_nodes() -> list[dict[str, Any]]:
    return read_nodes()

_openvpn_version = None

def split_openvpn_command() -> list[str]:
    try:
        return shlex.split(OPENVPN_CMD, posix=(os.name != "nt")) or ["openvpn"]
    except ValueError as exc:
        raise RuntimeError(f"OPENVPN_CMD 配置无法解析: {exc}") from exc

def get_openvpn_version() -> float:
    global _openvpn_version
    if _openvpn_version is not None:
        return _openvpn_version
    try:
        cmd = split_openvpn_command()
        res = subprocess.run(cmd + ["--version"], capture_output=True, text=True, timeout=2)
        match = re.search(r"OpenVPN\s+(\d+\.\d+)", res.stdout or res.stderr)
        if match:
            _openvpn_version = float(match.group(1))
            return _openvpn_version
    except Exception:
        pass
    _openvpn_version = 2.4
    return _openvpn_version

def openvpn_command(config_file: str, route_nopull: bool, dev: str = "tun0", extra_args: list[str] | None = None, *, keep_alive: bool = False) -> list[str]:
    command = split_openvpn_command()
    command.extend(
        [
            "--config",
            config_file,
            "--dev",
            dev,
            "--dev-type",
            "tun",
            "--pull-filter",
            "ignore",
            "route-ipv6",
            "--pull-filter",
            "ignore",
            "ifconfig-ipv6",
            "--route-delay",
            "2",
            "--connect-retry-max",
            str(OPENVPN_CONNECT_RETRY_MAX),
            "--connect-timeout",
            "15",
            "--auth-user-pass",
            str(AUTH_FILE),
            "--auth-nocache",
        ]
    )

    version = get_openvpn_version()
    if version >= 2.5:
        command.extend(["--data-ciphers", "AES-128-CBC:AES-256-GCM:AES-128-GCM:CHACHA20-POLY1305"])
    else:
        command.extend(["--ncp-ciphers", "AES-128-CBC:AES-256-GCM:AES-128-GCM:CHACHA20-POLY1305"])

    command.extend(["--verb", "3"])

    if os.path.exists("/etc/ssl/certs"):
        command.extend(["--capath", "/etc/ssl/certs"])

    content = ""
    try:
        content = Path(config_file).read_text(encoding="utf-8", errors="replace")
        if vpn_utils.is_config_tcp(content):
            ptype, host, port = vpn_utils.get_upstream_proxy()
            auth_file = upstream_proxy_auth_file()
            if ptype == "socks" and host and port:
                command.extend(["--socks-proxy", host, str(port)])
                if auth_file:
                    command.append(auth_file)
            elif ptype == "http" and host and port:
                command.extend(["--http-proxy", host, str(port)])
                if auth_file:
                    command.append(auth_file)
    except Exception:
        pass

    lower_cfg = content.lower()
    if not re.search(r"(?m)^\s*(mssfix|fragment)\b", lower_cfg):
        # 规避日韩家宽 PPPoE Path-MTU=1432 引起的 EMSGSIZE 分片丢包
        command.extend(["--mssfix", "1360"])

    if keep_alive:
        if not re.search(r"(?m)^\s*persist-tun\b", lower_cfg):
            command.append("--persist-tun")
        if not re.search(r"(?m)^\s*persist-key\b", lower_cfg):
            command.append("--persist-key")
        # 只屏蔽服务端推送的激进 ping-restart 10，保留 ping 3 心跳频率，
        # 避免 SoftEther 服务端 10 秒收不到客户端心跳将空闲主连接/热备踢下线。
        command.extend(["--pull-filter", "ignore", "ping-restart"])
        if not re.search(r"(?m)^\s*(keepalive|ping-restart)\b", lower_cfg):
            command.extend(["--keepalive", "3", "45"])

    if route_nopull:
        command.append("--route-nopull")
    if extra_args:
        command.extend(extra_args)
    return command

def stop_process(process: subprocess.Popen[str] | None) -> None:
    if process is None or process.poll() is not None:
        return
    process.terminate()
    try:
        process.wait(timeout=8)
    except subprocess.TimeoutExpired:
        process.kill()

def kill_existing_openvpn_processes() -> None:
    if not sys.platform.startswith("linux"):
        return
    try:
        own_markers = [
            str(DATA_DIR),
            str(CONFIG_DIR),
            str(AUTH_FILE),
            str(UPSTREAM_PROXY_AUTH_FILE),
        ]
        killed_pids: list[int] = []
        proc_root = Path("/proc")
        if not proc_root.exists():
            return
        protected_pids: set[int] = set()
        with dedicated_standby_lock:
            for runtime in dedicated_standbys.values():
                proc = runtime.get("process")
                rpid = getattr(proc, "pid", None)
                if isinstance(rpid, int) and rpid > 0 and proc is not None and proc.poll() is None:
                    protected_pids.add(rpid)
        with exit_slots_lock:
            for slot_rt in exit_slots.values():
                proc = slot_rt.get("process")
                rpid = getattr(proc, "pid", None)
                if isinstance(rpid, int) and rpid > 0 and proc is not None and proc.poll() is None:
                    protected_pids.add(rpid)
        for proc_dir in proc_root.iterdir():
            if not proc_dir.name.isdigit():
                continue
            pid = int(proc_dir.name)
            if pid == os.getpid() or pid in protected_pids:
                continue
            try:
                raw = (proc_dir / "cmdline").read_bytes()
            except OSError:
                continue
            if not raw:
                continue
            args = [part.decode("utf-8", errors="replace") for part in raw.split(b"\0") if part]
            if not args:
                continue
            cmdline = " ".join(args)
            executable = Path(args[0]).name.lower()
            if "openvpn" not in executable and "openvpn" not in cmdline.lower():
                continue
            # 多出口槽位隧道带有 AIMILI_SLOT 标记，由槽位供给器单独管理，主连接清理时不得误杀
            if SLOT_PROCESS_MARKER in cmdline or STANDBY_PROCESS_MARKER in cmdline:
                continue
            if any(marker and marker in cmdline for marker in own_markers):
                try:
                    os.kill(pid, signal.SIGTERM)
                    killed_pids.append(pid)
                except ProcessLookupError:
                    pass
                except PermissionError:
                    print(f"[Cleanup] No permission to terminate OpenVPN PID {pid}", flush=True)
        if killed_pids:
            time.sleep(0.5)
            for pid in killed_pids:
                try:
                    raw = (proc_root / str(pid) / "cmdline").read_bytes()
                    cmdline = " ".join(part.decode("utf-8", errors="replace") for part in raw.split(b"\0") if part)
                    if any(marker and marker in cmdline for marker in own_markers):
                        os.kill(pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                except (OSError, PermissionError):
                    pass
            print(f"[Cleanup] Terminated AimiliVPN OpenVPN processes: {killed_pids}", flush=True)
    except Exception as e:
        print(f"[Cleanup Error] Failed to kill existing OpenVPN processes: {e}", flush=True)

def update_handshake_status(line_lower: str) -> None:
    status_map = {
        "resolving": ("解析域名", "正在解析服务器域名与 IP 地址..."),
        "udp link local": ("物理连接", "已创建本地套接字，开始尝试发送数据包..."),
        "tcp link local": ("物理连接", "已创建本地套接字，开始尝试发送数据包..."),
        "tls: initial packet": ("证书握手", "已成功发送首包，正在与远程服务器建立 TLS 安全通道..."),
        "verify ok": ("证书校验", "服务器证书校验成功，正在进行身份验证..."),
        "peer connection initiated": ("协商加密", "控制通道已建立，已初始化与服务器的加密对等连接..."),
        "push_request": ("请求配置", "正在向服务器发送 PUSH_REQUEST 请求配置参数与 IP 分配..."),
        "push_reply": ("应用配置", "已接收服务器 PUSH_REPLY，获取到 IP 分配，正在准备配置网卡..."),
        "tun/tap device": ("创建网卡", "正在创建虚拟通道并打开 TUN 虚拟网卡设备..."),
        "do_ifconfig": ("网卡配置", "正在为虚拟网卡配置 IP 地址及相关网络属性..."),
    }
    for key, (short_status, detailed_desc) in status_map.items():
        if key in line_lower:
            set_state(active_node_latency=short_status, last_check_message=detailed_desc)
            break

_openvpn_dns_lock = threading.Lock()
_openvpn_dns_owners: dict[str, object] = {}


def _begin_openvpn_dns_lifecycle(device: str) -> object:
    owner = object()
    with _openvpn_dns_lock:
        _openvpn_dns_owners[device] = owner
        proxy_server.clear_tun_dns_servers(device)
    return owner


def _end_openvpn_dns_lifecycle(device: str, owner: object) -> None:
    with _openvpn_dns_lock:
        if _openvpn_dns_owners.get(device) is not owner:
            return
        _openvpn_dns_owners.pop(device, None)
        proxy_server.clear_tun_dns_servers(device)


def register_pushed_dns(device: str, line: str, *, owner: object | None = None) -> None:
    """只接收当前进程 PUSH_REPLY 的 DNS，旧 reader 不得改写新隧道。"""
    if not device or "push_reply" not in line.lower():
        return
    servers = []
    for raw in re.findall(r"dhcp-option\s+DNS\s+([^,\s']+)", line, flags=re.IGNORECASE):
        try:
            servers.append(str(ipaddress.IPv4Address(raw)))
        except ipaddress.AddressValueError:
            continue
    with _openvpn_dns_lock:
        if owner is not None and _openvpn_dns_owners.get(device) is not owner:
            return
        if servers:
            proxy_server.register_tun_dns_servers(device, servers)
        else:
            # 重连后的 PUSH_REPLY 未再提供 IPv4 DNS，不能沿用旧服务端的 DNS。
            proxy_server.clear_tun_dns_servers(device)


def _is_noisy_openvpn_line(line: str, *, route_nopull: bool) -> bool:
    """过滤 OpenVPN --verb 3 下的高频无害证书/选项噪声，避免刷爆 systemd-journal 与 JSON 日志。"""
    lower = line.lower()
    if (
        "verify warning: depth=" in lower
        or "verify ok: depth=" in lower
        or "warning: experimental option --capath" in lower
        or "warning: no server certificate verification method has been enabled" in lower
    ):
        return True
    if route_nopull and "[push-options]" in lower and (
        "option 'dhcp-option'" in lower or "option 'redirect-gateway'" in lower
    ):
        return True
    return False


def _openvpn_log_level(line: str, *, route_nopull: bool) -> str:
    """Classify OpenVPN output without treating rejected pushed routes as failures.

    Aimili intentionally uses ``--route-nopull`` for split policy routing.  In
    that mode servers commonly push ``dhcp-option`` and ``redirect-gateway``;
    OpenVPN reports their rejection as an option error even though the tunnel
    and assigned address are valid.  Keep the raw line for diagnostics, but
    record it as INFO so it cannot masquerade as a failed recovery.
    """
    lower = line.lower()
    if route_nopull and "[push-options]" in lower and (
        "option 'dhcp-option'" in lower or "option 'redirect-gateway'" in lower
    ):
        return "INFO"
    if any(token in lower for token in ("error", "failed", "cannot", "fatal", "permission denied")):
        return "ERROR"
    if "warning" in lower or "warn" in lower or "deprecated" in lower:
        return "WARNING"
    return "INFO"

def run_openvpn_until_ready(config_file: str, keep_alive: bool, route_nopull: bool, timeout: int | None = None, dev: str = "tun0", extra_args: list[str] | None = None, report_status: bool = True) -> tuple[bool, str, subprocess.Popen[str] | None]:
    limit = timeout if timeout is not None else OPENVPN_TEST_TIMEOUT_SECONDS
    # Every OpenVPN launch, including short-lived probes, shares one hard process
    # budget.  With five active exits and two hot standbys this leaves exactly
    # two probe positions, so a country refresh cannot overwhelm a 512 MiB VPS.
    if not openvpn_capacity.acquire(timeout=max(1, limit + 5)):
        return False, "[错误代码 2010] [ERR_OVPN_CAPACITY] OpenVPN 进程已达到安全上限，请稍后重试。", None
    capacity_owned = True
    dns_owner = _begin_openvpn_dns_lifecycle(dev)
    try:
        process = subprocess.Popen(
            openvpn_command(config_file, route_nopull, dev, extra_args, keep_alive=keep_alive),
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            encoding="utf-8",
            errors="replace",
            cwd=str(ROOT_DIR),
        )
    except FileNotFoundError:
        _end_openvpn_dns_lifecycle(dev, dns_owner)
        openvpn_capacity.release()
        return False, "[错误代码 2001] [ERR_OVPN_CMD_NOT_FOUND] 未找到 openvpn 命令。原因: 系统未安装 openvpn，或 PATH 环境变量不正确。", None
    except OSError as exc:
        _end_openvpn_dns_lifecycle(dev, dns_owner)
        openvpn_capacity.release()
        return False, f"[错误代码 2002] [ERR_OVPN_START_FAILED] openvpn 启动失败: {exc}。原因: 系统权限不足或配置冲突。", None
    except Exception:
        _end_openvpn_dns_lifecycle(dev, dns_owner)
        openvpn_capacity.release()
        raise

    def release_capacity_when_process_exits(vpn_process=process) -> None:
        nonlocal capacity_owned
        try:
            vpn_process.wait()
        finally:
            _end_openvpn_dns_lifecycle(dev, dns_owner)
            if capacity_owned:
                capacity_owned = False
                openvpn_capacity.release()

    try:
        threading.Thread(target=release_capacity_when_process_exits, daemon=True).start()
    except Exception as exc:
        stop_process(process)
        _end_openvpn_dns_lifecycle(dev, dns_owner)
        if capacity_owned:
            capacity_owned = False
            openvpn_capacity.release()
        return False, f"OpenVPN capacity watcher failed: {exc}", None

    lines: queue.Queue[str | None] = queue.Queue()
    startup_done = [False]
    openvpn_logs: list[str] = []

    def reader(vpn_process=process) -> None:
        assert vpn_process.stdout is not None
        for line in vpn_process.stdout:
            line_str = line.rstrip()
            register_pushed_dns(dev, line_str, owner=dns_owner)
            if not startup_done[0]:
                openvpn_logs.append(line_str)
                lines.put(line_str)
            else:
                if keep_alive and report_status:
                    if not _is_noisy_openvpn_line(line_str, route_nopull=route_nopull):
                        print(f"[OpenVPN] {line_str}", flush=True)
                        level = _openvpn_log_level(line_str, route_nopull=route_nopull)
                        log_to_json(level, "VPN", f"[OpenVPN] {line_str}")
        if not startup_done[0]:
            lines.put(None)

    try:
        threading.Thread(target=reader, daemon=True).start()
    except Exception as exc:
        stop_process(process)
        _end_openvpn_dns_lifecycle(dev, dns_owner)
        return False, f"OpenVPN log reader thread failed: {exc}", None
    started = time.time()
    tail: list[str] = []
    ok = False
    message = "OpenVPN did not complete initialization."
    while time.time() - started < limit:
        try:
            line = lines.get(timeout=0.5)
        except queue.Empty:
            if process.poll() is not None:
                break
            continue
        if line is None:
            break
        if line:
            tail.append(line)
            tail = tail[-50:]
            if keep_alive and report_status and not _is_noisy_openvpn_line(line, route_nopull=route_nopull):
                print(f"[OpenVPN] {line}", flush=True)
        lower = line.lower()
        if keep_alive and report_status:
            update_handshake_status(lower)
        if "initialization sequence completed" in lower:
            ok = True
            message = f"OpenVPN connected in {int((time.time() - started) * 1000)} ms."
            break
        if "auth_failed" in lower or "authentication failed" in lower:
            message = "AUTH_FAILED"
            break
        if "cannot ioctl" in lower or "fatal error" in lower:
            message = line[-220:]
            break
    else:
        message = f"OpenVPN timeout after {limit}s."

    # 仅落盘关键日志：主连接跳过无害噪声行；静默探测/后台槽位仅记录错误或失败摘要，避免每天写入数万行冗余握手 JSON
    if report_status:
        for line_str in openvpn_logs:
            if _is_noisy_openvpn_line(line_str, route_nopull=route_nopull):
                continue
            level = _openvpn_log_level(line_str, route_nopull=route_nopull)
            log_to_json(level, "VPN", f"[OpenVPN] {line_str}")
    elif not ok:
        for line_str in tail[-5:]:
            if _is_noisy_openvpn_line(line_str, route_nopull=route_nopull):
                continue
            level = _openvpn_log_level(line_str, route_nopull=route_nopull)
            if level in ("ERROR", "WARNING"):
                log_to_json(level, "VPN", f"[OpenVPN:{dev}] {line_str}")

    if not ok:
        err_code, diag_msg = vpn_utils.diagnose_openvpn_failure(tail)
        message = f"[错误代码 {err_code}] {diag_msg} (原始日志尾部: {tail[-1][-100:] if tail else '无'})"
    startup_done[0] = True
    if not keep_alive or not ok:
        stop_process(process)
        _end_openvpn_dns_lifecycle(dev, dns_owner)
        process = None
    return ok, message, process


def _candidate_dial_failure_code(openvpn_message: str) -> str:
    """只把 OpenVPN 明确指向远端候选的启动错误分类为候选故障。"""
    normalized = str(openvpn_message or "").strip().lower()
    if any(
        marker in normalized
        for marker in (
            "auth_failed",
            "authentication failed",
            "err_ovpn_auth_failed",
            "connection refused",
            "connection timed out",
            "err_ovpn_conn_refused",
            "err_ovpn_no_route_to_host",
            "err_ovpn_node_unreachable",
            "err_ovpn_tls_blocked",
        )
    ):
        return "candidate_dial_failed"
    return ""


def _delete_policy_rules(table_str: str, max_attempts: int = 8) -> None:
    for _ in range(max_attempts):
        try:
            res = subprocess.run(["ip", "rule", "del", "table", table_str], capture_output=True, timeout=2)
            if res.returncode != 0:
                break
        except Exception:
            break


def setup_policy_routing(interface: str = "tun0", table: int = 100) -> bool:
    table_str = str(table)
    _delete_policy_rules(table_str)
    try:
        subprocess.run(["ip", "route", "flush", "table", table_str], capture_output=True, timeout=2)
    except Exception:
        pass

    success = False
    for attempt in range(1, 4):
        try:
            subprocess.run(["ip", "route", "add", "default", "dev", interface, "table", table_str], check=True, timeout=2)
            subprocess.run(["ip", "rule", "add", "oif", interface, "table", table_str], check=True, timeout=2)
            # 配置反向路径过滤 rp_filter 为 loose 模式 (2)，防止回包被内核静默丢弃
            for proc_path in ["all", "default", interface]:
                try:
                    subprocess.run(["sysctl", "-w", f"net.ipv4.conf.{proc_path}.rp_filter=2"], capture_output=True, timeout=2)
                except Exception:
                    pass
            print(f"[policy_routing] Enabled policy routing for interface {interface} (table {table_str}, attempt {attempt} success)", flush=True)
            success = True
            break
        except Exception as e:
            print(f"[policy_routing] Attempt {attempt} failed to enable policy routing: {e}", flush=True)
            time.sleep(1)

    if not success:
        print(f"[路由配置失败] [错误代码 3003] [ERR_ROUTE_TABLE_ADD_FAILED] 策略路由配置失败。原因: 无法向路由表 {table_str} 添加默认路由，这可能会导致通过 VPN 接口的出站路由无法正常解析。请检查系统是否支持策略路由、iproute2 工具是否完整，以及是否具有 root 权限。", flush=True)
        log_to_json("ERROR", "Routing", f"[错误代码 3003] [ERR_ROUTE_TABLE_ADD_FAILED] 策略路由配置失败。原因: 无法向路由表 {table_str} 添加默认路由")
    return success

def cleanup_policy_routing(table: int = 100) -> None:
    table_str = str(table)
    try:
        _delete_policy_rules(table_str)
        subprocess.run(["ip", "route", "flush", "table", table_str], capture_output=True, timeout=2)
        print(f"[policy_routing] Cleared policy routing table {table_str}", flush=True)
    except Exception:
        pass


def cleanup_orphaned_test_policy_routes() -> None:
    """清理服务异常退出时未执行 finally 而遗留的候选测试规则。"""
    if not sys.platform.startswith("linux"):
        return
    try:
        result = subprocess.run(
            ["ip", "rule", "show"],
            capture_output=True,
            text=True,
            timeout=2,
        )
    except Exception:
        return
    if result.returncode != 0:
        return

    first_table = TEST_ROUTE_TABLE_BASE + 2
    last_table = TEST_ROUTE_TABLE_BASE + 99
    orphaned_tables = {
        int(match.group(1))
        for line in result.stdout.splitlines()
        if (match := re.search(r"\b(?:lookup|table)\s+(\d+)\b", line))
        and first_table <= int(match.group(1)) <= last_table
    }
    for table in sorted(orphaned_tables):
        cleanup_policy_routing(table)


def policy_routing_ready(interface: str, table: int) -> bool:
    """确认指定 TUN 仍同时拥有默认路由和按出口接口选表规则。"""
    if not sys.platform.startswith("linux"):
        return True
    if not re.fullmatch(r"[A-Za-z0-9_.:-]+", str(interface or "")) or not 1 <= int(table) <= 2**31 - 1:
        return False
    try:
        routes = subprocess.run(
            ["ip", "route", "show", "table", str(table)],
            capture_output=True, text=True, timeout=2,
        )
        rules = subprocess.run(
            ["ip", "rule", "show"],
            capture_output=True, text=True, timeout=2,
        )
    except Exception:
        return False
    if routes.returncode != 0 or rules.returncode != 0:
        return False
    route_ok = any(
        line.split()[:1] == ["default"]
        and any(parts[index:index + 2] == ["dev", interface] for index in range(len(parts) - 1))
        for line in routes.stdout.splitlines()
        if (parts := line.split())
    )
    rule_ok = any(
        any(parts[index:index + 2] == ["oif", interface] for index in range(len(parts) - 1))
        and any(parts[index:index + 2] in (["lookup", str(table)], ["table", str(table)]) for index in range(len(parts) - 1))
        for line in rules.stdout.splitlines()
        if (parts := line.replace(":", " ").split())
    )
    return route_ok and rule_ok

def ensure_policy_routing(interface: str, table: int) -> bool:
    """OpenVPN 重连会删除随 TUN 消失的路由；在出口探测前按需重建。"""
    if policy_routing_ready(interface, table):
        return True
    setup_policy_routing(interface, table)
    return policy_routing_ready(interface, table)

@_mutation_guard(raise_busy=True)
def stop_active_openvpn() -> None:
    global active_openvpn_process, active_openvpn_node_id
    global active_openvpn_device, active_openvpn_table, active_openvpn_config_path
    with lock:
        cleanup_policy_routing(current_main_table())
        config_to_delete = active_openvpn_config_path or None
        if active_openvpn_node_id:
            nodes = read_nodes()
            node = next((item for item in nodes if item.get("id") == active_openvpn_node_id), None)
            if node and not config_to_delete:
                config_to_delete = node.get("config_file")

        stop_process(active_openvpn_process)
        active_openvpn_process = None
        active_openvpn_node_id = ""
        active_openvpn_device = "tun0"
        active_openvpn_table = 100
        active_openvpn_config_path = ""
        kill_existing_openvpn_processes()

        if config_to_delete:
            try:
                path = Path(config_to_delete)
                if path.exists():
                    path.unlink()
            except Exception:
                pass

def active_openvpn_running() -> bool:
    return active_openvpn_process is not None and active_openvpn_process.poll() is None


def node_quality_key(node: dict[str, Any]) -> tuple[int, int, int, int, int]:
    """真实出口测速优先；没有出口数据时兼容回退到服务器端口延迟。"""
    egress_latency = parse_int(node.get("egress_latency_ms"))
    egress_checked_at = parse_int(node.get("egress_latency_checked_at"))
    has_egress_latency = egress_latency > 0 and egress_checked_at > 0
    server_latency = parse_int(node.get("latency_ms")) or 999999
    protocol_priority = 0 if str(node.get("proto") or "").lower().startswith("udp") else 1
    return (
        0 if has_egress_latency else 1,
        egress_latency if has_egress_latency else server_latency,
        protocol_priority,
        server_latency,
        -parse_int(node.get("score")),
    )


def sort_all_nodes(nodes: list[dict[str, Any]]) -> list[dict[str, Any]]:
    runtime_active_id = str(active_openvpn_node_id or "")
    reserved_ids = main_assignment_coordinator.reserved_candidate_ids()
    prefer_res = _prefer_residential_refresh()
    def _sort_key(node: dict[str, Any]) -> tuple:
        if prefer_res:
            return (0 if node_pool.is_residential_node(node) else 1, *node_quality_key(node))
        return node_quality_key(node)
    available_nodes = sorted(
        [
            n
            for n in nodes
            if n.get("probe_status") == "available"
            or (runtime_active_id and str(n.get("id") or "") == runtime_active_id)
            or str(n.get("id") or "") in reserved_ids
        ],
        key=_sort_key,
    )
    return available_nodes


def prune_stored_unavailable_nodes() -> int:
    """从持久化节点池移除失效及未验证节点，返回移除数量。"""
    nodes = read_nodes()
    available_nodes = sort_all_nodes(nodes)
    removed = len(nodes) - len(available_nodes)
    if removed:
        write_json(NODES_FILE, available_nodes)
    return removed


def build_web_node_snapshot(
    nodes: list[dict[str, Any]],
    state: dict[str, Any],
    country_catalog: list[dict[str, Any]],
    refresh_state: dict[str, Any],
) -> dict[str, Any]:
    """构造原生网页所需的仅有效节点快照和官方目录统计。"""
    available_nodes = [
        node
        for node in sort_all_nodes(nodes)
        if node.get("probe_status") == "available"
    ]
    safe_nodes: list[dict[str, Any]] = []
    for node in available_nodes:
        safe_node = dict(node)
        safe_node.pop("config_text", None)
        safe_nodes.append(safe_node)

    official_node_count = sum(
        max(0, parse_int(item.get("candidateCount")))
        for item in country_catalog
        if isinstance(item, dict)
    )
    official_country_count = sum(
        1
        for item in country_catalog
        if isinstance(item, dict) and parse_int(item.get("candidateCount")) > 0
    )
    current_countries = {
        str(node.get("country_short") or node.get("country") or "").strip().upper()
        for node in available_nodes
        if str(node.get("country_short") or node.get("country") or "").strip()
    }
    return {
        "nodes": safe_nodes,
        "state": state,
        "country_catalog": country_catalog,
        "country_refresh": refresh_state,
        "node_stats": {
            "official_node_count": official_node_count,
            "official_country_count": official_country_count,
            "current_node_count": len(safe_nodes),
            "current_country_count": len(current_countries),
        },
    }

active_test_indexes = set()
test_indexes_lock = threading.Lock()

def get_free_test_index() -> int:
    with test_indexes_lock:
        for idx in range(2, 100):
            if idx not in active_test_indexes:
                active_test_indexes.add(idx)
                return idx
        raise RuntimeError("没有可用的 OpenVPN 测试网卡编号，请稍后重试")

def release_test_index(idx: int) -> None:
    with test_indexes_lock:
        active_test_indexes.discard(idx)

def test_config_path(node_id: str) -> Path:
    safe_id = safe_name(node_id)
    return CONFIG_DIR / f".test_{safe_id}_{uuid.uuid4().hex}.ovpn"

@_mutation_guard(raise_busy=True)
def test_node_by_id(node_id: str) -> dict[str, Any]:
    with lock:
        nodes = read_nodes()
        node = next((item for item in nodes if item.get("id") == node_id), None)
        if not node:
            raise ValueError(f"Node not found: {node_id}")
        config_text = node.get("config_text") or ""
        host = str(node.get("remote_host") or node.get("ip"))
        port = parse_int(node.get("remote_port"))
        fallback_ping = parse_int(node.get("ping"))

    temp_path = test_config_path(node_id)
    try:
        CONFIG_DIR.mkdir(exist_ok=True, parents=True)
        temp_path.write_text(config_text, encoding="utf-8")
    except Exception as exc:
        raise RuntimeError(f"Failed to write temp config file: {exc}") from exc

    latency = vpn_utils.ping_latency_ms(host, port, fallback_ping)
    index = None
    probe_capacity_owned = False
    try:
        probe_capacity_owned = openvpn_probe_capacity.acquire(timeout=17)
        if not probe_capacity_owned:
            raise RuntimeError("OpenVPN 临时检测已达到 2 路安全上限，请稍后重试")
        index = get_free_test_index()
        ok, message, _ = run_openvpn_until_ready(
            str(temp_path),
            keep_alive=False,
            route_nopull=True,
            timeout=12,
            dev=f"tun{index}",
            report_status=False,
        )
    finally:
        if index is not None:
            release_test_index(index)
        if probe_capacity_owned:
            openvpn_probe_capacity.release()
        try:
            temp_path.unlink(missing_ok=True)
        except OSError:
            pass

    enriched = {
        "id": node_id,
        "ip": host,
        "remote_host": host,
        "remote_port": port,
        "owner": "",
        "asn": "",
        "as_name": "",
        "location": "",
        "ip_type": "",
        "quality": "",
    }
    if ok:
        vpn_utils.enrich_ip_info([enriched])

    with lock:
        nodes = read_nodes()
        node = next((item for item in nodes if item.get("id") == node_id), None)
        if node:
            node["latency_ms"] = latency
            node["probe_status"] = "available" if ok else "unavailable"
            node["probe_message"] = message
            node["probed_at"] = time.time()
            if ok:
                node["owner"] = enriched["owner"]
                node["asn"] = enriched["asn"]
                node["as_name"] = enriched["as_name"]
                node["location"] = enriched["location"]
                node["ip_type"] = enriched["ip_type"]
                node["quality"] = enriched["quality"]
            else:
                mark_blacklisted(node, message)

            sorted_nodes = sort_all_nodes(nodes)
            write_json(NODES_FILE, sorted_nodes)
            res = next((item for item in sorted_nodes if item.get("id") == node_id), node)
            return res
        else:
            return {}

def tcp_prescreen_dead(nodes: list[dict[str, Any]]) -> dict[str, dict[str, Any]]:
    """分层测速第一层：对 TCP 协议节点做快速 TCP 连通性粗筛。

    仅对 proto 为 tcp 的节点生效（UDP/未知节点不参与，避免误杀）。TCP 握手失败的节点
    直接标记为不可用，跳过昂贵的完整 OpenVPN 拨号测试。返回 {node_id: 不可用结果}。
    """
    tcp_nodes = [n for n in nodes if str(n.get("proto", "")).lower().startswith("tcp")]
    if not tcp_nodes:
        return {}

    dev = vpn_utils.get_physical_interface()
    dead: dict[str, dict[str, Any]] = {}
    dead_lock = threading.Lock()

    def probe(n: dict[str, Any]) -> None:
        host = str(n.get("remote_host") or n.get("ip") or "")
        port = parse_int(n.get("remote_port"))
        if not host or not port:
            return
        if vpn_utils.tcp_latency_ms(host, port, dev) <= 0:
            with dead_lock:
                dead[n["id"]] = {
                    "id": n["id"],
                    "latency_ms": 0,
                    "probe_status": "unavailable",
                    "probe_message": "TCP 预筛失败：目标端口不可达，已跳过 OpenVPN 测试",
                    "probed_at": time.time(),
                    "owner": "",
                    "asn": "",
                    "as_name": "",
                    "location": "",
                    "ip_type": "",
                    "quality": "",
                }

    workers = min(TCP_PRESCREEN_CONCURRENCY, max(1, len(tcp_nodes)))
    with concurrent.futures.ThreadPoolExecutor(max_workers=workers) as executor:
        list(executor.map(probe, tcp_nodes))
    return dead


def probe_tunnel_egress(
    interface: str,
    urls: tuple[str, ...] | None = None,
    ip_check_urls: tuple[str, ...] | None = None,
    timeout: int | None = None,
    known_ip: str = "",
) -> dict[str, Any]:
    """先确认指定 TUN 的出口 IP，再测量常用 204 目标的中位耗时。"""
    targets = urls if urls is not None else EGRESS_PROBE_URLS
    ip_targets = ip_check_urls if ip_check_urls is not None else EGRESS_IP_CHECK_URLS
    limit = timeout if timeout is not None else EGRESS_PROBE_TIMEOUT_SECONDS
    total_latencies: list[int] = []
    connect_latencies: list[int] = []
    failures: list[str] = []
    egress_ip = str(known_ip or "").strip()
    ip_marker = "__AIMILI_EGRESS_IP__"
    marker = "__AIMILI_EGRESS_METRICS__"

    for url in (() if egress_ip else ip_targets):
        try:
            completed = subprocess.run(
                [
                    "curl",
                    "--silent",
                    "--show-error",
                    "--fail",
                    "--location",
                    "--ipv4",
                    "--noproxy",
                    "*",
                    "--interface",
                    interface,
                    "--connect-timeout",
                    str(limit),
                    "--max-time",
                    str(limit),
                    "--write-out",
                    f"\n{ip_marker}",
                    url,
                ],
                capture_output=True,
                text=True,
                timeout=limit + 2,
            )
        except FileNotFoundError:
            failures.append("未找到 curl 命令")
            break
        except (OSError, subprocess.TimeoutExpired) as exc:
            failures.append(f"{url}: {type(exc).__name__}")
            continue

        if completed.returncode != 0:
            detail = (completed.stderr or "curl 请求失败").strip().splitlines()[-1]
            failures.append(f"{url}: {detail[-160:]}")
            continue

        stdout = completed.stdout or ""
        body = stdout.rsplit(ip_marker, 1)[0] if ip_marker in stdout else stdout
        ip_text = body.strip()
        try:
            ipaddress.ip_address(ip_text)
        except ValueError:
            failures.append(f"{url}: 返回内容不是有效出口 IP")
            continue
        egress_ip = ip_text
        break

    if not egress_ip:
        detail = "; ".join(failures[-2:]) or "没有配置出口 IP 校验地址"
        return {
            "ok": False,
            "ip": "",
            "latency_ms": 0,
            "connect_latency_ms": 0,
            "successes": 0,
            "message": f"真实出口 IP 校验失败：{detail}",
        }

    if not targets:
        return {
            "ok": True,
            "ip": egress_ip,
            "latency_ms": 0,
            "connect_latency_ms": 0,
            "successes": 0,
            "message": "真实出口 IP 校验成功",
        }

    failures.clear()
    for url in targets:
        try:
            completed = subprocess.run(
                [
                    "curl",
                    "--silent",
                    "--show-error",
                    "--fail",
                    "--location",
                    "--ipv4",
                    "--noproxy",
                    "*",
                    "--interface",
                    interface,
                    "--connect-timeout",
                    str(limit),
                    "--max-time",
                    str(limit),
                    "--output",
                    os.devnull,
                    "--write-out",
                    f"{marker}%{{http_code}}\t%{{time_connect}}\t%{{time_total}}",
                    url,
                ],
                capture_output=True,
                text=True,
                timeout=limit + 2,
            )
        except FileNotFoundError:
            failures.append("未找到 curl 命令")
            break
        except (OSError, subprocess.TimeoutExpired) as exc:
            failures.append(f"{url}: {type(exc).__name__}")
            continue
        if completed.returncode != 0:
            detail = (completed.stderr or "curl 请求失败").strip().splitlines()[-1]
            failures.append(f"{url}: {detail[-160:]}")
            continue
        stdout = completed.stdout or ""
        if marker not in stdout:
            failures.append(f"{url}: 缺少测速结果")
            continue
        _, metrics = stdout.rsplit(marker, 1)
        try:
            status_text, connect_text, total_text = metrics.strip().split("\t", 2)
            status_code = int(status_text)
            connect_seconds = float(connect_text)
            total_seconds = float(total_text)
        except (ValueError, TypeError):
            failures.append(f"{url}: 返回耗时格式无效")
            continue
        if not 200 <= status_code < 400:
            failures.append(f"{url}: HTTP {status_code}")
            continue
        if connect_seconds <= 0 or total_seconds <= 0:
            failures.append(f"{url}: 返回耗时无效")
            continue
        connect_latencies.append(max(1, round(connect_seconds * 1000)))
        total_latencies.append(max(1, round(total_seconds * 1000)))

    if not total_latencies:
        detail = "; ".join(failures[-2:]) or "没有配置出口探测地址"
        return {
            "ok": False,
            "ip": egress_ip,
            "latency_ms": 0,
            "connect_latency_ms": 0,
            "successes": 0,
            "message": f"真实出口探测失败：{detail}",
        }

    return {
        "ok": True,
        "ip": egress_ip,
        "latency_ms": round(statistics.median(total_latencies)),
        "connect_latency_ms": round(statistics.median(connect_latencies)),
        "successes": len(total_latencies),
        "message": f"真实出口探测成功 {len(total_latencies)}/{len(targets)}",
    }


def check_interface_exit_ip(interface: str, timeout: int = 6) -> tuple[bool, str]:
    """通过指定测试隧道读取并校验公网出口 IP。"""
    for url in EGRESS_IP_CHECK_URLS:
        try:
            result = subprocess.run(
                [
                    "curl",
                    "--silent",
                    "--show-error",
                    "--noproxy",
                    "*",
                    "--ipv4",
                    "--interface",
                    interface,
                    url,
                    "--max-time",
                    str(timeout),
                ],
                capture_output=True,
                text=True,
                timeout=timeout + 2,
            )
        except (OSError, subprocess.TimeoutExpired):
            continue
        value = (result.stdout or "").strip()
        if result.returncode != 0 or not value:
            continue
        try:
            ipaddress.ip_address(value)
        except ValueError:
            continue
        return True, value
    return False, ""

def _probe_one_node(node: dict[str, Any]) -> dict[str, Any]:
    """完整验证单个节点，但不读取或写入节点池。"""
    node_id = node["id"]
    config_text = node.get("config_text") or ""
    host = str(node.get("remote_host") or node.get("ip"))
    port = parse_int(node.get("remote_port"))
    fallback_ping = parse_int(node.get("ping"))
    temp_path = test_config_path(node_id)
    try:
        CONFIG_DIR.mkdir(exist_ok=True, parents=True)
        temp_path.write_text(config_text, encoding="utf-8")
    except Exception as exc:
        return {
            **node,
            "latency_ms": 0,
            "probe_status": "unavailable",
            "probe_message": f"Failed to write configuration: {exc}",
            "probed_at": time.time(),
            "owner": "",
            "asn": "",
            "as_name": "",
            "location": "",
            "ip_type": "",
            "quality": "",
        }

    latency = vpn_utils.ping_latency_ms(host, port, fallback_ping)
    tun_index = None
    test_route_table = None
    process = None
    probe_capacity_owned = False
    ok = False
    message = "OpenVPN 未完成初始化"
    exit_ip = ""
    egress_rounds: list[dict[str, Any]] = []
    try:
        probe_capacity_owned = openvpn_probe_capacity.acquire(
            timeout=max(1, OPENVPN_TEST_TIMEOUT_SECONDS + 5)
        )
        if not probe_capacity_owned:
            message = "OpenVPN 临时检测已达到 2 路安全上限，请稍后重试"
            return {
                **node,
                "latency_ms": latency,
                "probe_status": "unavailable",
                "probe_message": message,
                "probed_at": time.time(),
                "owner": "",
                "asn": "",
                "as_name": "",
                "location": "",
                "ip_type": "",
                "quality": "",
            }
        tun_index = get_free_test_index()
        interface = f"tun{tun_index}"
        ok, message, process = run_openvpn_until_ready(
            str(temp_path),
            keep_alive=True,
            route_nopull=True,
            timeout=12,
            dev=interface,
            report_status=False,
        )
        if ok:
            test_route_table = TEST_ROUTE_TABLE_BASE + tun_index
            if not setup_policy_routing(interface, test_route_table):
                ok = False
                message = "临时出口路由配置失败"
            else:
                try:
                    exit_ok, exit_ip = check_interface_exit_ip(interface)
                except Exception:
                    exit_ok = False
                    exit_ip = ""
                    message = "公网出口检测失败"
                if exit_ok:
                    for _ in range(OPENVPN_PROBE_SUCCESS_ROUNDS):
                        measured = probe_tunnel_egress(interface, known_ip=exit_ip)
                        if measured.get("ok"):
                            egress_rounds.append(measured)
                    if egress_rounds:
                        message = str(egress_rounds[-1].get("message") or message)
                else:
                    ok = False
                    message = "OpenVPN 已连接，但公网出口 IP 校验失败"
    finally:
        if test_route_table is not None:
            cleanup_policy_routing(test_route_table)
        stop_process(process)
        if tun_index is not None:
            release_test_index(tun_index)
        if probe_capacity_owned:
            openvpn_probe_capacity.release()
        try:
            temp_path.unlink(missing_ok=True)
        except OSError:
            pass

    egress_latency = (
        round(statistics.median(parse_int(item.get("latency_ms")) for item in egress_rounds))
        if egress_rounds else 0
    )
    egress_connect_latency = (
        round(statistics.median(parse_int(item.get("connect_latency_ms")) for item in egress_rounds))
        if egress_rounds else 0
    )
    egress_successes = sum(parse_int(item.get("successes")) for item in egress_rounds)

    result = {
        **node,
        "ip": node.get("ip") or host,
        "remote_host": host,
        "remote_port": port,
        "latency_ms": latency,
        "egress_ip": exit_ip if ok else "",
        "egress_latency_ms": egress_latency if ok else 0,
        "egress_connect_latency_ms": egress_connect_latency if ok else 0,
        "egress_latency_checked_at": time.time() if ok else 0,
        "egress_probe_successes": egress_successes if ok else 0,
        "egress_probe_rounds": len(egress_rounds) if ok else 0,
        "probe_status": "available" if ok else "unavailable",
        "probe_message": message,
        "probed_at": time.time(),
        "owner": "",
        "asn": "",
        "as_name": "",
        "location": "",
        "ip_type": "",
        "quality": "",
    }
    if ok:
        result["exit_ip"] = exit_ip
        result["exit_ip_checked_at"] = time.time()
    return result


def probe_nodes(nodes: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """分层并发验证一批节点，返回输入顺序的结果且不持久化。"""
    dead_prescreen = tcp_prescreen_dead(nodes)
    if dead_prescreen:
        print(
            f"[分层测速] TCP 预筛淘汰 {len(dead_prescreen)} 个不可达节点，"
            f"剩余 {len(nodes) - len(dead_prescreen)} 个进入 OpenVPN 测试",
            flush=True,
        )

    by_id = {str(node.get("id") or ""): node for node in nodes}
    results = {
        node_id: {**by_id.get(node_id, {}), **result}
        for node_id, result in dead_prescreen.items()
    }
    remaining = [node for node in nodes if node.get("id") not in dead_prescreen]
    workers = min(OPENVPN_TEST_CONCURRENCY, max(1, len(remaining)))
    with concurrent.futures.ThreadPoolExecutor(max_workers=workers) as executor:
        futures = {executor.submit(_probe_one_node, node): node["id"] for node in remaining}
        for future in concurrent.futures.as_completed(futures):
            node_id = futures[future]
            try:
                results[node_id] = future.result()
            except Exception as exc:
                results[node_id] = {
                    **by_id[node_id],
                    "probe_status": "unavailable",
                    "probe_message": f"Test exception: {exc}",
                    "latency_ms": 0,
                    "probed_at": time.time(),
                }

    successful = [item for item in results.values() if item.get("probe_status") == "available"]
    if successful:
        try:
            vpn_utils.enrich_ip_info(successful)
        except Exception as exc:
            print(f"[probe_nodes] 批量富化 IP 失败: {exc}", flush=True)
    return [results[node["id"]] for node in nodes if node.get("id") in results]


@_mutation_guard(raise_busy=True)
def test_multiple_nodes(node_ids: list[str]) -> list[dict[str, Any]]:
    """按 ID 验证当前可见节点，并把结果写回节点池。"""
    with lock:
        current_nodes = read_nodes()
        to_test = [node for node in current_nodes if node.get("id") in node_ids]

    results = probe_nodes(to_test)
    results_by_id = {item["id"]: item for item in results}
    for item in results:
        if item.get("probe_status") != "available":
            mark_blacklisted(item, item.get("probe_message") or "OpenVPN 节点验证失败")
    with lock:
        current_nodes = read_nodes()
        for node in current_nodes:
            node_id = node.get("id")
            if node_id in results_by_id:
                node.update(results_by_id[node_id])
        write_json(NODES_FILE, sort_all_nodes(current_nodes))
    return results


def replenish_valid_pool(
    existing_nodes: list[dict[str, Any]],
    candidates: list[dict[str, Any]],
    blacklist: dict[str, dict[str, Any]],
    probe_batch,
    now: float | None = None,
    revalidate_existing: bool = True,
    stop_requested=None,
    bounded: bool = False,
    fresh_ids: set[str] | None = None,
    prefer_residential: bool | None = None,
) -> tuple[list[dict[str, Any]], dict[str, dict[str, Any]], dict[str, Any]]:
    """复验既有节点并分批补池，直到达到目标或候选耗尽；开启住宅优先时新住宅可置换旧机房。"""
    checked_at = time.time() if now is None else now
    prefer_res = _prefer_residential_refresh() if prefer_residential is None else bool(prefer_residential)
    hard_protected_ids = node_pool.protected_node_ids(
        active_openvpn_node_id,
        [*current_slot_node_ids(), *get_slot_pin_map().values()],
    )
    if bounded:
        hard_protected_ids.update(reserved_slot_candidate_ids())
    protected_ids = set(hard_protected_ids)
    protected_ids.update(fresh_ids or set())
    protected_pool = [
        item
        for item in existing_nodes
        if str(item.get("id") or "").strip() in protected_ids
    ]
    if revalidate_existing:
        pool = protected_pool
    else:
        seen_ids = {
            str(item.get("id") or "")
            for item in protected_pool
            if str(item.get("id") or "")
        }
        retained = []
        for item in existing_nodes:
            node_id = str(item.get("id") or "")
            if (
                not node_id
                or node_id in seen_ids
                or item.get("probe_status") != "available"
            ):
                continue
            retained.append(item)
            seen_ids.add(node_id)
        if prefer_res:
            retained.sort(key=node_pool.pool_quality_key)
        remaining_capacity = max(0, TARGET_VALID_POOL_SIZE - len(protected_pool))
        pool = protected_pool + retained[:remaining_capacity]
    failed_entries = dict(blacklist)
    for item in existing_nodes:
        node_id = str(item.get("id") or "")
        if (
            node_id
            and node_id not in protected_ids
            and item.get("probe_status") == "unavailable"
        ):
            failed_entries[node_id] = {
                "id": node_id,
                "ip": item.get("ip") or item.get("remote_host") or "",
                "country": item.get("country", ""),
                "reason": item.get("probe_message") or "上一轮 OpenVPN 节点验证失败",
                "marked_at": checked_at,
                "until": checked_at + PROBE_FAILURE_COOLDOWN_SECONDS,
            }
    preferred_ids = (
        {
            str(item.get("id") or "")
            for item in existing_nodes
            if item.get("probe_status") == "available"
            and str(item.get("id") or "") not in protected_ids
        }
        if revalidate_existing
        else set()
    )
    tested_ids: set[str] = set()
    tested_count = 0
    batch_count = 0
    deadline = time.monotonic() + 120

    def _replaceable_datacenter_indices(current_pool: list[dict[str, Any]]) -> list[int]:
        replaceable = [
            idx
            for idx, item in enumerate(current_pool)
            if str(item.get("id") or "").strip() not in hard_protected_ids
            and not node_pool.is_residential_node(item)
            and not favorite_store.is_favorite(item)
        ]
        # 按质量从差到好排序，优先淘汰最差的旧机房节点
        replaceable.sort(key=lambda idx: node_pool.pool_quality_key(current_pool[idx]), reverse=True)
        return replaceable

    while True:
        upgrade_mode = len(pool) >= TARGET_VALID_POOL_SIZE
        if upgrade_mode:
            if not prefer_res or not _replaceable_datacenter_indices(pool):
                break
        if bounded:
            host_facts = capacity.read_host_facts()
            bg_pressure = not capacity.pool_probe_allowed(host_facts)
            # 保底配额：只要硬资源护栏通过（内存>=96MiB 且 load1<=1.75），每轮允许缓慢串行保底测 2 个高优候选，
            # 避免单核 VPS 在正常上网期间被温和让路规则永久饿死（长期 0 探测）。
            if not bg_pressure and len(pool) >= 40 and active_openvpn_running():
                active_conns = int(proxy_server.proxy_capacity.snapshot().get("active", 0))
                if not capacity.background_scan_allowed(host_facts, active_proxy_conns=active_conns):
                    bg_pressure = len(pool) >= 80 and tested_count >= 2
            reason = (
                "assignment_priority" if stop_requested and stop_requested() else
                "resource_pressure" if bg_pressure else
                "batch_budget" if tested_count >= 32 or time.monotonic() >= deadline else ""
            )
            if reason:
                return pool, failed_entries, {"tested": tested_count, "batches": batch_count, "stop_reason": reason}
        queue = node_pool.candidate_queue(
            candidates,
            pool,
            failed_entries,
            tested_ids,
            checked_at,
            preferred_ids,
            favorite_matcher=favorite_store.is_favorite,
            prefer_residential=prefer_res,
        )
        if upgrade_mode:
            queue = [
                item
                for item in queue
                if favorite_store.is_favorite(item) or node_pool.is_residential_node(item)
            ]
            if not queue:
                break
        if not queue:
            return pool, failed_entries, {
                "tested": tested_count,
                "batches": batch_count,
                "stop_reason": "candidates_exhausted",
            }

        batch_size = 1 if bounded else NODE_TEST_BATCH_SIZE
        if upgrade_mode:
            batch_size = min(batch_size, len(_replaceable_datacenter_indices(pool)))
        elif not revalidate_existing:
            batch_size = min(
                batch_size,
                max(1, TARGET_VALID_POOL_SIZE - len(pool)),
            )
        batch = queue[: max(1, batch_size)]
        batch_ids = {str(item.get("id") or "") for item in batch}
        tested_ids.update(batch_ids)
        results = list(probe_batch(batch) or [])
        returned_ids = {str(item.get("id") or "") for item in results}
        for item in batch:
            node_id = str(item.get("id") or "")
            if node_id not in returned_ids:
                results.append(
                    {
                        **item,
                        "probe_status": "unavailable",
                        "probe_message": "节点探测未返回结果",
                        "probed_at": checked_at,
                    }
                )

        tested_count += len(batch)
        batch_count += 1
        if bounded:
            _set_country_refresh(testedCount=tested_count)
        if upgrade_mode:
            failed = []
            seen_pool_ids = {str(item.get("id") or "").strip() for item in pool}
            for item in results:
                node_id = str(item.get("id") or "").strip()
                if item.get("probe_status") != "available":
                    failed.append(item)
                    continue
                if not node_id or node_id in seen_pool_ids:
                    continue
                if node_pool.is_residential_node(item) or favorite_store.is_favorite(item):
                    replaceable = _replaceable_datacenter_indices(pool)
                    if replaceable:
                        evict_idx = replaceable[0]
                        seen_pool_ids.discard(str(pool[evict_idx].get("id") or "").strip())
                        pool[evict_idx] = item
                        seen_pool_ids.add(node_id)
        else:
            pool, failed = node_pool.merge_probe_results(
                pool, results, TARGET_VALID_POOL_SIZE
            )
        for item in results:
            if item.get("probe_status") == "available":
                failed_entries.pop(str(item.get("id") or ""), None)
        if stop_requested is not None and stop_requested():
            return pool, failed_entries, {
                "tested": tested_count, "batches": batch_count,
                "stop_reason": "assignment_priority",
            }
        for item in failed:
            node_id = str(item.get("id") or "")
            if not node_id:
                continue
            failed_entries[node_id] = {
                "id": node_id,
                "ip": item.get("ip") or item.get("remote_host") or "",
                "country": item.get("country", ""),
                "reason": item.get("probe_message") or "OpenVPN 节点验证失败",
                "marked_at": checked_at,
                "until": checked_at + PROBE_FAILURE_COOLDOWN_SECONDS,
            }

    return pool, failed_entries, {
        "tested": tested_count,
        "batches": batch_count,
        "stop_reason": "target_reached",
    }


def country_refresh_snapshot() -> dict[str, Any]:
    refresh_capacity_limits()
    with country_refresh_lock:
        snapshot = dict(country_refresh_state)
    if snapshot.get("state") in {"completed", "failed"}:
        return snapshot
    nodes = read_nodes()
    snapshot["cacheTotal"] = len(nodes)
    country = str(snapshot.get("country") or "").upper()
    snapshot["countryValidCount"] = sum(
        1 for item in nodes
        if item.get("probe_status") == "available"
        and (country == "ALL" or str(item.get("country_short") or "").upper() == country)
    )
    if snapshot.get("state") == "idle":
        persisted = load_pool_metadata().get("lastRefresh") or {}
        if isinstance(persisted, dict) and persisted:
            snapshot.update(persisted)
    return snapshot


def _set_country_refresh(**updates: Any) -> dict[str, Any]:
    with country_refresh_lock:
        country_refresh_state.update(updates)
        return dict(country_refresh_state)


def _replace_country_refresh(**values: Any) -> dict[str, Any]:
    with country_refresh_lock:
        country_refresh_state.clear()
        country_refresh_state.update(values)
        return dict(country_refresh_state)


def _country_refresh_worker(country: str, start_gate: threading.Event) -> None:
    start_gate.wait()
    main_assignment_thread.country_refresh_authorized = True
    try:
        # 单国补充沿用原有语义：扫描该国全部官方候选，并把所有通过
        # 本机复检的节点合并进全局池。全局 MAX_VALID_POOL_SIZE 仍是最终
        # 保护上限，但不能把单国结果错误截断为固定 5 个或 20 个。
        result = refresh_country_nodes(country, _lock_held=True)
        with country_refresh_lock:
            started_at = float(country_refresh_state.get("startedAt") or 0)
        final = dict(result)
        final.update(phase="", finishedAt=time.time())
        if started_at:
            final["startedAt"] = started_at
        _replace_country_refresh(**final)
    except Exception:
        with country_refresh_lock:
            started_at = float(country_refresh_state.get("startedAt") or 0)
        _replace_country_refresh(
            state="failed",
            country=country,
            phase="",
            startedAt=started_at,
            finishedAt=time.time(),
            resultCode="upstream_unavailable",
            errorCode="upstream_unavailable",
        )
    finally:
        main_assignment_thread.country_refresh_authorized = False
        if maintenance_lock.locked():
            maintenance_lock.release()


def _all_country_refresh_worker(start_gate: threading.Event) -> None:
    start_gate.wait()
    main_assignment_thread.country_refresh_authorized = True
    try:
        message = maintain_valid_nodes(force=False)
        with country_refresh_lock:
            still_running = (
                country_refresh_state.get("state") == "running"
                and country_refresh_state.get("country") == "ALL"
            )
            started_at = float(country_refresh_state.get("startedAt") or 0)
        if still_running:
            if message == "operation_busy":
                error_code = "operation_busy"
            elif "热备用接替" in str(message) or "主出口替换" in str(message):
                error_code = "recovery_priority"
            elif "正在运行" in str(message):
                error_code = "maintenance_busy"
            else:
                error_code = "upstream_unavailable"
            _replace_country_refresh(
                state="failed",
                country="ALL",
                phase="",
                startedAt=started_at,
                finishedAt=time.time(),
                resultCode=error_code,
                errorCode=error_code,
            )
    except Exception:
        with country_refresh_lock:
            started_at = float(country_refresh_state.get("startedAt") or 0)
        _replace_country_refresh(
            state="failed",
            country="ALL",
            phase="",
            startedAt=started_at,
            finishedAt=time.time(),
            resultCode="upstream_unavailable",
            errorCode="upstream_unavailable",
        )
    finally:
        main_assignment_thread.country_refresh_authorized = False


def _queued_country_refresh_worker(country: str) -> None:
    """在批次边界领取维护锁；请求立即返回，网页持续显示等待进度。"""
    main_assignment_thread.country_refresh_authorized = True
    deadline = time.monotonic() + 120
    try:
        while time.monotonic() < deadline:
            if _acquire_runtime_mutation(allow_main_repair=True):
                acquired = False
                try:
                    if not maintenance_lock.locked():
                        acquired = country == "ALL" or maintenance_lock.acquire(blocking=False)
                finally:
                    _release_runtime_mutation()
                if acquired:
                    country_refresh_requested.clear()
                    _set_country_refresh(phase="fetching")
                    gate = threading.Event()
                    gate.set()
                    if country == "ALL":
                        _all_country_refresh_worker(gate)
                    else:
                        _country_refresh_worker(country, gate)
                    return
            time.sleep(0.2)
        _set_country_refresh(state="failed", phase="", finishedAt=time.time(),
                             resultCode="maintenance_wait_timeout", errorCode="maintenance_wait_timeout")
        recovery_event("country_refresh", "wait_timeout", country=country)
    finally:
        country_refresh_requested.clear()
        main_assignment_thread.country_refresh_authorized = False


def start_country_refresh(country: str) -> dict[str, Any]:
    normalized_country = str(country or "").strip().upper()
    all_countries = normalized_country == "ALL"
    if not all_countries and not re.fullmatch(r"[A-Z]{2}", normalized_country):
        return {"state": "failed", "country": normalized_country, "errorCode": "invalid_country"}
    with country_refresh_lock:
        if country_refresh_state.get("state") == "running":
            return dict(country_refresh_state)
    if not _acquire_runtime_mutation(allow_main_repair=True):
        if maintenance_scan_active.is_set():
            with country_refresh_lock:
                if country_refresh_state.get("state") == "running":
                    return dict(country_refresh_state)
                accepted = _replace_country_refresh(
                    state="running", country=normalized_country, phase="waiting_maintenance",
                    testedCount=0, validCount=0, startedAt=time.time(), finishedAt=0, errorCode="",
                )
                country_refresh_requested.set()
                try:
                    threading.Thread(target=_queued_country_refresh_worker,
                                     args=(normalized_country,), daemon=True).start()
                except Exception:
                    country_refresh_requested.clear()
                    return _set_country_refresh(state="failed", phase="", finishedAt=time.time(),
                                                resultCode="worker_start_failed", errorCode="worker_start_failed")
                recovery_event("country_refresh", "queued", country=normalized_country)
                return accepted
        return {
            "state": "failed", "country": normalized_country,
            "resultCode": "operation_busy", "errorCode": "operation_busy",
        }
    with country_refresh_lock:
        if country_refresh_state.get("state") == "running":
            _release_runtime_mutation()
            return {
                "state": "failed", "country": normalized_country,
                "resultCode": "maintenance_busy", "errorCode": "maintenance_busy",
            }
    maintenance_acquired = False
    if maintenance_lock.locked() or (not all_countries and not maintenance_lock.acquire(blocking=False)):
        _release_runtime_mutation()
        return {
            "state": "failed", "country": normalized_country,
            "resultCode": "maintenance_busy", "errorCode": "maintenance_busy",
        }
    maintenance_acquired = not all_countries
    accepted = _replace_country_refresh(
        state="running",
        country=normalized_country,
        phase="fetching",
        catalogCount=0,
        officialCount=0,
        countryCandidateCount=0,
        testedCount=0,
        passedCount=0,
        failedCount=0,
        revalidatedCount=0,
        newUsableCount=0,
        usableCount=0,
        retainedCount=0,
        validCount=0,
        preservedCount=0,
        startedAt=time.time(),
        finishedAt=0.0,
        errorCode="",
    )
    start_gate = threading.Event()
    try:
        threading.Thread(
            target=_all_country_refresh_worker if all_countries else _country_refresh_worker,
            args=(start_gate,) if all_countries else (normalized_country, start_gate),
            name=f"country-refresh-{normalized_country}",
            daemon=True,
        ).start()
    except Exception:
        if maintenance_acquired:
            maintenance_lock.release()
        _release_runtime_mutation()
        return _set_country_refresh(
            state="failed",
            phase="",
            finishedAt=time.time(),
            resultCode="upstream_unavailable",
            errorCode="worker_start_failed",
        )
    _release_runtime_mutation()
    start_gate.set()
    return accepted


@_mutation_guard({
    "state": "failed", "country": "", "resultCode": "operation_busy",
    "errorCode": "operation_busy",
}, allow_main_repair=True)
def refresh_country_nodes(
    country: str,
    target_size: int | None = None,
    max_probes: int | None = None,
    _lock_held: bool = False,
) -> dict[str, Any]:
    """分批检查指定国家的全部候选，并把所有通过节点原子合并到全局池。"""
    normalized_country = str(country or "").strip().upper()
    if not re.fullmatch(r"[A-Z]{2}", normalized_country):
        return {"state": "failed", "country": normalized_country, "errorCode": "invalid_country"}
    if not main_assignment_coordinator.background_mutation_allowed():
        return {
            "state": "failed", "country": normalized_country,
            "resultCode": "operation_busy", "errorCode": "operation_busy",
        }
    if not _lock_held and not maintenance_lock.acquire(blocking=False):
        return {
            "state": "failed", "country": normalized_country,
            "resultCode": "maintenance_busy", "errorCode": "maintenance_busy",
        }

    try:
        explicit_full_country_scan = target_size is None and max_probes is None
        manual_failed_ids = manual_required_candidate_ids()
        existing_nodes = [
            item
            for item in read_nodes()
            if str(item.get("id") or "").strip() not in manual_failed_ids
        ]
        try:
            candidates = fetch_candidates(normalized_country, ignore_cooldown=explicit_full_country_scan)
            catalog = country_catalog_snapshot()
        except Exception:
            return {
                "state": "failed",
                "country": normalized_country,
                "resultCode": "upstream_unavailable",
                "errorCode": "upstream_unavailable",
                "officialCount": 0,
                "testedCount": 0,
                "usableCount": 0,
                "retainedCount": 0,
                "cacheTotal": len(existing_nodes),
                "finishedAt": time.time(),
            }
        prefer_res = _prefer_residential_refresh()
        candidates.sort(
            key=lambda item: (
                0 if favorite_store.is_favorite(item) else 1,
                node_pool.ip_type_probe_rank(item) if prefer_res else 0,
                0 if str(item.get("proto") or "").lower() == "udp" else 1,
                parse_int(item.get("latency_ms") or item.get("ping")) or 999999,
                str(item.get("id") or ""),
            )
        )
        catalog_count = sum(
            max(0, parse_int(item.get("candidateCount")))
            for item in catalog
        )
        official_count = sum(
            max(0, parse_int(item.get("candidateCount")))
            for item in catalog
            if str(item.get("code") or "").strip().upper() == normalized_country
        )
        if _lock_held:
            _set_country_refresh(
                phase="probing",
                catalogCount=catalog_count,
                officialCount=official_count,
                countryCandidateCount=len(candidates),
            )
        protected_ids = node_pool.protected_node_ids(
            active_openvpn_node_id,
            list(reserved_slot_candidate_ids()),
        )
        protected_ids.update(main_assignment_coordinator.reserved_candidate_ids())
        protected_ids.difference_update(manual_failed_ids)
        protected_country_nodes = [
            item
            for item in existing_nodes
            if str(item.get("country_short") or "").strip().upper() == normalized_country
            and str(item.get("id") or "").strip() in protected_ids
            and item.get("probe_status") == "available"
        ]
        existing_country_available_ids = {
            str(item.get("id") or "").strip()
            for item in existing_nodes
            if str(item.get("country_short") or "").strip().upper() == normalized_country
            and item.get("probe_status") == "available"
            and str(item.get("id") or "").strip()
        }
        preferred_ids = {
            str(item.get("id") or "").strip()
            for item in existing_nodes
            if str(item.get("country_short") or "").strip().upper() == normalized_country
            and item.get("probe_status") == "available"
            and str(item.get("id") or "").strip() not in protected_ids
        }
        blacklist = load_blacklist()
        tested_ids: set[str] = set()
        selected = list(protected_country_nodes)
        tested_count = 0
        passed_ids: set[str] = set()
        failed_ids: set[str] = set()
        full_country_scan = target_size is None
        selection_limit = (
            MAX_VALID_POOL_SIZE
            if full_country_scan
            else max(len(selected), min(MAX_VALID_POOL_SIZE, max(0, int(target_size))))
        )
        probe_limit = (
            len(candidates)
            if max_probes is None
            else max(0, min(len(candidates), int(max_probes)))
        )
        stop_reason = "candidates_exhausted" if full_country_scan else "target_reached"

        while tested_count < probe_limit and (full_country_scan or len(selected) < selection_limit):
            if pool_maintenance_should_yield():
                return {"state": "failed", "country": normalized_country,
                        "resultCode": "recovery_priority", "errorCode": "recovery_priority",
                        "testedCount": tested_count, "validCount": len(existing_country_available_ids)}
            queue = node_pool.candidate_queue(
                candidates,
                selected,
                {} if explicit_full_country_scan else blacklist,
                tested_ids,
                time.time(),
                preferred_ids,
                favorite_matcher=favorite_store.is_favorite,
                prefer_residential=prefer_res,
            )
            if not queue:
                stop_reason = "candidates_exhausted"
                break
            remaining = probe_limit - tested_count
            needed = remaining if full_country_scan else selection_limit - len(selected)
            if not capacity.pool_probe_allowed(capacity.read_host_facts()):
                return {"state": "failed", "country": normalized_country,
                        "resultCode": "resource_pressure", "errorCode": "resource_pressure",
                        "testedCount": tested_count, "validCount": len(existing_country_available_ids)}
            batch = queue[: min(1, remaining, needed)]
            batch_ids = {str(item.get("id") or "").strip() for item in batch}
            tested_ids.update(batch_ids)
            results = list(probe_nodes(batch) or [])
            returned_ids = {str(item.get("id") or "").strip() for item in results}
            for item in batch:
                node_id = str(item.get("id") or "").strip()
                if node_id not in returned_ids:
                    results.append(
                        {
                            **item,
                            "probe_status": "unavailable",
                            "probe_message": "节点探测未返回结果",
                            "probed_at": time.time(),
                        }
                    )
            tested_count += len(batch)
            passed_ids.update(
                str(item.get("id") or "").strip()
                for item in results
                if item.get("probe_status") == "available"
                and str(item.get("id") or "").strip()
            )
            for item in results:
                node_id = str(item.get("id") or "").strip()
                if item.get("probe_status") == "available":
                    blacklist.pop(node_id, None)
                log_to_json("INFO", "CountryRefresh", json.dumps({
                    "country": normalized_country, "candidateId": node_id,
                    "status": item.get("probe_status"),
                    "reason": str(item.get("probe_message") or "")[:240],
                }, ensure_ascii=False))
            selected, failed = node_pool.merge_probe_results(selected, results, selection_limit)
            for item in failed:
                node_id = str(item.get("id") or "").strip()
                if not node_id:
                    continue
                failed_ids.add(node_id)
                blacklist[node_id] = {
                    "id": node_id,
                    "ip": item.get("ip") or item.get("remote_host") or "",
                    "country": item.get("country", ""),
                    "reason": item.get("probe_message") or "OpenVPN 节点验证失败",
                    "marked_at": time.time(),
                    "until": time.time() + PROBE_FAILURE_COOLDOWN_SECONDS,
                }
            if _lock_held:
                _set_country_refresh(
                    testedCount=tested_count,
                    passedCount=len(passed_ids),
                    failedCount=len(failed_ids),
                )

        if tested_count >= probe_limit and (
            (not full_country_scan and len(selected) < selection_limit)
            or (full_country_scan and probe_limit < len(candidates))
        ):
            stop_reason = "probe_limit_reached"

        if pool_maintenance_should_yield():
            return {"state": "failed", "country": normalized_country,
                    "resultCode": "recovery_priority", "errorCode": "recovery_priority",
                    "testedCount": tested_count, "validCount": len(existing_country_available_ids)}
        if _lock_held:
            _set_country_refresh(phase="merging")
        selected_available_ids = {
            str(item.get("id") or "").strip()
            for item in selected
            if item.get("probe_status") == "available"
            and str(item.get("id") or "").strip() not in protected_ids
        }
        favorite_available_ids = {
            str(item.get("id") or "").strip()
            for item in [*existing_nodes, *selected]
            if item.get("probe_status") == "available" and favorite_store.is_favorite(item)
        }
        manual_ids = (selected_available_ids - existing_country_available_ids) | favorite_available_ids
        metadata = load_pool_metadata()
        merged = node_pool.rebalance_valid_pool(
            [item for item in existing_nodes if str(item.get("id") or "").strip() not in failed_ids],
            selected, protected_ids, manual_ids, limit=MAX_VALID_POOL_SIZE,
            prefer_residential=prefer_res,
        )
        favorite_store.touch_seen_nodes(merged)
        for item in merged:
            config_file = str(item.get("config_file") or "")
            config_text = str(item.get("config_text") or "")
            if not config_file or not config_text:
                continue
            config_path = Path(config_file)
            if config_path.is_absolute() and not config_path.exists():
                config_path.write_text(config_text, encoding="utf-8")
        write_json(BLACKLIST_FILE, blacklist)
        write_json(NODES_FILE, merged)
        cleanup_unreferenced_node_configs(merged)
        country_available_ids = {
            str(item.get("id") or "").strip()
            for item in merged
            if str(item.get("country_short") or "").strip().upper() == normalized_country
            and item.get("probe_status") == "available"
            and str(item.get("id") or "").strip()
        }
        valid_count = len(country_available_ids)
        new_usable_count = len(country_available_ids - existing_country_available_ids)
        retained_count = len(country_available_ids & existing_country_available_ids)
        revalidated_count = len(passed_ids & existing_country_available_ids)
        result = {
            "state": "completed",
            "country": normalized_country,
            "resultCode": (
                "no_official_candidates"
                if official_count == 0
                else "success" if valid_count > 0 else "no_usable_nodes"
            ),
            "catalogCount": catalog_count,
            "officialCount": official_count,
            "countryCandidateCount": len(candidates),
            "testedCount": tested_count,
            "passedCount": len(passed_ids),
            "failedCount": len(failed_ids),
            "revalidatedCount": revalidated_count,
            "usableCount": valid_count,
            "newUsableCount": new_usable_count,
            "retainedCount": retained_count,
            "validCount": valid_count,
            "preservedCount": len(protected_country_nodes),
            "stopReason": stop_reason,
            "cacheTotal": len(merged),
            "countryValidCount": valid_count,
            "targetValidNodeCount": TARGET_VALID_POOL_SIZE,
            "maxValidNodeCount": MAX_VALID_POOL_SIZE,
            "finishedAt": time.time(),
            "errorCode": "",
        }
        metadata["manualProtectedIds"] = sorted(manual_ids)
        metadata["manualProtectionExpiresRound"] = int(metadata.get("maintenanceRound") or 0) + 1
        metadata["lastRefresh"] = dict(result)
        store_pool_metadata(metadata)
        log_to_json("INFO", "CountryRefresh", json.dumps({
            **result, "beforeValidCount": len(existing_country_available_ids),
            "removedCount": len(existing_country_available_ids - country_available_ids),
        }, ensure_ascii=False))
        set_state(last_check_at=time.time(), last_check_message=f"国家 {normalized_country} 节点刷新完成")
        return result
    finally:
        if not _lock_held:
            maintenance_lock.release()

def mark_main_bad_node(node_id: str) -> None:
    """把主连接出口不通的节点加入冷却名单，冷却期内 auto_switch_node 不会再选回它。"""
    nid = str(node_id or "").strip()
    if nid:
        main_bad_nodes[nid] = time.time() + _recovery_settings()["candidateCooldownSeconds"]

def main_bad_node_ids() -> set[str]:
    """当前仍在冷却期内的主连接坏节点 id 集合。"""
    now = time.time()
    return {nid for nid, until in main_bad_nodes.items() if until > now}

def reset_main_proxy_connections() -> None:
    """主连接切换/重连成功且出口已验证后调用：强制断开主代理(7928)上所有下游连接，
    并清理 tun0 隧道 DNS 缓存。让 3x-ui/Xray 立即重连到新隧道，
    根治“切换后下游复用旧黑洞连接、必须重启 Xray 才恢复”。"""
    global main_egress_fail_count
    main_egress_fail_count = 0
    try:
        n = main_proxy_registry.close_all()
        proxy_server.purge_dns_cache(current_main_device())
        if n:
            print(f"[主代理] 节点切换完成，已重置 {n} 条下游连接并清隧道 DNS 缓存，强制其重连新隧道", flush=True)
            log_to_json("INFO", "Proxy", f"主连接切换后重置 {n} 条下游连接，强制重连新隧道")
    except Exception as e:
        print(f"[主代理] 重置下游连接异常: {e}", flush=True)


def automatic_main_candidates(country: str) -> list[dict[str, Any]]:
    """按国家筛选主连接替换候选；空国家允许自动路由跨国回退。"""
    country = str(country or "").strip().upper()
    if country and not re.fullmatch(r"[A-Z]{2}", country):
        return []
    reserved = reserved_slot_candidate_ids() | main_bad_node_ids()
    reserved_ips = candidate_ip_identities(reserved)
    candidates = [
        node
        for node in read_nodes()
        if node.get("probe_status") == "available"
        and str(node.get("id") or "") not in reserved
        and candidate_ip_identity(node) not in reserved_ips
        and re.fullmatch(r"[A-Z]{2}", str(node.get("country_short") or "").strip().upper())
        and (not country or str(node.get("country_short") or "").strip().upper() == country)
    ]
    candidates.sort(
        key=lambda node: (
            0 if normalize_proxy_type(node.get("ip_type")) == "residential" else 1,
            parse_int(node.get("latency_ms")) or 999999,
            -parse_int(node.get("score")),
        )
    )
    return candidates


def validated_repair_candidate(
    candidates: list[dict[str, Any]],
) -> dict[str, Any] | None:
    """在拆旧隧道前用临时 TUN 验证候选，最多并发 OPENVPN_TEST_CONCURRENCY 个。"""
    now = time.time()
    for candidate in candidates:
        probed_at = float(candidate.get("probed_at") or 0)
        if (
            candidate.get("probe_status") == "available"
            and candidate.get("exit_ip")
            and now - probed_at <= REPAIR_CANDIDATE_FRESH_SECONDS
        ):
            return candidate

    batch = candidates[:REPAIR_CANDIDATE_PROBE_LIMIT]
    if not batch:
        return None
    results = list(probe_nodes(batch) or [])
    by_id = {
        str(item.get("id") or "").strip(): item
        for item in results
        if str(item.get("id") or "").strip()
    }
    for candidate in batch:
        candidate_id = str(candidate.get("id") or "").strip()
        result = by_id.get(candidate_id)
        if result and result.get("probe_status") == "available":
            return result
        if candidate_id:
            mark_candidate_unavailable(candidate_id, "candidate_egress_failed")
    return None


def replenish_repair_country(country: str) -> dict[str, Any]:
    """没有热备时即时检测少量同国候选，不等待下一轮六小时维护。"""
    return refresh_country_nodes(
        country,
        target_size=None,
        max_probes=REPAIR_CANDIDATE_PROBE_LIMIT,
    )


def _repair_main_once_unlocked(failed_snapshot: dict[str, Any]) -> dict[str, Any]:
    """只提升热备；没有热备时等待后台恢复。"""
    # repair_required is a terminal state for manual assignment, but it is
    # explicitly allowed to be repaired by the background standby worker.
    # Re-checking the stricter foreground predicate here used to reject the
    # repair immediately after the runtime lease had already authorized it.
    if not main_assignment_coordinator.background_mutation_allowed():
        return {"ok": False, "error_code": "operation_busy"}
    failed_id = str(failed_snapshot.get("candidate_id") or "")
    country = str(failed_snapshot.get("country") or "").upper()
    # A delayed health-check/recovery callback must not roll a newer healthy
    # main connection back into waiting_standby.  Both the live process and
    # durable repair row are checked because promotion updates them in two
    # small, serialized steps.
    current_id = str(active_openvpn_node_id or "").strip()
    live_main = active_openvpn_running()
    current_repair = egress_repair_store.get("main")
    current_repair_id = str(current_repair.get("candidate_id") or "").strip()
    if (
        live_main
        and current_id
        and current_id != failed_id
        and bool(get_state().get("proxy_ok"))
    ) or (
        live_main
        and current_repair.get("status") == "healthy"
        and current_repair_id
        and current_repair_id != failed_id
    ):
        if active_openvpn_running() and current_id:
            egress_repair_store.mark_healthy("main", current_id)
        return {"ok": True, "stale_ignored": True, "candidate_id": current_id or current_repair_id}
    if egress_repair_store.get("main").get("status") == "manual_required":
        return {"ok": False, "error_code": "manual_repair_required"}
    if failed_id:
        mark_main_bad_node(failed_id)
    allow_healthy = (
        current_repair.get("status") == "healthy"
        and current_repair_id == failed_id
    )
    if allow_healthy:
        waiting_started = egress_repair_store.wait_for_standby(
            "main", failed_id, country, allow_healthy=True
        )
    else:
        waiting_started = egress_repair_store.wait_for_standby("main", failed_id, country)
    if not waiting_started and live_main:
        current = egress_repair_store.get("main")
        if (
            current.get("status") == "healthy"
            and str(current.get("candidate_id") or "").strip() != failed_id
        ):
            return {"ok": True, "stale_ignored": True,
                    "candidate_id": str(current.get("candidate_id") or active_openvpn_node_id or "")}
    if promote_dedicated_standby_to_main():
        return {"ok": True, "candidate_id": str(active_openvpn_node_id or ""), "standby_promoted": True}
    set_state(proxy_ok=False, proxy_ip="-", last_check_message="主连接等待专属备用；后台按策略重试")
    recovery_event("main", "waiting_standby")
    return {"ok": False, "error_code": "recovery_pending"}


def repair_main_once(failed_snapshot: dict[str, Any]) -> dict[str, Any]:
    """Serialize background promotion with manual main assignment mutations."""
    failed_id = str(failed_snapshot.get("candidate_id") or "")
    # Preserve queueing while another mutation owns the runtime lease, but
    # only for the exact candidate that is currently active.  Delayed
    # callbacks for older candidates must not overwrite a newer healthy row.
    if failed_id == str(active_openvpn_node_id or "") and main_mutation_allowed():
        current = egress_repair_store.get("main")
        wait_args = ("main", failed_id, str(failed_snapshot.get("country") or ""))
        if (
            current.get("status") == "healthy"
            and str(current.get("candidate_id") or "").strip() == failed_id
        ):
            egress_repair_store.wait_for_standby(*wait_args, allow_healthy=True)
        else:
            egress_repair_store.wait_for_standby(*wait_args)
    # 先记下已确认的故障，再领取操作锁。否则持锁扫描看不到接管请求，
    # 而恢复线程又一直拿不到锁，直到整池扫描结束才可能恢复。
    if not main_recovery_lock.acquire(blocking=False):
        return {"ok": False, "error_code": "recovery_pending"}
    try:
        if not _acquire_runtime_mutation(allow_main_repair=True):
            return {"ok": False, "error_code": "recovery_pending"}
        try:
            return _repair_main_once_unlocked(failed_snapshot)
        finally:
            _release_runtime_mutation()
    finally:
        main_recovery_lock.release()


def _recover_main_after_pool_exhaustion() -> None:
    """Wait for the current switch mutation to finish, then refill and reconnect."""
    try:
        # ``maintain_valid_nodes`` owns the runtime mutation lease itself.
        # Taking mutation_lock here first can deadlock with a concurrent manual
        # operation that already owns the main-recovery lease.  The worker is
        # started while ``auto_switch_node`` still holds that lease, so a single
        # non-blocking call would always lose the refill.  Retry briefly after
        # the owner releases it, then defer if an unrelated long-running
        # mutation is still active.
        result = "operation_busy"
        for _ in range(40):
            result = maintain_valid_nodes(force=False)
            if result != "operation_busy":
                break
            time.sleep(0.05)
        if result == "operation_busy":
            print("[自动切换后台补齐] 主连接事务仍在进行，本轮恢复已安全延后", flush=True)
    except Exception as e:
        print(f"[自动切换后台补齐] 获取并测试节点失败: {e}", flush=True)


@_mutation_guard(None)
def auto_switch_node(attempt: int = 0) -> None:
    if not main_mutation_allowed():
        return
    if egress_repair_store.get("main").get("status") in ("waiting_standby", "manual_required"):
        return
    if attempt >= 1:
        print("[自动切换] 本次故障已经尝试过一次，停止自动切换并等待人工处理。", flush=True)
        return
    if egress_repair_store.get("main").get("status") == "manual_required":
        print("[自动切换] 主连接已进入等待人工处理状态，本轮不再自动切换。", flush=True)
        return

    ui_cfg = load_ui_config()
    connection_enabled = ui_cfg.get("connection_enabled", True)
    if not connection_enabled:
        print("[自动切换] 连接已禁用，不进行自动切换。", flush=True)
        return

    routing_mode = ui_cfg.get("routing_mode", "auto")
    target_country = ui_cfg.get("force_country", "")

    if routing_mode == "fixed_ip":
        print("[自动切换] 当前处于固定 IP 模式，不进行自动连接或切换。", flush=True)
        return

    slot_candidate_ids = reserved_slot_candidate_ids()
    slot_candidate_ips = candidate_ip_identities(slot_candidate_ids)
    # Find the next best available node
    with lock:
        nodes = read_nodes()
        # 排除仍在冷却期内的坏节点（出口不通的假活节点），避免切回去后 Xray 又断流
        bad = main_bad_node_ids()
        candidates = [
            n for n in nodes
            if n.get("probe_status") == "available"
            and not n.get("active")
            and n.get("id") not in bad
            and n.get("id") not in slot_candidate_ids
            and candidate_ip_identity(n) not in slot_candidate_ips
        ]

        if routing_mode == "fixed_region" and target_country:
            candidates = [
                n for n in candidates
                if n.get("country") == target_country
                or vpn_utils.COUNTRY_TRANSLATIONS.get(n.get("country", ""), n.get("country", "")) == target_country
            ]
        if routing_mode == "favorites":
            fav_ids = set(ui_cfg.get("favorite_node_ids", []))
            fav_candidates = [n for n in candidates if n.get("id") in fav_ids]
            if fav_candidates:
                candidates = fav_candidates
            else:
                fav_fail_fallback = ui_cfg.get("fav_fail_fallback", True)
                if not fav_fail_fallback:
                    candidates = []

        # Apply routing_ip_type filter
        routing_ip_type = ui_cfg.get("routing_ip_type", "all")
        if routing_ip_type == "residential":
            candidates = [n for n in candidates if n.get("ip_type") in ("residential", "mobile")]
        elif routing_ip_type == "hosting":
            candidates = [n for n in candidates if n.get("ip_type") == "hosting"]

        # Apply ISP/运营商过滤：只切换到匹配运营商关键字的节点（逗号分隔，匹配 owner/as_name 子串）
        routing_isp = str(ui_cfg.get("routing_isp", "") or "").strip()
        if routing_isp:
            kws = [k.strip().lower() for k in routing_isp.split(",") if k.strip()]
            if kws:
                candidates = [
                    n for n in candidates
                    if any(kw in (str(n.get("owner", "")) + " " + str(n.get("as_name", "")) + " " + str(n.get("asn", ""))).lower() for kw in kws)
                ]

        candidates.sort(key=node_quality_key)

    if candidates:
        next_node = candidates[0]
        msg = f"当前连接已失效或代理连通性检测失败，正在自动切换至最佳备用节点: {next_node['id']}"
        print(f"[自动切换] {msg}", flush=True)
        log_to_json("INFO", "VPN", msg)
        try:
            connect_node(next_node["id"])
        except Exception as e:
            err_msg = f"切换到备用节点 {next_node['id']} 失败: {e}，本次不再自动尝试其他节点。"
            print(f"[自动切换] {err_msg}", flush=True)
            log_to_json("WARNING", "VPN", err_msg)
            return
    else:
        msg = "没有可用的备选节点，将自动断开并清理当前连接状态，同时在后台异步获取新节点..."
        if routing_mode == "fixed_region" and target_country:
            msg = f"没有可用的【{target_country}】备选节点，已断开连接，将在后台持续尝试获取新节点..."
        print(f"[自动切换] {msg}", flush=True)
        log_to_json("WARNING", "VPN", msg)
        stop_active_openvpn()
        with lock:
            nodes = read_nodes()
            for item in nodes:
                item["active"] = False
            write_json(NODES_FILE, sort_all_nodes(nodes))
        set_state(
            active_openvpn_node_id="",
            proxy_ok=False,
            proxy_ip="",
            proxy_latency_ms=0,
            proxy_error=msg,
            last_check_message=msg,
        )

        threading.Thread(target=_recover_main_after_pool_exhaustion, daemon=True).start()

@_mutation_guard(raise_busy=True)
def connect_node(node_id: str) -> str:
    global active_openvpn_process, active_openvpn_node_id, is_connecting
    global active_openvpn_identity
    global active_openvpn_device, active_openvpn_table, active_openvpn_config_path
    if not main_mutation_allowed() and not bool(getattr(main_assignment_thread, "authorized", False)):
        raise RuntimeError("主连接事务正在进行，请稍后再试")
    node_id = str(node_id or "").strip()
    if not node_id:
        raise ValueError("Node id is required")
    reserved_ids = reserved_slot_candidate_ids()
    if node_id in reserved_ids:
        raise RuntimeError("该候选已被普通槽位占用")
    requested_node = next(
        (item for item in read_nodes() if str(item.get("id") or "").strip() == node_id),
        None,
    )
    if requested_node is not None and candidate_conflicts_with_ids(requested_node, reserved_ids):
        raise RuntimeError("该候选的实际出口 IP 已被其他出口占用")
    stopped_existing = False
    with lock:
        if is_connecting:
            print("[连接] 正在建立其他连接中，跳过此请求", flush=True)
            raise RuntimeError("当前已有连接或节点检测任务正在运行，请稍后再试")
        is_connecting = True
        main_connection_in_progress.set()
        set_state(is_connecting=True, active_node_latency="正在连接", last_check_message=f"正在初始化连接配置: {node_id}")

    try:
        log_to_json("INFO", "VPN", f"开始连接节点: {node_id}")

        nodes = read_nodes()
        node = next((item for item in nodes if item.get("id") == node_id), None)
        if not node:
            raise ValueError(f"Node not found: {node_id}")

        ui_cfg = load_ui_config()
        ui_cfg["connection_enabled"] = True
        if ui_cfg.get("routing_mode") == "fixed_ip":
            ui_cfg["fixed_node_id"] = node_id
        with lock:
            _write_ui_config_atomic(ui_cfg)

        set_state(active_node_latency="清理连接", last_check_message="正在关闭与清理旧的 VPN 连接及网卡...")
        stop_active_openvpn()
        stopped_existing = True

        set_state(active_node_latency="写入配置", last_check_message="正在写入 OpenVPN 节点配置文件...")
        config_path = Path(node["config_file"])
        try:
            CONFIG_DIR.mkdir(exist_ok=True, parents=True)
            config_path.write_text(node.get("config_text") or "", encoding="utf-8")
        except Exception as e:
            raise RuntimeError(f"Failed to write configuration: {e}")

        set_state(active_node_latency="启动核心", last_check_message="正在启动 OpenVPN Core 核心服务并建立连接...")
        ok, message, process = run_openvpn_until_ready(str(node["config_file"]), keep_alive=True, route_nopull=True)
        if not ok or process is None:
            try:
                if config_path.exists():
                    config_path.unlink()
            except Exception:
                pass
            failure_code = _candidate_dial_failure_code(message)
            if failure_code:
                mark_candidate_unavailable(node_id, failure_code)
            persisted_nodes = read_nodes()
            for item in persisted_nodes:
                item["active"] = False
            write_json(NODES_FILE, persisted_nodes)
            log_to_json("ERROR", "VPN", f"连接节点 {node_id} 失败: {message}")
            print(f"[连接核心失败] 无法与 VPN 节点 {node_id} 建立隧道连接！详情: {message}", flush=True)
            failure_message = f"连接失败: {message}"
            set_state(
                active_openvpn_node_id="",
                is_connecting=False,
                active_node_latency="无活动连接",
                proxy_ok=False,
                proxy_ip="",
                proxy_latency_ms=0,
                proxy_error=failure_message,
                last_check_message=failure_message,
            )
            with lock:
                active_openvpn_node_id = ""
            if failure_code:
                raise CandidateUnavailableError(failure_code, persisted=True)
            raise RuntimeError("openvpn_start_failed")

        with lock:
            active_openvpn_process = process
            active_openvpn_node_id = node_id
            active_openvpn_identity = {key: node.get(key, "") for key in ("id", "country_short", "country", "ip_type")}
            active_openvpn_device = "tun0"
            active_openvpn_table = 100
            active_openvpn_config_path = str(config_path)

        set_state(active_node_latency="配置路由", last_check_message="正在配置策略路由规则与流量转发...")
        if not setup_policy_routing(current_main_device(), current_main_table()):
            stop_process(process)
            with lock:
                active_openvpn_process = None
                active_openvpn_node_id = ""
                active_openvpn_device = "tun0"
                active_openvpn_table = 100
                active_openvpn_config_path = ""
            raise RuntimeError("policy_routing_failed")

        global last_active_ping_time, last_active_latency
        last_active_ping_time = time.time()
        last_active_latency = 0

        set_state(active_node_latency="测试延迟", last_check_message="正在直连测试代理出口延迟与可用性...")
        try:
            ip = node.get("ip") or node.get("remote_host")
            port = parse_int(node.get("remote_port"))
            fallback = parse_int(node.get("ping"))
            latency = vpn_utils.ping_latency_ms(ip, port, fallback)
            if latency > 0:
                last_active_latency = latency
        except Exception:
            pass

        for item in nodes:
            item["active"] = item.get("id") == node_id
            if item["active"]:
                _ph = f"[{LOCAL_PROXY_HOST}]" if ":" in LOCAL_PROXY_HOST else LOCAL_PROXY_HOST
                item["probe_message"] = f"Active node. HTTP proxy: http://{_ph}:{LOCAL_PROXY_PORT}"
        write_json(NODES_FILE, sort_all_nodes(nodes))

        set_state(last_check_message="正在测试本地代理出站联通性与出口 IP...")
        res = check_proxy_health()
        if res["ok"]:
            set_state(
                proxy_ok=True,
                proxy_ip=res["ip"],
                proxy_latency_ms=res["latency_ms"],
                proxy_error=""
            )
            # 出口已验证可转发：强制断开主代理上的旧下游连接(3x-ui/Xray)，让其立即重连到新隧道。
            # 首次连接时登记表为空，此调用为无害空操作；切换场景下这是根治“需重启 Xray”的关键。
            reset_main_proxy_connections()
            if not bool(getattr(main_assignment_thread, "automatic_repair", False)):
                egress_repair_store.mark_healthy("main", node_id)
        else:
            set_state(
                proxy_ok=False,
                proxy_ip="-",
                proxy_latency_ms=0,
                proxy_error=res.get("error", "未知错误")
            )

        latency_str = f"{last_active_latency} ms" if last_active_latency > 0 else "检测超时"
        set_state(active_openvpn_node_id=node_id, is_connecting=False, last_check_message=f"Connected {node_id}", active_node_latency=latency_str)
        log_to_json("INFO", "VPN", f"节点 {node_id} 连接成功，出口网卡 tun0 已启用")
        return f"Connected {node_id}"
    except Exception as exc:
        if stopped_existing or (active_openvpn_node_id == node_id and not active_openvpn_running()):
            clear_active_connection_state(f"连接失败: {exc}")
        else:
            # Rejected input before stopping a healthy tunnel must not erase
            # that tunnel's last verified egress. With no live tunnel, stale
            # proxy metadata is cleared at the same failure boundary.
            failure_state = {"is_connecting": False, "last_check_message": f"连接失败: {exc}"}
            if not active_openvpn_running():
                failure_state.update(proxy_ok=False, proxy_ip="", proxy_latency_ms=0,
                                     proxy_error=f"连接失败: {exc}")
            set_state(**failure_state)
        raise
    finally:
        with lock:
            is_connecting = False
            main_connection_in_progress.clear()

@_mutation_guard({"ok": False, "error_code": "operation_busy"})
def disconnect_main_connection() -> dict[str, Any]:
    global last_active_ping_time, last_active_latency
    ui_cfg = load_ui_config()
    ui_cfg["connection_enabled"] = False
    _write_ui_config_atomic(ui_cfg)
    stop_active_openvpn()
    with lock:
        nodes = read_nodes()
        for item in nodes:
            item["active"] = False
        write_json(NODES_FILE, sort_all_nodes(nodes))
    last_active_ping_time = 0.0
    last_active_latency = 0
    set_state(
        active_openvpn_node_id="",
        last_check_message="手动断开连接",
        active_node_latency="无活动连接",
    )
    return {"ok": True}

def pool_maintenance_should_yield() -> bool:
    if main_assignment_requested.is_set() or country_refresh_requested.is_set():
        return True
    if egress_repair_store.get("main").get("status") != "waiting_standby":
        return False
    # Once a standby is ready, stop at the current probe boundary so the
    # promotion can acquire the mutation lease. While it is still dialing,
    # the standby worker does not need the pool lease and may proceed.
    return any(
        config["target"] == "main"
        and egress_repair_store.get(f"standby:{config['index']}").get("status") == "healthy"
        for config in dedicated_standby_config_snapshot()
    )


@_mutation_guard("operation_busy")
def maintain_valid_nodes(
    force: bool = False,
    revalidate_existing: bool = True,
) -> str:
    global active_openvpn_process, active_openvpn_node_id, is_connecting
    if not main_mutation_allowed():
        return "operation_busy"
    ensure_dirs()
    refresh_capacity_limits()
    if not maintenance_lock.acquire(blocking=False):
        msg = "节点维护任务正在运行，请稍后再试"
        set_state(last_check_message=msg)
        return msg
    # Candidate-pool maintenance is background work. Keep a live main
    # connection out of the UI's "processing" state; only a real recovery
    # dial should set this flag.
    is_connecting = main_connection_enabled() and not active_openvpn_running()
    maintenance_scan_active.set()
    with country_refresh_lock:
        all_refresh_started_at = (
            float(country_refresh_state.get("startedAt") or 0)
            if country_refresh_state.get("state") == "running"
            and country_refresh_state.get("country") == "ALL"
            else 0.0
        )
    cached_recovery_attempted = False
    try:
        if force:
            with lock:
                stop_active_openvpn()
        elif not active_openvpn_running():
            ui_cfg = load_ui_config()
            routing_mode = ui_cfg.get("routing_mode", "auto")
            connection_enabled = ui_cfg.get("connection_enabled", True)
            if connection_enabled:
                if routing_mode == "fixed_ip":
                    target_id = active_openvpn_node_id or ui_cfg.get("fixed_node_id", "")
                    if target_id:
                        nodes = read_nodes()
                        if any(n.get("id") == target_id for n in nodes):
                            print(f"[维护线程] 检测到固定 IP 模式下 OpenVPN 未运行，正在重新拉起同一节点: {target_id}", flush=True)
                            is_connecting = False
                            try:
                                connect_node(target_id)
                            except Exception as e:
                                print(f"[维护线程] 重新拉起固定节点 {target_id} 失败: {e}", flush=True)
                            is_connecting = True
                else:
                    has_active_id = False
                    failed_snapshot: dict[str, Any] = {}
                    with lock:
                        if active_openvpn_node_id:
                            has_active_id = True
                            active_node = next(
                                (node for node in read_nodes()
                                 if str(node.get("id") or "") == str(active_openvpn_node_id)),
                                {},
                            )
                            failed_snapshot = {
                                "candidate_id": str(active_openvpn_node_id),
                                "country": str(
                                    active_node.get("country_short")
                                    or active_node.get("country")
                                    or ""
                                ).upper(),
                            }
                    has_cached_candidate = any(
                        node.get("probe_status") == "available"
                        for node in read_nodes()
                    )
                    if has_active_id or has_cached_candidate:
                        cached_recovery_attempted = True
                        reason = (
                            "当前 OpenVPN 进程已意外退出"
                            if has_active_id
                            else "服务启动后存在缓存有效节点"
                        )
                        print(f"[维护线程] 检测到{reason}，准备先恢复主连接", flush=True)
                        is_connecting = False
                        main_standby_configured = any(
                            str(config.get("target") or "") == "main"
                            for config in dedicated_standby_config_snapshot()
                        )
                        if main_standby_configured:
                            # A configured main standby is the authoritative
                            # recovery path. Never bypass it with a cold
                            # candidate switch while tun0 is settling.
                            recovery = (
                                repair_main_once(failed_snapshot)
                                if has_active_id
                                else _restore_main_from_dedicated_standby()
                            )
                            if isinstance(recovery, dict):
                                recovery_label = recovery.get("error_code") or ("ok" if recovery.get("ok") else "unknown")
                            else:
                                recovery_label = "ok" if recovery else "recovery_pending"
                            print(f"[maintenance] main standby recovery: {recovery_label}", flush=True)
                        elif has_active_id or has_cached_candidate:
                            auto_switch_node()
                        is_connecting = not active_openvpn_running()

        existing_nodes = read_nodes()
        try:
            if all_refresh_started_at:
                _set_country_refresh(phase="fetching")
            set_state(is_connecting=True, last_check_message="正在拉取最新的免费 VPN 节点列表...")
            # 目录读取不拨号；避免旧 100 条扫描上限妨碍 200 条候选池。
            candidates = fetch_candidates(scan_limit=max(MAX_FETCH_ROWS, TARGET_VALID_POOL_SIZE * 2))
        except Exception as exc:
            vpn_utils.check_and_fix_dns()
            diag_msg = str(exc)
            if not any(token in diag_msg for token in ["[ERR_", "错误代码"]):
                err_code, raw_diag = vpn_utils.diagnose_api_failure(API_URL)
                diag_msg = f"[错误代码 {err_code}] 获取节点失败: {exc} | 诊断结果: {raw_diag}"
            set_state(last_fetch_at=time.time(), last_fetch_status="error", last_fetch_message=diag_msg)
            # API 暂时不可达时仍要保证主连接自愈。之前的启动阶段会尝试一次
            # auto_switch_node，但它可能因为候选节点当时尚未写回或连接竞态而
            # 失败；随后这里直接返回，导致 active_openvpn_node_id 被清空后主
            # 连接永久停在离线状态，直到下一次 API 成功。使用本地缓存的
            # probe_status=available 节点再做一次幂等恢复，不依赖官方 API。
            ui_cfg = load_ui_config()
            if (
                ui_cfg.get("connection_enabled", True)
                and ui_cfg.get("routing_mode", "auto") != "fixed_ip"
                and not active_openvpn_running()
                and not cached_recovery_attempted
            ):
                is_connecting = False
                try:
                    auto_switch_node()
                except Exception as recover_exc:
                    print(f"[维护线程] API 失败后的缓存主连接恢复失败: {recover_exc}", flush=True)
                finally:
                    is_connecting = True
            if all_refresh_started_at:
                _replace_country_refresh(
                    state="failed", country="ALL", phase="",
                    startedAt=all_refresh_started_at, finishedAt=time.time(),
                    resultCode="upstream_unavailable", errorCode="upstream_unavailable",
                )
            return f"获取节点失败，保留现有有效节点 {len(existing_nodes)} 个"

        official_candidates = candidates
        msg = (
            f"开始维护有效节点池：现有可见节点 {len(existing_nodes)} 个，"
            f"本轮官方候选 {len(official_candidates)} 个，目标 {TARGET_VALID_POOL_SIZE} 个"
        )
        print(f"[周期检测] {msg}", flush=True)
        log_to_json("INFO", "Main", msg)

        if all_refresh_started_at:
            catalog = country_catalog_snapshot()
            official_count = sum(max(0, parse_int(item.get("candidateCount"))) for item in catalog)
            _set_country_refresh(
                phase="probing", catalogCount=official_count,
                officialCount=official_count, countryCandidateCount=len(official_candidates),
            )
        set_state(is_connecting=True, last_check_message="正在分批复验并补充有效节点...")
        def probe_pool_batch(batch: list[dict[str, Any]]) -> list[dict[str, Any]]:
            results: list[dict[str, Any]] = []
            for start in range(0, len(batch), max(1, OPENVPN_TEST_CONCURRENCY)):
                if pool_maintenance_should_yield():
                    break
                results.extend(probe_nodes(batch[start:start + max(1, OPENVPN_TEST_CONCURRENCY)]))
            return results

        if revalidate_existing:
            known = sorted(
                (n for n in existing_nodes if n.get("probe_status") == "available"),
                key=lambda n: float(n.get("probed_at") or 0),
            )
            # 最近通过的缓存不重复拨号；旧记录优先，失败有冷却。
            fresh_ids = {n["id"] for n in known if time.time() - float(n.get("probed_at") or 0) < CHECK_INTERVAL_SECONDS}
            seen = set()
            merged_candidates = []
            for node in [*known, *official_candidates]:
                node_id = str(node.get("id") or "").strip()
                if node_id and node_id not in seen:
                    seen.add(node_id)
                    merged_candidates.append(node)
            candidates = merged_candidates
        else:
            fresh_ids = set()

        prefer_res = _prefer_residential_refresh()
        maintenance_probe_active.set()
        merged, blacklist, pool_stats = replenish_valid_pool(
            existing_nodes,
            candidates,
            load_blacklist(),
            probe_pool_batch,
            revalidate_existing=revalidate_existing,
            stop_requested=pool_maintenance_should_yield,
            bounded=True,
            fresh_ids=fresh_ids,
            prefer_residential=prefer_res,
        )
        maintenance_probe_active.clear()
        if pool_stats["stop_reason"] == "assignment_priority":
            message = "节点池维护已在探测批次边界让位于主出口替换或热备用接替；现有节点池未改动"
            set_state(is_connecting=False, last_check_message=message)
            log_to_json("INFO", "Main", message)
            if all_refresh_started_at:
                _replace_country_refresh(state="failed", country="ALL", phase="",
                    startedAt=all_refresh_started_at, finishedAt=time.time(),
                    resultCode="operation_busy", errorCode="operation_busy")
            return message
        metadata = load_pool_metadata()
        next_round = int(metadata.get("maintenanceRound") or 0) + 1
        manual_ids = set()
        if int(metadata.get("manualProtectionExpiresRound") or 0) >= next_round:
            manual_ids = {
                str(node_id or "").strip()
                for node_id in metadata.get("manualProtectedIds", [])
                if str(node_id or "").strip()
            }
        protected_ids = node_pool.protected_node_ids(
            active_openvpn_node_id, list(reserved_slot_candidate_ids())
        )
        protected_ids.update(main_assignment_coordinator.reserved_candidate_ids())
        if all_refresh_started_at:
            _set_country_refresh(phase="merging", testedCount=pool_stats["tested"])
        refreshed = {str(item.get("id") or ""): item for item in merged}
        eligible_existing_nodes = [
            refreshed.get(str(item.get("id") or ""), item)
            for item in existing_nodes
            if str(item.get("id") or "").strip() not in blacklist
            or str(item.get("id") or "").strip() in protected_ids
        ]
        favorite_available_ids = {
            str(item.get("id") or "").strip()
            for item in [*eligible_existing_nodes, *merged]
            if item.get("probe_status") == "available" and favorite_store.is_favorite(item)
        }
        merged = node_pool.rebalance_valid_pool(
            eligible_existing_nodes,
            merged,
            protected_ids,
            manual_ids | favorite_available_ids,
            limit=TARGET_VALID_POOL_SIZE,
            prefer_residential=prefer_res,
        )
        favorite_store.touch_seen_nodes(merged)
        merged = sort_all_nodes(merged)
        for node in merged:
            config_file = str(node.get("config_file") or "")
            config_text = str(node.get("config_text") or "")
            if not config_file or not config_text:
                continue
            config_path = Path(config_file)
            if not config_path.exists():
                try:
                    config_path.write_text(config_text, encoding="utf-8")
                except OSError as exc:
                    print(f"[节点池] 保存节点配置 {node.get('id')} 失败: {exc}", flush=True)
        write_json(BLACKLIST_FILE, blacklist)
        write_json(NODES_FILE, merged)
        metadata["maintenanceRound"] = next_round
        if int(metadata.get("manualProtectionExpiresRound") or 0) <= next_round:
            metadata["manualProtectedIds"] = []
            metadata["manualProtectionExpiresRound"] = 0
        store_pool_metadata(metadata)
        is_connecting = False

        with lock:
            available_nodes = [n["id"] for n in merged if n.get("probe_status") == "available"]
            active_node = next((n["id"] for n in merged if n.get("active")), "无")

            status_report = (
                f"周期节点检测完成。官方候选 {len(official_candidates)} 个，本轮测试 "
                f"{pool_stats['tested']} 个，当前【有效节点池】{len(available_nodes)} 个；"
                f"停止原因: {pool_stats['stop_reason']}；"
                f"当前【正在正常运行的活动连接节点】为: {active_node}。"
            )
            print(f"[周期检测] {status_report}", flush=True)
            log_to_json("INFO", "Main", status_report)

            if active_node != "无" and not active_openvpn_running():
                warn_msg = f"[诊断警告] 活动节点 {active_node} 被标记为活动状态，但 OpenVPN 进程实际并未正常运行！"
                print(warn_msg, flush=True)
                log_to_json("WARNING", "Main", warn_msg)

            if not active_openvpn_running():
                ui_cfg = load_ui_config()
                connection_enabled = ui_cfg.get("connection_enabled", True)
                if connection_enabled:
                    routing_mode = ui_cfg.get("routing_mode", "auto")
                    target_country = ui_cfg.get("force_country", "")

                    if routing_mode != "fixed_ip":
                        available_candidates = [n for n in merged if n.get("probe_status") == "available"]
                        if routing_mode == "fixed_region" and target_country:
                            available_candidates = [
                                n for n in available_candidates
                                if n.get("country") == target_country
                                or vpn_utils.COUNTRY_TRANSLATIONS.get(n.get("country", ""), n.get("country", "")) == target_country
                            ]
                        elif routing_mode == "favorites":
                            fav_ids = set(ui_cfg.get("favorite_node_ids", []))
                            fav_candidates = [n for n in available_candidates if n.get("id") in fav_ids]
                            if fav_candidates:
                                available_candidates = fav_candidates
                            else:
                                fav_fail_fallback = ui_cfg.get("fav_fail_fallback", True)
                                if not fav_fail_fallback:
                                    available_candidates = []

                        # Apply routing_ip_type filter for auto-connect
                        routing_ip_type = ui_cfg.get("routing_ip_type", "all")
                        if routing_ip_type == "residential":
                            available_candidates = [n for n in available_candidates if n.get("ip_type") in ("residential", "mobile")]
                        elif routing_ip_type == "hosting":
                            available_candidates = [n for n in available_candidates if n.get("ip_type") == "hosting"]

                        if available_candidates:
                            auto_switch_node()

        valid_nodes_count = len([n for n in merged if n.get("probe_status") == "available"])
        message = (
            f"Fetched {len(official_candidates)} candidates. Tested {pool_stats['tested']} nodes. "
            f"Valid pool: {valid_nodes_count}. Stop: {pool_stats['stop_reason']}."
        )
        set_state(
            last_check_at=time.time(),
            last_check_message=message,
            active_openvpn_node_id=active_openvpn_node_id,
            valid_nodes=valid_nodes_count,
        )
        if all_refresh_started_at:
            retained_count = sum(
                1 for item in existing_nodes
                if str(item.get("id") or "").strip() in protected_ids
            )
            completed = {
                "state": "completed",
                "country": "ALL",
                "phase": "",
                "resultCode": "success" if valid_nodes_count > 0 else "no_usable_nodes",
                "catalogCount": official_count,
                "officialCount": official_count,
                "countryCandidateCount": len(official_candidates),
                "testedCount": pool_stats["tested"],
                "usableCount": valid_nodes_count,
                "retainedCount": retained_count,
                "validCount": valid_nodes_count,
                "preservedCount": retained_count,
                "stopReason": pool_stats["stop_reason"],
                "cacheTotal": len(merged),
                "countryValidCount": valid_nodes_count,
                "targetValidNodeCount": TARGET_VALID_POOL_SIZE,
                "maxValidNodeCount": MAX_VALID_POOL_SIZE,
                "startedAt": all_refresh_started_at,
                "finishedAt": time.time(),
                "errorCode": "",
            }
            metadata["lastRefresh"] = dict(completed)
            store_pool_metadata(metadata)
            _replace_country_refresh(**completed)
        return message
    except Exception as e:
        raise e
    finally:
        is_connecting = False
        maintenance_lock.release()
        maintenance_probe_active.clear()
        maintenance_scan_active.clear()
        if "pool_stats" in locals() and pool_stats["stop_reason"] in {
            "batch_budget", "resource_pressure", "assignment_priority"
        }:
            # 手动全量刷新和后台维护共用续检信号，唤醒六小时休眠。
            pool_resume_requested.set()


def schedule_valid_pool_replenishment(
    reason: str = "",
    revalidate_existing: bool = False,
) -> bool:
    """维护锁空闲时启动后台有效池补充。"""
    if maintenance_lock.locked():
        return False

    def worker() -> None:
        try:
            if reason:
                log_to_json("INFO", "Main", f"节点失效后触发补池：{reason}")
            maintain_valid_nodes(
                force=False,
                revalidate_existing=revalidate_existing,
            )
        except Exception as exc:
            log_to_json("ERROR", "Main", f"后台补池失败：{exc}")

    threading.Thread(
        target=worker,
        name="valid-pool-replenishment",
        daemon=True,
    ).start()
    return True


# ============================================================================
# 多出口（住宅 IP 槽位）供给器
# 每个槽位 = 独立 OpenVPN 隧道(tunN) + 独立策略路由表 + 独立本地 SOCKS5/HTTP 代理端口。
# 各槽位连接不同的住宅节点彼此隔离；节点掉线时自动漂移补齐。可在 Web UI 运行时调整槽位数量。
# ============================================================================
exit_slots_lock = threading.RLock()
exit_slots_supervise_lock = threading.Lock()
slot_operation_locks_lock = threading.Lock()
slot_operation_locks: dict[int, threading.RLock] = {}
exit_slots: dict[int, dict[str, Any]] = {}
exit_slot_proxy_stops: dict[int, threading.Event] = {}
exit_slot_proxy_registries: dict[int, proxy_server.ConnRegistry] = {}
exit_slot_proxy_devices: dict[int, str] = {}
slot_bad_nodes: dict[str, float] = {}          # node_id -> 冷却到期时间(出口不通的坏节点，暂时排除)
slot_egress_fail_counts: dict[int, int] = {}   # slot_index -> 连续出口失败次数
slot_reconnect_hints: dict[int, str] = {}      # 进程重启后优先恢复上次槽位节点；每槽仅消费一次
dedicated_standbys: dict[int, dict[str, Any]] = {}
dedicated_standby_lock = threading.RLock()
dedicated_standby_resources: dict[int, dict[str, Any]] = {}
dedicated_standby_operation_locks = [threading.RLock() for _ in range(DEDICATED_STANDBY_COUNT)]
dedicated_standby_proxy_stops: dict[int, threading.Event] = {}
dedicated_standby_proxy_registries: dict[int, proxy_server.ConnRegistry] = {}
dedicated_standby_fail_counts: dict[int, int] = {}
last_exit_slots_heartbeat = 0.0
last_slot_egress_heartbeat = 0.0
last_dedicated_standby_heartbeat = 0.0


def standby_target_indices() -> list[int]:
    """Stable standby IDs: 0 is main (when enabled), slot N is N+1."""
    prefix = [0] if main_connection_enabled() else []
    return prefix + [slot + 1 for slot in get_active_slots() if slot < MAX_EXIT_SLOTS]


def standby_operation_lock(index: int) -> threading.RLock:
    # Preserve the old list for callers that import it, while allowing the
    # active target set to grow beyond the historical two entries.
    with dedicated_standby_lock:
        while len(dedicated_standby_operation_locks) <= index:
            dedicated_standby_operation_locks.append(threading.RLock())
        return dedicated_standby_operation_locks[index]


def slot_operation_lock(i: int) -> threading.RLock:
    with slot_operation_locks_lock:
        return slot_operation_locks.setdefault(int(i), threading.RLock())

def load_slot_reconnect_hints() -> dict[int, str]:
    try:
        document = json.loads(SLOTS_FILE.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, json.JSONDecodeError):
        return {}
    rows = document.get("slots", []) if isinstance(document, dict) else []
    hints: dict[int, str] = {}
    for row in rows:
        if not isinstance(row, dict):
            continue
        slot = parse_int(row.get("slot"))
        node_id = str(row.get("node_id") or "").strip()
        if 0 <= slot < MAX_EXIT_SLOTS and node_id and len(node_id) <= 256:
            hints[slot] = node_id
    return hints

def kill_slot_openvpn_processes() -> None:
    """清理上一轮遗留的槽位 OpenVPN 孤儿进程（带 AIMILI_SLOT 标记）。

    仅在启动时调用：管理进程重启后，旧槽位隧道会继续占用 tunN 设备，
    新供给器无法在同一设备上重新拨号，必须先回收。
    """
    if not sys.platform.startswith("linux"):
        return
    try:
        proc_root = Path("/proc")
        if not proc_root.exists():
            return
        killed: list[int] = []
        protected_pids: set[int] = set()
        with dedicated_standby_lock:
            for runtime in dedicated_standbys.values():
                proc = runtime.get("process")
                rpid = getattr(proc, "pid", None)
                if isinstance(rpid, int) and rpid > 0 and proc is not None and proc.poll() is None:
                    protected_pids.add(rpid)
        with exit_slots_lock:
            for slot_rt in exit_slots.values():
                proc = slot_rt.get("process")
                rpid = getattr(proc, "pid", None)
                if isinstance(rpid, int) and rpid > 0 and proc is not None and proc.poll() is None:
                    protected_pids.add(rpid)
        for proc_dir in proc_root.iterdir():
            if not proc_dir.name.isdigit():
                continue
            pid = int(proc_dir.name)
            if pid == os.getpid() or pid in protected_pids:
                continue
            try:
                raw = (proc_dir / "cmdline").read_bytes()
            except OSError:
                continue
            if not raw:
                continue
            cmdline = " ".join(part.decode("utf-8", errors="replace") for part in raw.split(b"\0") if part)
            if "openvpn" not in cmdline.lower() or (
                SLOT_PROCESS_MARKER not in cmdline and STANDBY_PROCESS_MARKER not in cmdline
            ):
                continue
            try:
                os.kill(pid, signal.SIGTERM)
                killed.append(pid)
            except (ProcessLookupError, PermissionError):
                pass
        if killed:
            time.sleep(0.5)
            for pid in killed:
                try:
                    os.kill(pid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError, OSError):
                    pass
            print(f"[多出口] 启动清理遗留槽位隧道进程: {killed}", flush=True)
        # 同步清理可能残留的槽位策略路由表
        for i in range(MAX_EXIT_SLOTS):
            cleanup_policy_routing(SLOT_TABLE_BASE + i)
        for index in range(DEDICATED_STANDBY_MAX):
            cleanup_policy_routing(standby_table(index))
    except Exception as e:
        print(f"[多出口] 清理遗留槽位进程失败: {e}", flush=True)


def kill_unregistered_slot_openvpn_processes(
    slot: int,
    proc_root: Path = Path("/proc"),
    net_root: Path = Path("/sys/class/net"),
) -> None:
    """Reap orphaned or registered-but-detached slot OpenVPN processes.

    A process can remain alive after its TUN device has disappeared.  Keeping
    that PID in the runtime map makes the supervisor believe the slot is
    healthy, while proxy requests fail with ERR_ROUTE_DEV_NOT_FOUND.  A
    registered process is safe to reap here only when its exact device is
    absent; successful processes are left untouched.
    """
    if not sys.platform.startswith("linux") or not proc_root.exists():
        return
    registered_pids: set[int] = set()
    with exit_slots_lock:
        for slot_rt in exit_slots.values():
            proc = slot_rt.get("process")
            rpid = getattr(proc, "pid", None)
            if isinstance(rpid, int) and rpid > 0:
                registered_pids.add(rpid)
    # 互换（Swap）后的原槽位进程会保留 AIMILI_SLOT 标记并转入 dedicated_standbys，
    # 必须纳入受保护 PID 集合，避免槽位巡检将其误判为孤儿进程而杀掉。
    with dedicated_standby_lock:
        for runtime in dedicated_standbys.values():
            proc = runtime.get("process")
            rpid = getattr(proc, "pid", None)
            if isinstance(rpid, int) and rpid > 0:
                registered_pids.add(rpid)
    with lock:
        active_proc = active_openvpn_process
        active_pid = getattr(active_proc, "pid", None)
        if isinstance(active_pid, int) and active_pid > 0 and active_proc is not None and active_proc.poll() is None:
            registered_pids.add(active_pid)
    marker = ["--setenv", SLOT_PROCESS_MARKER, str(slot)]
    killed: list[int] = []
    for proc_dir in proc_root.iterdir():
        if not proc_dir.name.isdigit():
            continue
        pid = int(proc_dir.name)
        if pid == os.getpid():
            continue
        try:
            raw = (proc_dir / "cmdline").read_bytes()
        except OSError:
            continue
        args = [part.decode("utf-8", errors="replace") for part in raw.split(b"\0") if part]
        if not args or "openvpn" not in Path(args[0]).name.lower():
            continue
        if not any(args[index:index + 3] == marker for index in range(len(args) - 2)):
            continue
        try:
            device = args[args.index("--dev") + 1]
        except (ValueError, IndexError):
            device = ""
        registered_detached = (
            pid in registered_pids
            and bool(device)
            and net_root.exists()
            and not (net_root / device).exists()
        )
        if pid in registered_pids and not registered_detached:
            continue
        try:
            os.kill(pid, signal.SIGTERM)
            killed.append(pid)
        except (ProcessLookupError, PermissionError):
            pass
    if killed:
        time.sleep(0.5)
        for pid in killed:
            try:
                os.kill(pid, getattr(signal, "SIGKILL", signal.SIGTERM))
            except (ProcessLookupError, PermissionError, OSError):
                pass


def slot_device(i: int) -> str:
    return f"tun{SLOT_DEV_BASE + i}"

def slot_table(i: int) -> int:
    return SLOT_TABLE_BASE + i

def slot_port(i: int) -> int:
    return SLOT_PORT_BASE + i

def slot_config_path(i: int) -> Path:
    return CONFIG_DIR / f".slot_{i}.ovpn"


def runtime_slot_device(i: int) -> str:
    with exit_slots_lock:
        return str(exit_slots.get(i, {}).get("device") or slot_device(i))


def runtime_slot_table(i: int) -> int:
    with exit_slots_lock:
        return parse_int(exit_slots.get(i, {}).get("table")) or slot_table(i)


def standby_device(index: int) -> str:
    with dedicated_standby_lock:
        override = str(dedicated_standby_resources.get(index, {}).get("device") or "")
    return override or f"tun{STANDBY_DEV_BASE + index}"


def standby_table(index: int) -> int:
    with dedicated_standby_lock:
        override = parse_int(dedicated_standby_resources.get(index, {}).get("table"))
    return override or STANDBY_TABLE_BASE + index


def standby_port(index: int) -> int:
    return STANDBY_PORT_BASE + index


def standby_config_path(index: int) -> Path:
    return CONFIG_DIR / f".standby_{index}.ovpn"


def _active_tunnel_devices() -> set[str]:
    """Return TUN devices currently owned by live active tunnels."""
    devices: set[str] = set()
    with lock:
        if active_openvpn_process is not None and active_openvpn_process.poll() is None:
            devices.add(str(active_openvpn_device or "tun0"))
    with exit_slots_lock:
        for slot in exit_slots.values():
            process = slot.get("process")
            if process is not None and process.poll() is None:
                device = str(slot.get("device") or "")
                if device:
                    devices.add(device)
    # A promoted standby keeps its original AIMILI_STANDBY marker and is
    # represented in exit_slots; the remaining standbys are still in this map.
    # Include both sets so a replacement never selects another live standby's
    # device while calculating a free resource.
    with dedicated_standby_lock:
        for runtime in dedicated_standbys.values():
            process = runtime.get("process")
            if process is not None and process.poll() is None:
                device = str(runtime.get("device") or "")
                if device:
                    devices.add(device)
    return devices


def _prepare_standby_resource(index: int) -> tuple[str, int]:
    """Choose a standby device/table that cannot collide with active exits."""
    active_devices = _active_tunnel_devices()
    active_tables: set[int] = set()
    with lock:
        if active_openvpn_process is not None and active_openvpn_process.poll() is None:
            active_tables.add(int(active_openvpn_table or 100))
    with exit_slots_lock:
        for slot in exit_slots.values():
            process = slot.get("process")
            if process is not None and process.poll() is None:
                table = parse_int(slot.get("table"))
                if table:
                    active_tables.add(table)
    with dedicated_standby_lock:
        for runtime in dedicated_standbys.values():
            process = runtime.get("process")
            if process is not None and process.poll() is None:
                table = parse_int(runtime.get("table"))
                if table:
                    active_tables.add(table)
    with dedicated_standby_lock:
        resources = dedicated_standby_resources.setdefault(index, {})
        device = str(resources.get("device") or f"tun{STANDBY_DEV_BASE + index}")
        table = parse_int(resources.get("table")) or STANDBY_TABLE_BASE + index
        if device in active_devices:
            for offset in range(MAX_EXIT_SLOTS + DEDICATED_STANDBY_MAX + 8):
                candidate = f"tun{STANDBY_DEV_BASE + offset}"
                if candidate not in active_devices:
                    device = candidate
                    break
        if table in active_tables:
            for offset in range(MAX_EXIT_SLOTS + DEDICATED_STANDBY_MAX + 8):
                candidate = STANDBY_TABLE_BASE + offset
                if candidate not in active_tables:
                    table = candidate
                    break
        resources.update(device=device, table=table)
    return device, table


def _reap_stale_standby_process(index: int, device: str) -> None:
    """Reap only an orphaned process for this standby/device before dialing."""
    if not sys.platform.startswith("linux") or device in _active_tunnel_devices():
        return
    marker = ["--setenv", STANDBY_PROCESS_MARKER, str(index)]
    root = Path("/proc")
    killed: list[int] = []
    if not root.exists():
        return
    for proc_dir in root.iterdir():
        if not proc_dir.name.isdigit():
            continue
        try:
            args = [part.decode("utf-8", errors="replace") for part in (proc_dir / "cmdline").read_bytes().split(b"\0") if part]
        except OSError:
            continue
        if not args or "openvpn" not in Path(args[0]).name.lower():
            continue
        if not any(args[pos:pos + 3] == marker for pos in range(len(args) - 2)):
            continue
        try:
            process_device = args[args.index("--dev") + 1]
        except (ValueError, IndexError):
            continue
        if process_device != device:
            continue
        try:
            os.kill(int(proc_dir.name), signal.SIGTERM)
            killed.append(int(proc_dir.name))
        except (ProcessLookupError, PermissionError):
            pass
    if killed:
        time.sleep(0.5)
        for pid in killed:
            try:
                os.kill(pid, signal.SIGKILL)
            except (ProcessLookupError, PermissionError, OSError):
                pass
        log_to_json("WARNING", "Recovery", json.dumps({
            "phase": "stale_standby_process_reaped", "standby": index,
            "device": device, "count": len(killed),
        }, ensure_ascii=False))


def kill_unregistered_standby_openvpn_processes(
    index: int,
    proc_root: Path = Path("/proc"),
    net_root: Path = Path("/sys/class/net"),
) -> None:
    """回收同一专属备用编号下未登记的 OpenVPN 进程。

    备用节点提升为活动出口后会保留 AIMILI_STANDBY 标记，因此活动槽位中
    已登记的进程也必须保留。其余同编号进程是重拨/提升交叉期间留下的孤儿，
    继续占用 tun 设备会让代理线程收到已经不存在的设备并产生 3004。
    """
    if not sys.platform.startswith("linux") or not proc_root.exists():
        return
    registered_pids: set[int] = set()
    # A promoted standby keeps its AIMILI_STANDBY marker because OpenVPN's
    # command line cannot be changed in place.  Once it becomes the main
    # tunnel it is removed from ``dedicated_standbys``; register the global
    # main process here as well so the next standby maintenance tick does not
    # reap the live main connection as an orphan.
    with lock:
        active_process = active_openvpn_process
        active_pid = getattr(active_process, "pid", None)
        if (
            bool(str(active_openvpn_node_id or "").strip())
            and isinstance(active_pid, int)
            and active_pid > 0
            and active_process is not None
            and active_process.poll() is None
        ):
            registered_pids.add(active_pid)
    with dedicated_standby_lock:
        for runtime in dedicated_standbys.values():
            process = runtime.get("process")
            pid = getattr(process, "pid", None)
            if isinstance(pid, int) and pid > 0:
                registered_pids.add(pid)
    with exit_slots_lock:
        for slot in exit_slots.values():
            process = slot.get("process")
            pid = getattr(process, "pid", None)
            if isinstance(pid, int) and pid > 0:
                registered_pids.add(pid)

    marker = ["--setenv", STANDBY_PROCESS_MARKER, str(index)]
    killed: list[int] = []
    for proc_dir in proc_root.iterdir():
        if not proc_dir.name.isdigit():
            continue
        pid = int(proc_dir.name)
        if pid == os.getpid():
            continue
        try:
            args = [
                part.decode("utf-8", errors="replace")
                for part in (proc_dir / "cmdline").read_bytes().split(b"\0")
                if part
            ]
        except OSError:
            continue
        if not args or "openvpn" not in Path(args[0]).name.lower():
            continue
        if not any(args[pos:pos + 3] == marker for pos in range(len(args) - 2)):
            continue
        try:
            device = args[args.index("--dev") + 1]
        except (ValueError, IndexError):
            device = ""
        registered_detached = (
            pid in registered_pids
            and bool(device)
            and net_root.exists()
            and not (net_root / device).exists()
        )
        if pid in registered_pids and not registered_detached:
            continue
        try:
            os.kill(pid, signal.SIGTERM)
            killed.append(pid)
        except (ProcessLookupError, PermissionError):
            pass
    if not killed:
        return
    time.sleep(0.5)
    for pid in killed:
        try:
            os.kill(pid, getattr(signal, "SIGKILL", signal.SIGTERM))
        except (ProcessLookupError, PermissionError, OSError):
            pass
    log_to_json("WARNING", "Recovery", json.dumps({
        "phase": "orphan_standby_process_reaped", "standby": index,
        "count": len(killed), "pids": killed,
    }, ensure_ascii=False))


def detach_promoted_standby_config(index: int, runtime: dict[str, Any], target: str) -> str:
    source = Path(str(runtime.get("config_path") or standby_config_path(index)))
    safe_target = re.sub(r"[^a-z0-9_-]+", "-", str(target or "egress").lower()).strip("-") or "egress"
    destination = CONFIG_DIR / f".promoted_{safe_target}_{uuid.uuid4().hex[:10]}.ovpn"
    try:
        if source.exists():
            source.replace(destination)
            return str(destination)
    except OSError:
        pass
    # OpenVPN has already loaded the file.  Even if a stale/missing source cannot
    # be renamed, give the promoted runtime a unique cleanup path so a newly
    # provisioned standby can safely reuse .standby_N.ovpn.
    return str(destination)


def _normalize_standby_target(value: Any) -> str:
    target = str(value or "").strip().lower()
    if target == "main":
        return target
    match = re.fullmatch(r"slot:(\d+)", target)
    if match and int(match.group(1)) < MAX_EXIT_SLOTS:
        return f"slot:{int(match.group(1))}"
    return ""


def _normalize_standby_countries(value: Any) -> list[str]:
    if not isinstance(value, (list, tuple)):
        return []
    return sorted({
        country
        for raw in value
        if re.fullmatch(r"[A-Z]{2}", country := str(raw or "").strip().upper())
    })[:32]


def standby_slot_indices() -> list[int]:
    """Return slots that currently need a live dedicated standby.

    A paused slot remains configured for later resume but has no running
    tunnel, so counting it as an active standby target would advertise a
    resource that is intentionally not provisioned.
    """
    active = set(get_active_slots())
    return sorted(active - get_paused_slots())


def dedicated_standby_config_snapshot() -> list[dict[str, Any]]:
    return recovery_policy.targets(standby_slot_indices(), include_main=main_connection_enabled())


def set_dedicated_standby_config(rows: Any) -> dict[str, Any]:
    target_indices = standby_target_indices()
    if not isinstance(rows, list) or len(rows) != len(target_indices):
        return {"ok": False, "error_code": "invalid_request"}
    normalized: list[dict[str, Any]] = []
    seen: set[int] = set()
    active_slots = set(standby_slot_indices())
    for item in rows:
        if not isinstance(item, dict):
            return {"ok": False, "error_code": "invalid_request"}
        index = parse_int(item.get("index"))
        target = _normalize_standby_target(item.get("target"))
        if index in seen or index not in target_indices:
            return {"ok": False, "error_code": "invalid_request"}
        if target.startswith("slot:") and parse_int(target.split(":", 1)[1]) not in active_slots:
            return {"ok": False, "error_code": "slot_not_found"}
        seen.add(index)
        expected = "main" if index == 0 else f"slot:{index - 1}"
        if target != expected:
            return {"ok": False, "error_code": "invalid_request"}
        normalized.append({"index": index, "target": target, "countries": []})
    if seen != set(target_indices):
        return {"ok": False, "error_code": "invalid_request"}
    normalized.sort(key=lambda item: item["index"])
    previous = dedicated_standby_config_snapshot()
    with lock:
        cfg = load_ui_config()
        cfg["dedicated_standbys"] = normalized
        _write_ui_config_atomic(cfg)
    for item in normalized:
        index = item["index"]
        previous_row = next((row for row in previous if row["index"] == index), {})
        if item != previous_row:
            egress_repair_store.clear(f"standby:{index}")
            dedicated_standby_fail_counts[index] = 0
            tear_down_dedicated_standby(index)
    threading.Thread(target=maintain_dedicated_standbys_once, daemon=True).start()
    return {"ok": True, "standbys": dedicated_standby_snapshot()}

def _normalize_index_list(raw: Any) -> list[int]:
    out: set[int] = set()
    if isinstance(raw, (list, tuple)):
        for v in raw:
            try:
                iv = int(v)
            except (TypeError, ValueError):
                continue
            if 0 <= iv < MAX_EXIT_SLOTS:
                out.add(iv)
    return sorted(out)

def get_active_slots() -> list[int]:
    """启用的槽位索引列表（单一事实来源）。缺省时由旧版 count 推导为连续区间。"""
    cfg = load_ui_config()
    if "exit_slot_active" in cfg:
        return _normalize_index_list(cfg.get("exit_slot_active"))
    count = bounded_int(cfg.get("exit_slot_count"), DEFAULT_EXIT_SLOTS, 0, MAX_EXIT_SLOTS)
    return list(range(count))

def get_paused_slots() -> set[int]:
    cfg = load_ui_config()
    return set(_normalize_index_list(cfg.get("exit_slot_paused")))

def _write_ui_config_atomic(cfg: dict[str, Any]) -> None:
    DATA_DIR.mkdir(exist_ok=True, parents=True)
    auth_file = DATA_DIR / "ui_auth.json"
    tmp_file = DATA_DIR / "ui_auth.json.tmp"
    tmp_file.write_text(json.dumps(cfg, ensure_ascii=False, indent=2), encoding="utf-8")
    os.replace(tmp_file, auth_file)


def _save_slot_lists(cfg: dict[str, Any], active: list[int] | None = None, paused: set[int] | None = None) -> None:
    if active is not None:
        cfg["exit_slot_active"] = active
        cfg["exit_slot_count"] = len(active)  # 兼容旧字段/显示
    if paused is not None:
        cfg["exit_slot_paused"] = sorted(paused)
    _write_ui_config_atomic(cfg)

def get_exit_slot_config() -> dict[str, Any]:
    cfg = load_ui_config()
    active = get_active_slots()
    return {
        "count": len(active),
        "active": active,
        "paused": sorted(get_paused_slots() & set(active)),
        "country": str(cfg.get("exit_slot_country", "") or "").strip().upper(),
        "isp": str(cfg.get("exit_slot_isp", "") or "").strip(),
        # 未配置的普通出口与主连接/热备用一致：住宅优先、机房兜底。
        # 管理员明确保存的 True 仍是严格限制，不能在初始化时绕过。
        "residential_only": bool(cfg.get("exit_slot_residential_only", False)),
    }

@_slot_mutation_guard({"ok": False, "error_code": "operation_busy"})
def set_exit_slot_config(count: Any = None, country: Any = None, residential_only: Any = None, isp: Any = None) -> dict[str, Any]:
    with lock:
        cfg = load_ui_config()
        active = paused = None
        if count is not None:
            try:
                n = int(count)
            except (TypeError, ValueError):
                return {"ok": False, "error_code": "invalid_capacity"}
            if n < 0 or n > min(MAX_EXIT_SLOTS, _capacity_limits().regular_exit_slots_max):
                return {"ok": False, "error_code": "capacity_limit_exceeded"}
            active = list(range(n))  # 数量滑块=连续区间，覆盖式设定
            paused = get_paused_slots() & set(active)
        if country is not None:
            cfg["exit_slot_country"] = str(country or "").strip().upper()
        if isp is not None:
            cfg["exit_slot_isp"] = str(isp or "").strip()
        if residential_only is not None:
            cfg["exit_slot_residential_only"] = bool(residential_only)
        try:
            _save_slot_lists(cfg, active, paused)
        except Exception as e:
            print(f"[多出口] 保存槽位配置失败: {e}", flush=True)
    return get_exit_slot_config()

@_slot_mutation_guard({"ok": False, "error_code": "operation_busy"})
def add_one_slot() -> dict[str, Any]:
    """新增一个空槽位：取最小可用索引加入启用列表。"""
    with lock:
        active = get_active_slots()
        dynamic_max = min(MAX_EXIT_SLOTS, _capacity_limits().regular_exit_slots_max)
        if len(active) >= dynamic_max:
            return {"ok": False, "error": f"当前 VPS 自动上限为 {dynamic_max} 个普通出口位"}
        free = next((i for i in range(dynamic_max) if i not in active), None)
        if free is None:
            return {"ok": False, "error": f"当前 VPS 自动上限为 {dynamic_max} 个普通出口位"}
        active = sorted(active + [free])
        cfg = load_ui_config()
        _save_slot_lists(cfg, active=active)
    threading.Thread(target=supervise_exit_slots_once, daemon=True).start()
    return {"ok": True, "slot": free, "port": slot_port(free), "message": f"已新增槽位 #{free}（端口 {slot_port(free)}）"}

@_slot_mutation_guard({"ok": False, "error_code": "operation_busy"})
def delete_slot(i: int) -> dict[str, Any]:
    """删除某槽位：拆除隧道/代理并从启用列表移除，同时清理该槽的锁定/地区/暂停记录。"""
    with lock:
        active = get_active_slots()
        if i not in active:
            return {"ok": False, "error": f"槽位 #{i} 不存在"}
        active = [x for x in active if x != i]
        cfg = load_ui_config()
        paused = get_paused_slots(); paused.discard(i)
        cmap = cfg.get("exit_slot_country_map");  cmap.pop(str(i), None) if isinstance(cmap, dict) else None
        pmap = cfg.get("exit_slot_pin_map");      pmap.pop(str(i), None) if isinstance(pmap, dict) else None
        _save_slot_lists(cfg, active=active, paused=paused)
    tear_down_slot(i, stop_proxy=True)
    egress_repair_store.clear(f"slot:{i}")
    write_slots_state()
    return {"ok": True, "slot": i, "message": f"已删除槽位 #{i}"}

@_slot_mutation_guard({"ok": False, "error_code": "operation_busy"})
def stop_slot(i: int) -> dict[str, Any]:
    with lock:
        active = get_active_slots()
        if i not in active:
            return {"ok": False, "error": f"槽位 #{i} 不存在"}
        cfg = load_ui_config()
        paused = get_paused_slots(); paused.add(i)
        _save_slot_lists(cfg, paused=paused)
    tear_down_slot(i, stop_proxy=True)
    mark_slot_paused(i)
    write_slots_state()
    return {"ok": True, "slot": i, "message": f"已停止槽位 #{i}"}

@_slot_mutation_guard({"ok": False, "error_code": "operation_busy"})
def start_slot(i: int) -> dict[str, Any]:
    with lock:
        active = get_active_slots()
        if i not in active:
            return {"ok": False, "error": f"槽位 #{i} 不存在"}
        cfg = load_ui_config()
        paused = get_paused_slots(); paused.discard(i)
        _save_slot_lists(cfg, paused=paused)
    threading.Thread(target=supervise_exit_slots_once, daemon=True).start()
    return {"ok": True, "slot": i, "message": f"已启动槽位 #{i}"}

def get_slot_country_map() -> dict[str, str]:
    cfg = load_ui_config()
    raw = cfg.get("exit_slot_country_map") or {}
    if not isinstance(raw, dict):
        return {}
    return {str(k): str(v or "").strip().upper() for k, v in raw.items()}

def per_slot_country(i: int) -> str:
    """返回某槽位的地区过滤：优先用该槽位单独设定，否则回退到全局设置。"""
    return get_slot_country_map().get(str(i), "") or get_exit_slot_config()["country"]

def normalize_proxy_type(ip_type: Any) -> str:
    """把节点探测类型收敛为 Gateway 对外公开的封闭类型。"""
    value = str(ip_type or "").strip().lower()
    if value in ("residential", "mobile"):
        return "residential"
    if value in ("datacenter", "hosting", "proxy"):
        return "datacenter"
    return ""

def safe_candidate_snapshot() -> list[dict[str, Any]]:
    """返回控制 API 可公开的候选字段，不携带 OpenVPN 配置。"""
    fields = (
        "id", "country_short", "country", "ip", "owner", "asn", "as_name",
        "latency_ms", "score", "probe_status", "last_probe_at", "exit_ip",
        "exit_ip_checked_at",
    )
    reserved = (
        {str(active_openvpn_node_id or "").strip()}
        | reserved_slot_candidate_ids()
        | main_assignment_coordinator.reserved_candidate_ids()
    )
    reserved.discard("")
    reserved_ips = candidate_ip_identities(reserved)
    result: list[dict[str, Any]] = []
    now = time.time()
    freshness = _recovery_settings()["freshnessSeconds"]
    for node in read_nodes():
        if (
            node.get("probe_status") != "available"
            or str(node.get("id") or "").strip() in reserved
            or candidate_ip_identity(node) in reserved_ips
        ):
            continue
        proxy_type = normalize_proxy_type(node.get("ip_type"))
        item = {field: node.get(field) for field in fields}
        item["proxy_type"] = proxy_type
        ip_quality = str(node.get("quality") or "").strip().lower()
        if ip_quality:
            item["ip_quality"] = ip_quality
        quality = recovery_policy.node_quality_score(node, now, freshness)
        item["quality_score"] = quality["score"]
        item["quality_reasons"] = quality["reasons"]
        proto = recovery_policy.node_proto(node)
        if proto:
            item["proto"] = proto
        item.update(_favorite_fields_for_node(node))
        cand_id = str(node.get("id") or "").strip()
        if cand_id:
            item.update(
                _speedtest_fields_for(
                    f"candidate:{cand_id}",
                    cand_id,
                    "",
                    max_age=SPEEDTEST_CANDIDATE_DISPLAY_TTL_SECONDS,
                )
            )
        result.append(item)
    return result


def _node_quality_fields(
    runtime: dict[str, Any] | None,
    cached_node: dict[str, Any] | None = None,
    *,
    now: float | None = None,
    freshness: int | None = None,
) -> dict[str, Any]:
    """为运行中主连接、固定出口、专属热备或收藏节点统一计算优选评分与协议标签。"""
    if not runtime and not cached_node:
        return {}
    merged: dict[str, Any] = {}
    if isinstance(cached_node, dict):
        merged.update(cached_node)
    if isinstance(runtime, dict):
        for key, value in runtime.items():
            if value is not None and value != "":
                merged[key] = value
    node_id = str(
        merged.get("id") or merged.get("node_id") or merged.get("candidate_id") or ""
    ).strip()
    if node_id:
        merged["id"] = node_id
    if not merged.get("ip_type") and merged.get("proxy_type"):
        merged["ip_type"] = merged["proxy_type"]
    rt_lat = recovery_policy.number((runtime or {}).get("latency_ms"), 0.0)
    if rt_lat > 0:
        merged["latency_ms"] = rt_lat
    runtime_healthy = not isinstance(runtime, dict) or runtime.get("egress_ok") is not False
    checked_candidates = [recovery_policy.number(merged.get("probed_at"), 0.0)]
    if runtime_healthy and isinstance(runtime, dict):
        checked_candidates.extend([
            recovery_policy.number(runtime.get("egress_checked_at"), 0.0),
            recovery_policy.number(runtime.get("checked_at"), 0.0),
            recovery_policy.number(runtime.get("last_check_at"), 0.0),
        ])
    best_checked = max(checked_candidates)
    if best_checked > 0:
        merged["probed_at"] = best_checked
    if not node_id and not merged.get("ip_type") and recovery_policy.node_latency_ms(merged, -1.0) <= 0:
        return {}
    ts = now if now is not None else time.time()
    fresh = freshness if freshness is not None else _recovery_settings()["freshnessSeconds"]
    quality = recovery_policy.node_quality_score(merged, ts, fresh)
    fields: dict[str, Any] = {
        "quality_score": quality["score"],
        "quality_reasons": quality["reasons"],
    }
    proto = recovery_policy.node_proto(merged)
    if proto:
        fields["proto"] = proto
    return fields


def _favorite_fields_for_node(node: dict[str, Any] | None) -> dict[str, Any]:
    fav = favorite_store.match_node(node)
    if not fav:
        return {}
    fields: dict[str, Any] = {
        "is_favorite": True,
        "favorite_id": str(fav.get("id") or ""),
    }
    note = str(fav.get("note") or "").strip()
    if note:
        fields["favorite_note"] = note
    return fields


def _favorite_in_use_runtime(
    fav: dict[str, Any],
    *,
    main_snapshot: dict[str, Any] | None = None,
) -> tuple[str, dict[str, Any] | None]:
    """检查收藏条目当前是否正在被主连接、普通出口或专属热备使用，并返回实时运行态快照。"""
    main = main_snapshot if main_snapshot is not None else safe_main_status()
    if main.get("active"):
        matched_main = favorite_store.match_node(main)
        if matched_main and matched_main.get("id") == fav.get("id"):
            return "main", dict(main)
    with exit_slots_lock:
        for slot_idx, slot in exit_slots.items():
            proc = slot.get("process")
            if proc is not None and proc.poll() is None:
                matched = favorite_store.match_node(slot)
                if matched and matched.get("id") == fav.get("id"):
                    return f"slot:{slot_idx}", dict(slot)
    with dedicated_standby_lock:
        for sb_idx, rt in dedicated_standbys.items():
            proc = rt.get("process")
            if proc is not None and proc.poll() is None:
                matched = favorite_store.match_node(rt)
                if matched and matched.get("id") == fav.get("id"):
                    return f"standby:{sb_idx}", dict(rt)
    return "", None


def _favorite_in_use_target(fav: dict[str, Any]) -> str:
    """检查收藏条目当前是否正在被主连接、普通出口或专属热备使用。"""
    target, _ = _favorite_in_use_runtime(fav)
    return target


def list_favorites() -> dict[str, Any]:
    nodes = read_nodes()
    nodes_by_id = {
        str(node.get("id") or "").strip(): node
        for node in nodes
        if str(node.get("id") or "").strip()
    }
    available_nodes = [n for n in nodes if n.get("probe_status") == "available"]
    main_snapshot = safe_main_status()
    now = time.time()
    freshness = _recovery_settings()["freshnessSeconds"]
    enriched: list[dict[str, Any]] = []
    for fav in favorite_store.list_items():
        matched_node = None
        for node in available_nodes:
            m = favorite_store.match_node(node)
            if m and m.get("id") == fav.get("id"):
                matched_node = node
                break
        in_use_by, in_use_runtime = _favorite_in_use_runtime(fav, main_snapshot=main_snapshot)
        cached_node = matched_node
        if cached_node is None and in_use_runtime:
            rt_nid = str(
                in_use_runtime.get("node_id")
                or in_use_runtime.get("candidate_id")
                or fav.get("node_id")
                or ""
            ).strip()
            cached_node = nodes_by_id.get(rt_nid)
        item = dict(fav)
        item["online"] = matched_node is not None or bool(in_use_by)
        item["matched_node_id"] = str(matched_node.get("id") or "") if matched_node else (
            str((in_use_runtime or {}).get("node_id") or (in_use_runtime or {}).get("candidate_id") or "")
        )
        item["latency_ms"] = (
            int(recovery_policy.node_latency_ms(matched_node, 0.0))
            if matched_node and recovery_policy.node_latency_ms(matched_node, -1.0) > 0
            else 0
        )
        item["in_use_by"] = in_use_by
        if in_use_by == "main" and in_use_runtime and in_use_runtime.get("quality_score"):
            item["quality_score"] = in_use_runtime["quality_score"]
            item["quality_reasons"] = list(in_use_runtime.get("quality_reasons") or [])
            if in_use_runtime.get("proto"):
                item["proto"] = in_use_runtime["proto"]
        else:
            fallback_node = cached_node
            if fallback_node is None and in_use_by:
                fallback_node = {
                    "id": fav.get("node_id") or "",
                    "ip_type": fav.get("proxy_type") or "",
                    "probed_at": fav.get("last_seen_at") or 0,
                }
            if in_use_runtime is not None or fallback_node is not None:
                item.update(
                    _node_quality_fields(in_use_runtime, fallback_node, now=now, freshness=freshness)
                )
        enriched.append(item)
    return {"items": enriched, "max_items": favorites.MAX_FAVORITES}


def save_favorite(payload: dict[str, Any]) -> dict[str, Any]:
    node_id = str(payload.get("node_id") or "").strip()
    ip = str(payload.get("ip") or "").strip()
    exit_ip = str(payload.get("exit_ip") or "").strip()
    country_short = str(payload.get("country_short") or "").strip().upper()
    country = str(payload.get("country") or "").strip()
    proxy_type = normalize_proxy_type(payload.get("proxy_type"))
    ip_quality = str(payload.get("ip_quality") or "").strip().lower()
    owner = str(payload.get("owner") or "").strip()
    note = payload.get("note") if "note" in payload else None

    # 若未传 node_id（如从固定出口卡片收藏），尝试从运行中出口/热备或候选缓存反查补齐
    if not node_id and (ip or exit_ip):
        lookup_ips = {v for v in (ip, exit_ip) if v}
        main = safe_main_status()
        if main.get("active") and (
            str(main.get("exit_ip") or "").strip() in lookup_ips
            or str(main.get("candidate_ip") or "").strip() in lookup_ips
        ):
            node_id = str(main.get("candidate_id") or "").strip()
        if not node_id:
            with exit_slots_lock:
                for slot_rt in exit_slots.values():
                    if (
                        str(slot_rt.get("exit_ip") or "").strip() in lookup_ips
                        or str(slot_rt.get("ip") or "").strip() in lookup_ips
                    ):
                        node_id = str(slot_rt.get("node_id") or "").strip()
                        owner = owner or str(slot_rt.get("owner") or "")
                        break
        if not node_id:
            with dedicated_standby_lock:
                for rt in dedicated_standbys.values():
                    if (
                        str(rt.get("exit_ip") or "").strip() in lookup_ips
                        or str(rt.get("candidate_ip") or "").strip() in lookup_ips
                    ):
                        node_id = str(rt.get("node_id") or "").strip()
                        owner = owner or str(rt.get("owner") or "")
                        break

    # 从本地节点缓存补齐缺失的元数据
    cached = None
    nodes_cache = read_nodes()
    if node_id:
        cached = next((n for n in nodes_cache if str(n.get("id") or "").strip() == node_id), None)
    if cached is None and (ip or exit_ip):
        lookup_ips = {v for v in (ip, exit_ip) if v}
        cached = next(
            (
                n for n in nodes_cache
                if str(n.get("exit_ip") or "").strip() in lookup_ips
                or str(n.get("ip") or n.get("remote_host") or "").strip() in lookup_ips
            ),
            None,
        )
    if cached:
        node_id = node_id or str(cached.get("id") or "").strip()
        ip = ip or str(cached.get("ip") or cached.get("remote_host") or "")
        exit_ip = exit_ip or str(cached.get("exit_ip") or "")
        country_short = country_short or str(cached.get("country_short") or "").upper()
        country = country or str(cached.get("country") or "")
        proxy_type = proxy_type or normalize_proxy_type(cached.get("ip_type"))
        ip_quality = ip_quality or str(cached.get("quality") or "").strip().lower()
        owner = owner or str(cached.get("owner") or "")
    try:
        saved = favorite_store.upsert(
            node_id=node_id,
            ip=ip,
            exit_ip=exit_ip,
            country_short=country_short,
            country=country,
            proxy_type=proxy_type,
            ip_quality=ip_quality,
            owner=owner,
            note=str(note) if note is not None else None,
        )
    except OverflowError:
        return {"ok": False, "error_code": "favorites_limit_exceeded"}
    except ValueError:
        return {"ok": False, "error_code": "invalid_request"}
    return {"ok": True, "item": saved}


def update_favorite_note(fav_id: str, note: str) -> dict[str, Any]:
    updated = favorite_store.update_note(fav_id, note)
    if updated is None:
        return {"ok": False, "error_code": "not_found"}
    return {"ok": True, "item": updated}


def delete_favorite(fav_id: str) -> dict[str, Any]:
    if not favorite_store.delete(fav_id):
        return {"ok": False, "error_code": "not_found"}
    return {"ok": True}

def get_slot_type_map() -> dict[str, str]:
    cfg = load_ui_config()
    raw = cfg.get("exit_slot_type_map") or {}
    if not isinstance(raw, dict):
        return {}
    return {
        str(key): normalized
        for key, value in raw.items()
        if (normalized := normalize_proxy_type(value))
    }

def per_slot_type(i: int) -> str:
    return get_slot_type_map().get(str(i), "")

def set_slot_type(i: int, proxy_type: Any) -> dict[str, str]:
    normalized = normalize_proxy_type(proxy_type)
    if str(proxy_type or "").strip() and not normalized:
        raise ValueError("出口类型只允许 residential 或 datacenter")
    with lock:
        auth_file = DATA_DIR / "ui_auth.json"
        cfg = load_ui_config()
        type_map = cfg.get("exit_slot_type_map")
        if not isinstance(type_map, dict):
            type_map = {}
        if normalized:
            type_map[str(i)] = normalized
        else:
            type_map.pop(str(i), None)
        cfg["exit_slot_type_map"] = type_map
        _write_ui_config_atomic(cfg)
    return get_slot_type_map()

def get_slot_isp_map() -> dict[str, str]:
    cfg = load_ui_config()
    raw = cfg.get("exit_slot_isp_map") or {}
    if not isinstance(raw, dict):
        return {}
    return {str(k): str(v or "").strip() for k, v in raw.items()}

def per_slot_isp(i: int) -> str:
    """返回某槽位的运营商(ISP)过滤：优先用该槽位单独设定，否则回退到全局多出口 ISP 设置。"""
    return get_slot_isp_map().get(str(i), "") or get_exit_slot_config().get("isp", "")

def set_slot_isp(i: int, isp: Any) -> dict[str, str]:
    with lock:
        auth_file = DATA_DIR / "ui_auth.json"
        cfg = load_ui_config()
        m_ = cfg.get("exit_slot_isp_map")
        if not isinstance(m_, dict):
            m_ = {}
        val = str(isp or "").strip()
        if val:
            m_[str(i)] = val
        else:
            m_.pop(str(i), None)
        cfg["exit_slot_isp_map"] = m_
        try:
            _write_ui_config_atomic(cfg)
        except Exception as e:
            print(f"[多出口] 保存槽位 ISP 失败: {e}", flush=True)
    return get_slot_isp_map()

def get_slot_pin_map() -> dict[str, str]:
    cfg = load_ui_config()
    raw = cfg.get("exit_slot_pin_map") or {}
    if not isinstance(raw, dict):
        return {}
    return {str(k): str(v) for k, v in raw.items() if v}

def set_slot_pin(i: int, node_id: Any) -> dict[str, str]:
    with lock:
        auth_file = DATA_DIR / "ui_auth.json"
        cfg = load_ui_config()
        pm = cfg.get("exit_slot_pin_map")
        if not isinstance(pm, dict):
            pm = {}
        nid = str(node_id or "").strip()
        if nid:
            pm[str(i)] = nid
        else:
            pm.pop(str(i), None)
        cfg["exit_slot_pin_map"] = pm
        try:
            _write_ui_config_atomic(cfg)
        except Exception as e:
            print(f"[多出口] 保存槽位锁定失败: {e}", flush=True)
    return get_slot_pin_map()

def set_slot_country(i: int, country: Any) -> dict[str, str]:
    with lock:
        auth_file = DATA_DIR / "ui_auth.json"
        cfg = load_ui_config()
        cmap = cfg.get("exit_slot_country_map")
        if not isinstance(cmap, dict):
            cmap = {}
        val = str(country or "").strip().upper()
        if val:
            cmap[str(i)] = val
        else:
            cmap.pop(str(i), None)  # 留空 = 跟随全局
        cfg["exit_slot_country_map"] = cmap
        try:
            _write_ui_config_atomic(cfg)
        except Exception as e:
            print(f"[多出口] 保存槽位地区失败: {e}", flush=True)
    return get_slot_country_map()

def current_slot_node_ids() -> set[str]:
    with exit_slots_lock:
        return {s.get("node_id") for s in exit_slots.values() if s.get("node_id")}


def persisted_slot_node_ids(*, exclude_slot: int | None = None) -> set[str]:
    """Return enabled slot identities saved before this process rebuilt runtime state."""
    document = read_json(SLOTS_FILE, {"slots": []})
    rows = document.get("slots") if isinstance(document, dict) else []
    if not isinstance(rows, list):
        return set()
    active_slots = set(get_active_slots())
    result: set[str] = set()
    for row in rows:
        if not isinstance(row, dict):
            continue
        try:
            slot = int(row.get("slot"))
        except (TypeError, ValueError):
            continue
        if slot not in active_slots or slot == exclude_slot:
            continue
        node_id = str(row.get("node_id") or "").strip()
        if node_id:
            result.add(node_id)
    return result


def persisted_slot_node_id(slot: int) -> str:
    document = read_json(SLOTS_FILE, {"slots": []})
    rows = document.get("slots") if isinstance(document, dict) else []
    if not isinstance(rows, list):
        return ""
    for row in rows:
        if not isinstance(row, dict):
            continue
        try:
            row_slot = int(row.get("slot"))
        except (TypeError, ValueError):
            continue
        if row_slot == slot:
            return str(row.get("node_id") or "").strip()
    return ""


def dedicated_standby_candidate_ids(*, exclude_index: int | None = None) -> set[str]:
    with dedicated_standby_lock:
        return {
            str(runtime.get("node_id") or "").strip()
            for index, runtime in dedicated_standbys.items()
            if index != exclude_index and str(runtime.get("node_id") or "").strip()
        }


def reserved_slot_candidate_ids(*, exclude_slot: int | None = None) -> set[str]:
    """返回普通槽位已运行或已 pin 的候选；可排除正在操作的槽位自身。"""
    reserved = set(current_slot_node_ids()) | persisted_slot_node_ids(exclude_slot=exclude_slot)
    pin_map = get_slot_pin_map()
    if exclude_slot is not None:
        with exit_slots_lock:
            own_runtime = str(exit_slots.get(exclude_slot, {}).get("node_id") or "").strip()
        if own_runtime:
            reserved.discard(own_runtime)
        own_pin = str(pin_map.get(str(exclude_slot)) or "").strip()
        if own_pin:
            reserved.discard(own_pin)
    reserved.update(
        str(node_id or "").strip()
        for slot, node_id in pin_map.items()
        if exclude_slot is None or str(slot) != str(exclude_slot)
    )
    reserved.discard("")
    reserved.update(dedicated_standby_candidate_ids())
    reserved.update(pending_candidate_snapshot())
    return reserved

def pick_slot_node(i: int, used_ids: set[str]) -> dict[str, Any] | None:
    """为槽位 i 选节点：优先用户锁定(pin)的节点（仍可用且未被其他槽位占用），否则按本槽地区自动选最优。"""
    used_ids = (
        set(used_ids)
        | reserved_slot_candidate_ids(exclude_slot=i)
        | main_reserved_candidate_ids()
    )
    pin = get_slot_pin_map().get(str(i))
    if pin and pin not in used_ids:
        node = next((n for n in read_nodes()
                     if n.get("id") == pin and n.get("probe_status") == "available"), None)
        if node:
            return node
    persisted = persisted_slot_node_id(i)
    if persisted and persisted not in used_ids:
        node = next((n for n in read_nodes()
                     if n.get("id") == persisted and n.get("probe_status") == "available"), None)
        if node:
            return node
    cfg = get_exit_slot_config()
    proxy_type = per_slot_type(i)
    reconnect_hint = slot_reconnect_hints.pop(i, "")
    picks = select_slot_nodes(
        used_ids, MAX_EXIT_SLOTS * 1024 if reconnect_hint else 1,
        per_slot_country(i), cfg["residential_only"] and not proxy_type,
        per_slot_isp(i), proxy_type,
    )
    if reconnect_hint:
        previous = next((node for node in picks if node.get("id") == reconnect_hint), None)
        if previous:
            return previous
    return picks[0] if picks else None

def select_slot_nodes(
    used_ids: set[str], need: int, country: str, residential_only: bool,
    isp: str = "", proxy_type: str = "",
) -> list[dict[str, Any]]:
    if need <= 0:
        return []
    countries = [c.strip() for c in country.split(",") if c.strip()] if country else []
    isp_kws = [k.strip().lower() for k in isp.split(",") if k.strip()] if isp else []
    normalized_type = normalize_proxy_type(proxy_type)
    if proxy_type and not normalized_type:
        return []
    now = time.time()
    used_ids = set(used_ids) | main_reserved_candidate_ids()
    used_ips = candidate_ip_identities(used_ids)
    for expired_id in [nid for nid, until in list(slot_bad_nodes.items()) if until <= now]:
        slot_bad_nodes.pop(expired_id, None)
    shared_cooldowns = egress_repair_store.active_cooldowns()
    bad = {nid for nid, until in slot_bad_nodes.items() if until > now} | set(shared_cooldowns)
    pool: list[dict[str, Any]] = []
    for n in read_nodes():
        if n.get("id") in used_ids or n.get("id") in bad:
            continue
        if candidate_ip_identity(n) in used_ips:
            continue
        if n.get("probe_status") != "available":
            continue
        # Gateway 的公开协议只接受住宅和机房两类；分类未知不能当作机房兜底。
        if not normalize_proxy_type(n.get("ip_type")):
            continue
        if residential_only and n.get("ip_type") not in ("residential", "mobile"):
            continue
        if normalized_type and normalize_proxy_type(n.get("ip_type")) != normalized_type:
            continue
        if countries and str(n.get("country_short", "")).upper() not in countries:
            continue
        if isp_kws:
            hay = (str(n.get("owner", "")) + " " + str(n.get("as_name", "")) + " " + str(n.get("asn", ""))).lower()
            if not any(kw in hay for kw in isp_kws):
                continue
        pool.append(n)
    pool.sort(key=lambda node: (
        0 if normalize_proxy_type(node.get("ip_type")) == "residential" else 1,
        node_quality_key(node),
    ))
    return pool[:need]


def promote_initial_slot_standby(slot: int) -> bool:
    """空出口也可接管自己的备用，但不能绕过用户明确保存的筛选。"""
    with dedicated_standby_lock:
        node_id = str(dedicated_standbys.get(slot + 1, {}).get("node_id") or "")
    if not node_id:
        return False
    pinned = get_slot_pin_map().get(str(slot))
    if pinned and pinned != node_id:
        return False
    cfg = get_exit_slot_config()
    proxy_type = per_slot_type(slot)
    used = reserved_slot_candidate_ids(exclude_slot=slot) - {node_id}
    eligible = select_slot_nodes(
        used, MAX_EXIT_SLOTS * 1024, per_slot_country(slot),
        cfg["residential_only"] and not proxy_type, per_slot_isp(slot), proxy_type,
    )
    if not any(node.get("id") == node_id for node in eligible):
        return False
    return promote_dedicated_standby_to_slot(slot)


def _standby_target_profile(target: str) -> dict[str, str]:
    if target == "main":
        status = safe_main_status()
        return {
            "country": str(status.get("country") or "").strip().upper(),
            "proxy_type": normalize_proxy_type(status.get("proxy_type")),
        }
    match = re.fullmatch(r"slot:(\d+)", target)
    if not match:
        return {"country": "", "proxy_type": ""}
    snapshot = managed_slot_snapshot(int(match.group(1)))
    return {
        "country": str(snapshot.get("country") or "").strip().upper(),
        "proxy_type": normalize_proxy_type(snapshot.get("proxy_type")),
    }


def select_dedicated_standby_candidates(index: int, *, include_bad: bool = False) -> list[dict[str, Any]]:
    config = next((row for row in dedicated_standby_config_snapshot() if row["index"] == index), None)
    if not config:
        return []
    target = config["target"]
    profile = _standby_target_profile(target)
    country = profile.get("country") or egress_repair_store.get(target).get("country") or ""
    used = reserved_slot_candidate_ids() | main_reserved_candidate_ids() | dedicated_standby_candidate_ids()
    used_ips = candidate_ip_identities(used)
    now = time.time()
    cooldowns = egress_repair_store.active_cooldowns(f"standby:{index}")
    candidates = [
        node for node in read_nodes()
        if str(node.get("id") or "") not in used
        and candidate_ip_identity(node) not in used_ips
        and (include_bad or (slot_bad_nodes.get(str(node.get("id") or ""), 0) <= now
                             and cooldowns.get(str(node.get("id") or ""), 0) <= now))
    ]
    return recovery_policy.rank_candidates(
        candidates, country, _recovery_settings(), now, favorite_matcher=favorite_store.is_favorite
    )


def _standby_proxy_bound_device(index: int) -> str:
    with dedicated_standby_lock:
        runtime = dedicated_standbys.get(index) or {}
        dev = str(runtime.get("device") or "")
        if dev:
            return dev
        override = str(dedicated_standby_resources.get(index, {}).get("device") or "")
    return override or f"tun{STANDBY_DEV_BASE + index}"


def ensure_dedicated_standby_proxy(index: int, *, force_restart: bool = False) -> None:
    previous_stop = None
    previous_registry = None
    with dedicated_standby_lock:
        existing_stop = dedicated_standby_proxy_stops.get(index)
        if existing_stop is not None and not existing_stop.is_set() and not force_restart:
            return
        if force_restart:
            previous_stop = dedicated_standby_proxy_stops.pop(index, None)
            previous_registry = dedicated_standby_proxy_registries.pop(index, None)
        stop_event = threading.Event()
        registry = proxy_server.ConnRegistry()
        dedicated_standby_proxy_stops[index] = stop_event
        dedicated_standby_proxy_registries[index] = registry
    if previous_registry is not None:
        previous_registry.close_all()
    if previous_stop is not None:
        previous_stop.set()
        time.sleep(0.25)
    ready_event = threading.Event()
    threading.Thread(
        target=proxy_server.start_proxy_server,
        args=(
            SLOT_PROXY_HOST,
            standby_port(index),
            lambda idx=index: _standby_proxy_bound_device(idx),
            stop_event,
            registry,
        ),
        kwargs={"ready_event": ready_event},
        daemon=True,
    ).start()
    ready_event.wait(timeout=3.0)


def tear_down_dedicated_standby(
    index: int,
    *,
    keep_tunnel: bool = False,
    wait_for_proxy: bool = True,
) -> dict[str, Any]:
    with dedicated_standby_lock:
        runtime = dedicated_standbys.pop(index, {})
        stop_event = dedicated_standby_proxy_stops.pop(index, None)
        registry = dedicated_standby_proxy_registries.pop(index, None)
    if registry is not None:
        registry.close_all()
    if stop_event is not None:
        stop_event.set()
        if wait_for_proxy:
            time.sleep(1.05)
    if not keep_tunnel:
        stop_process(runtime.get("process"))
        cleanup_policy_routing(parse_int(runtime.get("table")) or standby_table(index))
        try:
            path = Path(str(runtime.get("config_path") or standby_config_path(index)))
            if path.exists():
                path.unlink()
        except OSError:
            pass
    return runtime


def bring_up_dedicated_standby(index: int, node: dict[str, Any]) -> bool:
    if index not in standby_target_indices():
        return False
    node_id = str(node.get("id") or "").strip()
    if not node_id:
        return False
    used = (
        reserved_slot_candidate_ids()
        | main_reserved_candidate_ids()
        | dedicated_standby_candidate_ids(exclude_index=index)
    )
    with dedicated_standby_lock:
        used.discard(str(dedicated_standbys.get(index, {}).get("node_id") or ""))
    if not reserve_candidate(node_id, used):
        return False
    try:
        return _bring_up_reserved_dedicated_standby(index, node, node_id)
    finally:
        release_candidate_reservation(node_id)


def _allocate_free_tunnel_resource(preferred_device: str, preferred_table: int) -> tuple[str, int]:
    """分配不与任意活跃主连接/出口位/专属备用冲突的独立 TUN 与路由表。"""
    active_devices = _active_tunnel_devices()
    active_tables: set[int] = set()
    with lock:
        if active_openvpn_process is not None and active_openvpn_process.poll() is None:
            active_tables.add(int(active_openvpn_table or 100))
    with exit_slots_lock:
        for slot in exit_slots.values():
            proc = slot.get("process")
            if proc is not None and proc.poll() is None:
                tbl = parse_int(slot.get("table"))
                if tbl:
                    active_tables.add(tbl)
    with dedicated_standby_lock:
        for rt in dedicated_standbys.values():
            proc = rt.get("process")
            if proc is not None and proc.poll() is None:
                tbl = parse_int(rt.get("table"))
                if tbl:
                    active_tables.add(tbl)

    device = preferred_device
    if not device or device in active_devices:
        for offset in range(MAX_EXIT_SLOTS + DEDICATED_STANDBY_MAX + 24):
            cand = f"tun{STANDBY_DEV_BASE + offset}"
            if cand not in active_devices:
                device = cand
                break
    table = preferred_table
    if not table or table in active_tables:
        for offset in range(MAX_EXIT_SLOTS + DEDICATED_STANDBY_MAX + 24):
            cand = STANDBY_TABLE_BASE + offset
            if cand not in active_tables:
                table = cand
                break
    return device, table


def _cleanup_staged_tunnel(process: Any, table: int, config_path: Path | str | None) -> None:
    if process is not None:
        stop_process(process)
    if table:
        cleanup_policy_routing(table)
    if config_path:
        try:
            Path(str(config_path)).unlink(missing_ok=True)
        except OSError:
            pass


def _bring_up_reserved_dedicated_standby(
    index: int, node: dict[str, Any], node_id: str
) -> bool:
    with dedicated_standby_lock:
        old_runtime = dict(dedicated_standbys.get(index) or {})
        old_resource = dict(dedicated_standby_resources.get(index) or {})
    old_proc = old_runtime.get("process")
    has_healthy_old = bool(
        old_proc is not None and old_proc.poll() is None and old_runtime.get("egress_ok")
    )

    if has_healthy_old:
        standby_dev, standby_route_table = _allocate_free_tunnel_resource("", 0)
        config_path = CONFIG_DIR / f".standby_{index}_mbb_{int(time.time() * 1000)}.ovpn"
    else:
        tear_down_dedicated_standby(index)
        standby_dev, standby_route_table = _prepare_standby_resource(index)
        _reap_stale_standby_process(index, standby_dev)
        config_path = standby_config_path(index)

    try:
        CONFIG_DIR.mkdir(exist_ok=True, parents=True)
        config_path.write_text(str(node.get("config_text") or ""), encoding="utf-8")
    except OSError:
        return False
    settings = _recovery_settings()
    repair_started = egress_repair_store.get(f"standby:{index}").get("started_at")
    remaining = settings["dialTimeoutSeconds"]
    if repair_started:
        remaining = min(remaining, max(1, int(settings["recoveryBudgetSeconds"] - (time.time() - float(repair_started)))))
        if remaining <= 0:
            try:
                config_path.unlink(missing_ok=True)
            except OSError:
                pass
            return False
    ok, message, process = run_openvpn_until_ready(
        str(config_path),
        keep_alive=True,
        route_nopull=True,
        timeout=remaining,
        dev=standby_dev,
        extra_args=["--setenv", STANDBY_PROCESS_MARKER, str(index)],
        report_status=False,
    )
    if not ok or process is None:
        try:
            config_path.unlink(missing_ok=True)
        except OSError:
            pass
        failure_code = _candidate_dial_failure_code(message)
        if failure_code:
            mark_candidate_unavailable(node_id, failure_code)
        return False
    if not setup_policy_routing(standby_dev, standby_route_table):
        _cleanup_staged_tunnel(process, standby_route_table, config_path)
        return False

    # 先建后拆模式下先在隔离隧道接口验证真实出口，未通过绝不触碰原健康热备
    if has_healthy_old:
        iface_ok, _iface_ip = check_interface_exit_ip(standby_dev, timeout=6)
        if not iface_ok:
            mark_candidate_unavailable(node_id, "candidate_egress_failed")
            _cleanup_staged_tunnel(process, standby_route_table, config_path)
            return False

    new_runtime = {
        "index": index,
        "device": standby_dev,
        "table": standby_route_table,
        "port": standby_port(index),
        "node_id": node_id,
        "country": str(node.get("country") or ""),
        "country_short": str(node.get("country_short") or "").upper(),
        "proxy_type": normalize_proxy_type(node.get("ip_type")),
        "candidate_ip": str(node.get("ip") or node.get("remote_host") or ""),
        "location": str(node.get("location") or ""),
        "owner": str(node.get("owner") or ""),
        "latency_ms": recovery_policy.node_latency_ms(node, 0.0) if recovery_policy.node_latency_ms(node, -1.0) > 0 else 0,
        "process": process,
        "config_path": str(config_path),
        "status": "checking",
        "egress_ok": False,
        "exit_ip": "",
        "checked_at": 0.0,
    }
    with dedicated_standby_lock:
        dedicated_standbys[index] = new_runtime
        dedicated_standby_resources[index] = {"device": standby_dev, "table": standby_route_table}

    ensure_dedicated_standby_proxy(index)
    t0 = time.monotonic()
    egress_ok, exit_ip = check_slot_egress(standby_port(index))
    probe_ms = max(1, int((time.monotonic() - t0) * 1000))
    checked_at = time.time()
    if not egress_ok:
        mark_candidate_unavailable(node_id, "candidate_egress_failed")
        if has_healthy_old:
            with dedicated_standby_lock:
                dedicated_standbys[index] = old_runtime
                if old_resource:
                    dedicated_standby_resources[index] = old_resource
                else:
                    dedicated_standby_resources[index] = {
                        "device": str(old_runtime.get("device") or standby_device(index)),
                        "table": parse_int(old_runtime.get("table")) or standby_table(index),
                    }
            _cleanup_staged_tunnel(process, standby_route_table, config_path)
            write_dedicated_standby_state()
        else:
            tear_down_dedicated_standby(index)
        return False

    with dedicated_standby_lock:
        runtime = dedicated_standbys.get(index)
        if runtime is not None:
            runtime["egress_ok"] = True
            runtime["exit_ip"] = exit_ip
            runtime["checked_at"] = checked_at
            runtime["status"] = "ready"
            if not runtime.get("latency_ms"):
                runtime["latency_ms"] = probe_ms

    if has_healthy_old:
        _cleanup_staged_tunnel(
            old_runtime.get("process"),
            parse_int(old_runtime.get("table")) or 0,
            old_runtime.get("config_path"),
        )

    dedicated_standby_fail_counts[index] = 0
    egress_repair_store.mark_healthy(f"standby:{index}", node_id)
    write_dedicated_standby_state()
    return True


def write_dedicated_standby_state() -> None:
    DATA_DIR.mkdir(exist_ok=True, parents=True)
    write_json(STANDBYS_FILE, {
        "standbys": dedicated_standby_snapshot(),
        "updated_at": time.time(),
    })


def dedicated_standby_snapshot() -> list[dict[str, Any]]:
    configs = dedicated_standby_config_snapshot()
    result = []
    with dedicated_standby_lock:
        runtimes = {index: dict(runtime) for index, runtime in dedicated_standbys.items()}
    nodes_by_id = {
        str(node.get("id") or "").strip(): node
        for node in read_nodes()
        if str(node.get("id") or "").strip()
    }
    now = time.time()
    freshness = _recovery_settings()["freshnessSeconds"]
    for config in configs:
        index = config["index"]
        runtime = runtimes.get(index, {})
        process = runtime.get("process")
        alive = process is not None and process.poll() is None
        repair = egress_repair_store.get(f"standby:{index}")
        if not config["target"] or not _standby_enabled(config):
            status = "disabled"
        elif repair.get("status") == "manual_required":
            status = "waiting_manual"
        elif alive and runtime.get("egress_ok"):
            status = "ready"
        elif alive:
            status = "degraded"
        elif repair.get("status") == "retry_wait":
            status = "retry_wait"
        else:
            status = "preparing"
        node_id = str(runtime.get("node_id") or "")
        quality_fields = (
            _node_quality_fields(runtime, nodes_by_id.get(node_id), now=now, freshness=freshness)
            if node_id
            else {}
        )
        result.append({
            "index": index,
            "target": config["target"],
            "countries": list(config["countries"]),
            "status": status,
            "node_id": node_id,
            "country": str(runtime.get("country_short") or ""),
            "proxy_type": str(runtime.get("proxy_type") or ""),
            "candidate_ip": str(runtime.get("candidate_ip") or ""),
            "exit_ip": str(runtime.get("exit_ip") or "") if runtime.get("egress_ok") else "",
            "egress_ok": bool(runtime.get("egress_ok") and alive),
            "checked_at": float(runtime.get("checked_at") or 0),
            "last_error_code": str(repair.get("error_code") or ""),
            "attempt_count": int(repair.get("attempt_count") or 0),
            "next_attempt_at": float(repair.get("next_attempt_at") or 0),
            "started_at": float(repair.get("started_at") or 0),
            "ip_quality_status": "not_implemented",
            **quality_fields,
            **_favorite_fields_for_node(runtime),
            **_speedtest_fields_for(
                f"standby:{index}",
                node_id,
                str(runtime.get("device") or standby_device(index)) if alive else "",
            ),
        })
    return result


def _replenish_standby_scope(index: int) -> None:
    config = next(
        (row for row in dedicated_standby_config_snapshot() if row["index"] == index),
        {"target": ""},
    )
    profile = _standby_target_profile(str(config.get("target") or ""))
    country = str(profile.get("country") or "").strip().upper()
    if country:
        result = replenish_repair_country(country)
        if result.get("resultCode") == "operation_busy":
            return
    # If the current country is exhausted, the next maintenance round will use
    # the complete pool and recovery_policy's country ranking.


def provision_dedicated_standby(index: int, candidate_id: str = "") -> bool:
    # 自动补位继续避开冷却中的坏节点；管理员明确指定时则允许真正
    # 重试一次，否则前端可见候选会被后端在拨号前直接拒绝。
    candidates = select_dedicated_standby_candidates(
        index, include_bad=bool(candidate_id)
    )
    if candidate_id:
        candidates = [
            node for node in candidates
            if str(node.get("id") or "").strip() == str(candidate_id).strip()
        ]
    if not candidates and not candidate_id:
        _replenish_standby_scope(index)
        candidates = select_dedicated_standby_candidates(index)
    settings = _recovery_settings()
    for node in candidates[:settings["candidatesPerRound"]]:
        repair = egress_repair_store.get(f"standby:{index}")
        if time.time() - repair.get("started_at", time.time()) >= settings["recoveryBudgetSeconds"]:
            return False
        if index not in standby_target_indices():
            return False
        recovery_event(f"standby:{index}", "candidate_dial", country=node.get("country_short"),
                       proxy_type=normalize_proxy_type(node.get("ip_type")))
        if bring_up_dedicated_standby(index, node):
            return True
        node_id = str(node.get("id") or "").strip()
        if node_id:
            slot_bad_nodes[node_id] = time.time() + settings["candidateCooldownSeconds"]
            egress_repair_store.cool_candidate(f"standby:{index}", node_id, settings["candidateCooldownSeconds"])
            recovery_event(f"standby:{index}", "candidate_failed", country=node.get("country_short"), reason="candidate_validation_failed")
    return False


def assign_dedicated_standby(index: int, candidate_id: str) -> dict[str, Any]:
    if index not in standby_target_indices() or not str(candidate_id or "").strip():
        return {"ok": False, "error_code": "invalid_request"}
    config = next(row for row in dedicated_standby_config_snapshot() if row["index"] == index)
    if not config["target"]:
        return {"ok": False, "error_code": "standby_disabled"}
    operation_lock = standby_operation_lock(index)
    if not operation_lock.acquire(blocking=False):
        return {"ok": False, "error_code": "operation_busy"}
    try:
        candidate_id = str(candidate_id).strip()
        node = next((row for row in read_nodes() if str(row.get("id") or "").strip() == candidate_id), None)
        if node is None:
            recovery_event(f"standby:{index}", "manual_rejected", reason="candidate_not_found")
            return {"ok": False, "error_code": "candidate_not_found"}
        used = reserved_slot_candidate_ids() | main_reserved_candidate_ids() | dedicated_standby_candidate_ids(exclude_index=index)
        if candidate_conflicts_with_ids(node, used):
            recovery_event(f"standby:{index}", "manual_rejected", reason="candidate_in_use")
            return {"ok": False, "error_code": "candidate_in_use"}
        if not any(str(row.get("id") or "").strip() == candidate_id
                   for row in select_dedicated_standby_candidates(index, include_bad=True)):
            recovery_event(f"standby:{index}", "manual_rejected", reason="candidate_unavailable")
            return {"ok": False, "error_code": "candidate_unavailable"}
        recovery_event(f"standby:{index}", "manual_started", country=node.get("country_short"))
        egress_repair_store.clear(f"standby:{index}")
        if not provision_dedicated_standby(index, candidate_id):
            with dedicated_standby_lock:
                old = dict(dedicated_standbys.get(index) or {})
            process = old.get("process")
            if process is not None and process.poll() is None and old.get("egress_ok"):
                egress_repair_store.mark_healthy(f"standby:{index}", str(old.get("node_id") or ""))
            else:
                egress_repair_store.require_manual(f"standby:{index}", "manual_candidate_failed", candidate_id)
            recovery_event(f"standby:{index}", "manual_failed", reason="candidate_validation_failed")
            write_dedicated_standby_state()
            return {"ok": False, "error_code": "candidate_unavailable"}
        with standby_manual_pins_lock:
            standby_manual_pins.add(index)
        recovery_event(f"standby:{index}", "manual_ready", country=node.get("country_short"))
        standby = next((row for row in dedicated_standby_snapshot() if row["index"] == index), {})
        return {"ok": True, "standby": standby}
    finally:
        operation_lock.release()


recovery_workers_lock = threading.Lock()
recovery_workers: set[int] = set()
standby_health_workers: set[int] = set()
standby_last_health_check: dict[int, float] = {}
RECENT_RECOVERY_EVENTS: collections.deque[dict[str, Any]] = collections.deque(maxlen=200)
_recovery_events_lock = threading.Lock()
_alert_webhook_lock = threading.Lock()
_alert_webhook_last_sent: dict[str, float] = {}
ALERT_PHASES = frozenset({"manual_required", "failure_confirmed", "standby_promoted", "resource_pressure"})


def _dispatch_alert_webhook(event: dict[str, Any]) -> None:
    url = str(os.environ.get("AIMILI_ALERT_WEBHOOK_URL") or "").strip()
    if not url or event.get("phase") not in ALERT_PHASES:
        return
    dedupe_key = f"{event.get('target')}:{event.get('phase')}:{event.get('reason', '')}"
    now = time.time()
    with _alert_webhook_lock:
        if now - _alert_webhook_last_sent.get(dedupe_key, 0.0) < 300.0:
            return
        _alert_webhook_last_sent[dedupe_key] = now
        if len(_alert_webhook_last_sent) > 256:
            cutoff = now - 600.0
            for k in [key for key, ts in list(_alert_webhook_last_sent.items()) if ts < cutoff]:
                _alert_webhook_last_sent.pop(k, None)

    def _send() -> None:
        try:
            body = json.dumps(event, ensure_ascii=False).encode("utf-8")
            req = urllib.request.Request(
                url,
                data=body,
                headers={"Content-Type": "application/json", "User-Agent": "aimili-egress/1"},
                method="POST",
            )
            with urllib.request.urlopen(req, timeout=5):
                pass
        except Exception:
            pass

    threading.Thread(target=_send, daemon=True).start()


def recent_recovery_events(limit: int = 80) -> list[dict[str, Any]]:
    cap = max(1, min(200, int(limit or 80)))
    with _recovery_events_lock:
        items = list(RECENT_RECOVERY_EVENTS)
    return list(reversed(items[-cap:]))


def recovery_event(target: str, phase: str, **fields: Any) -> None:
    # 只允许结构化的非敏感字段，绝不串入 OpenVPN 配置或异常原文。
    allowed = {key: value for key, value in fields.items()
               if key in {"country", "proxy_type", "attempt", "reason", "next_attempt_at", "elapsed_seconds"}}
    payload = dict(
        timestamp=time.time(),
        target=target,
        phase=phase,
        ip_quality_status="not_implemented",
        **allowed,
    )
    with _recovery_events_lock:
        RECENT_RECOVERY_EVENTS.append(payload)
    log_to_json("INFO", "Recovery", json.dumps(
        {k: v for k, v in payload.items() if k != "timestamp"},
        ensure_ascii=False,
    ))
    _dispatch_alert_webhook(payload)


def _standby_enabled(config: dict) -> bool:
    target = config["target"]
    if target == "main":
        return bool(load_ui_config().get("connection_enabled", True))
    slot = int(target.split(":")[1])
    return slot in get_active_slots() and slot not in get_paused_slots()


def _resume_waiting_target(config: dict) -> None:
    target = config["target"]
    pending = egress_repair_store.get(target)
    if not _standby_enabled(config):
        return
    standby = egress_repair_store.get(f"standby:{config['index']}")
    if pending.get("status") == "manual_required" and standby.get("status") == "healthy":
        if egress_repair_store.requeue_for_standby(target, str(pending.get("failed_candidate_id") or ""), str(pending.get("country") or "")):
            recovery_event(target, "legacy_failure_requeued", reason=pending.get("error_code"))
        pending = egress_repair_store.get(target)
    if pending.get("status") != "waiting_standby":
        return
    if standby.get("status") == "manual_required":
        egress_repair_store.require_manual(target, standby.get("error_code") or "recovery_budget_exhausted")
        recovery_event(target, "manual_required", reason=standby.get("error_code"))
        return
    # 释放备用锁后才能领取目标锁，避免和故障线程交叉持锁。
    if target == "main":
        repair_main_once({"candidate_id": pending.get("failed_candidate_id"), "country": pending.get("country")})
    else:
        repair_slot_once(int(target.split(":")[1]), {
            "node_id": pending.get("failed_candidate_id"), "country": pending.get("country"),
        })


def _maintain_standby(config: dict) -> None:
    index = config["index"]
    key = f"standby:{index}"
    operation_lock = standby_operation_lock(index)
    if not operation_lock.acquire(blocking=False):
        return
    try:
        kill_unregistered_standby_openvpn_processes(index)
        if not _standby_enabled(config):
            tear_down_dedicated_standby(index)
            return
        settings = _recovery_settings()
        repair = egress_repair_store.get(key)
        if repair.get("status") == "manual_required":
            return
        with dedicated_standby_lock:
            runtime = dict(dedicated_standbys.get(index) or {})
        process = runtime.get("process")
        if process is not None and process.poll() is None:
            if time.time() - standby_last_health_check.get(index, 0) < settings["standbyIntervalSeconds"]:
                return
            standby_last_health_check[index] = time.time()
            route_ok = ensure_policy_routing(standby_device(index), standby_table(index))
            ok, exit_ip = check_slot_egress(standby_port(index)) if route_ok else (False, "")
            with dedicated_standby_lock:
                current = dedicated_standbys.get(index)
                if current is not None:
                    current.update(egress_ok=ok, exit_ip=exit_ip if ok else "",
                                   checked_at=time.time(), status="ready" if ok else "degraded")
            if ok:
                dedicated_standby_fail_counts[index] = 0
                egress_repair_store.mark_healthy(key, str(runtime.get("node_id") or ""))
                # A service restart can bring the dedicated main standby up
                # before bootstrap obtains a live main identity.  Leaving the
                # standby in ``ready`` in that state creates a healthy tunnel
                # which Gateway cannot expose as the main connection. Promote
                # it at the same observation boundary once its egress probe
                # has passed.
                if config["target"] == "main" and not active_openvpn_running():
                    if promote_dedicated_standby_to_main():
                        recovery_event("main", "standby_promoted")
                return
            dedicated_standby_fail_counts[index] = dedicated_standby_fail_counts.get(index, 0) + 1
            if dedicated_standby_fail_counts[index] < settings["standbyFailureThreshold"]:
                return
        profile = _standby_target_profile(config["target"])
        if not egress_repair_store.begin_round(key, profile.get("country", ""), settings):
            return
        recovery_event(config["target"], "round_started",
                       attempt=int(egress_repair_store.get(key).get("attempt_count") or 0) + 1)
        failed_id = str(runtime.get("node_id") or "")
        if failed_id:
            egress_repair_store.cool_candidate(key, failed_id, settings["candidateCooldownSeconds"])
        dedicated_standby_fail_counts[index] = 0
        tear_down_dedicated_standby(index)
        facts = capacity.read_host_facts()
        if facts.memory_available_bytes < 96 * 1024 * 1024 or facts.load1 > facts.cpu_count * 2:
            reason = "resource_pressure"
        elif provision_dedicated_standby(index):
            recovery_event(config["target"], "standby_ready")
            return
        else:
            reason = "no_usable_candidate"
        row = egress_repair_store.finish_round(key, settings, reason)
        recovery_event(config["target"], row["status"], reason=reason,
                       attempt=row["attempt_count"], next_attempt_at=row["next_attempt_at"])
    except Exception:
        egress_repair_store.finish_round(key, _recovery_settings(), "recovery_internal_error")
        recovery_event(config["target"], "round_failed", reason="recovery_internal_error")
    finally:
        operation_lock.release()
        _resume_waiting_target(config)
        write_dedicated_standby_state()


def maintain_dedicated_standbys_once() -> None:
    configs = dedicated_standby_config_snapshot()
    valid = {row["index"] for row in configs}
    with dedicated_standby_lock:
        removed = set(dedicated_standbys) - valid
    for index in removed:
        operation_lock = standby_operation_lock(index)
        if operation_lock.acquire(blocking=False):
            try:
                tear_down_dedicated_standby(index)
                egress_repair_store.clear(f"standby:{index}")
            finally:
                operation_lock.release()
    # 正在故障的出口优先补齐，空闲热备之后处理。
    configs.sort(key=lambda row: (egress_repair_store.get(row["target"]).get("status") != "waiting_standby",
                                  standby_last_health_check.get(row["index"], 0), row["index"]))
    def dial_worker(config: dict) -> None:
        try:
            _maintain_standby(config)
        finally:
            with recovery_workers_lock:
                recovery_workers.discard(config["index"])

    def health_worker(config: dict) -> None:
        try:
            _maintain_standby(config)
        finally:
            with recovery_workers_lock:
                standby_health_workers.discard(config["index"])

    settings = _recovery_settings()
    now = time.time()
    for config in configs:
        index = config["index"]
        with recovery_workers_lock:
            if index in recovery_workers or index in standby_health_workers:
                continue
            repair = egress_repair_store.get(f"standby:{index}")
            if repair.get("status") == "manual_required":
                if repair.get("error_code") == "recovery_budget_exhausted":
                    facts = capacity.read_host_facts()
                    if facts.memory_available_bytes >= 96 * 1024 * 1024 and egress_repair_store.reevaluate_budget_exhausted(
                        f"standby:{index}",
                        cooldown_seconds=settings["recoveryBudgetSeconds"],
                    ):
                        recovery_event(config["target"], "budget_reevaluated", reason="recovery_budget_exhausted")
                        repair = egress_repair_store.get(f"standby:{index}")
                    else:
                        _resume_waiting_target(config)
                        continue
                else:
                    _resume_waiting_target(config)
                    continue
            if repair.get("next_attempt_at", 0) > now:
                continue
            with dedicated_standby_lock:
                runtime = dedicated_standbys.get(index, {})
                process = runtime.get("process")
                alive = process is not None and process.poll() is None
            if alive:
                if now - standby_last_health_check.get(index, 0) < settings["standbyIntervalSeconds"]:
                    _resume_waiting_target(config)
                    continue
                # 轻量健康检查独立于慢拨号并发上限，避免单次 25s 拨号阻塞全部健康备用巡检
                if len(standby_health_workers) >= 2:
                    continue
                standby_health_workers.add(index)
                try:
                    threading.Thread(target=health_worker, args=(config,), daemon=True).start()
                except Exception:
                    standby_health_workers.discard(index)
                    raise
                continue
            if len(recovery_workers) >= settings["maxConcurrentDials"]:
                continue
            recovery_workers.add(index)
            try:
                threading.Thread(target=dial_worker, args=(config,), daemon=True).start()
            except Exception:
                recovery_workers.discard(index)
                raise

    _maybe_schedule_favorite_standby_upgrade(configs, settings, now)


def _standby_strict_favorite_candidate(index: int, config: dict[str, Any]) -> dict[str, Any] | None:
    """严格同策略匹配可用的收藏节点：不跨国、不降级、不冲突、不在冷却期。"""
    target = str(config.get("target") or "")
    profile = _standby_target_profile(target)
    desired_country = str(profile.get("country") or "").strip().upper()
    desired_proxy_type = str(profile.get("proxy_type") or "").strip().lower()
    if not desired_country:
        return None
    used = reserved_slot_candidate_ids() | main_reserved_candidate_ids() | dedicated_standby_candidate_ids()
    used_ips = candidate_ip_identities(used)
    now = time.time()
    cooldowns = egress_repair_store.active_cooldowns(f"standby:{index}")
    strict_settings = dict(_recovery_settings())
    strict_settings["allowCrossCountry"] = False
    strict_settings["allowDatacenter"] = desired_proxy_type != "residential"

    fav_candidates = []
    for node in read_nodes():
        nid = str(node.get("id") or "").strip()
        if (
            node.get("probe_status") != "available"
            or not node.get("config_text")
            or not nid
            or nid in used
            or candidate_ip_identity(node) in used_ips
            or not favorite_store.is_favorite(node)
        ):
            continue
        if slot_bad_nodes.get(nid, 0) > now or cooldowns.get(nid, 0) > now:
            continue
        if str(node.get("country_short") or "").strip().upper() != desired_country:
            continue
        if desired_proxy_type == "residential" and not recovery_policy.residential(node):
            continue
        fav_candidates.append(node)
    if not fav_candidates:
        return None
    ranked = recovery_policy.rank_candidates(
        fav_candidates, desired_country, strict_settings, now, favorite_matcher=favorite_store.is_favorite
    )
    return ranked[0] if ranked else None


def _maybe_schedule_favorite_standby_upgrade(
    configs: list[dict[str, Any]], settings: dict[str, Any], now: float
) -> bool:
    """扩展 2B（带 4 条 512 MiB 保守护栏）：将刚上线的同策略收藏节点串行先建后拆占位到非收藏热备。"""
    global last_favorite_standby_upgrade_at
    if not settings.get("autoPromoteFavoriteStandby", True):
        return False
    if favorite_store.count() == 0:
        return False
    # 护栏 1：512 MiB 内存与负载余量充足，且无任何恢复/拨号/主切换/等待接管任务
    if now - last_favorite_standby_upgrade_at < FAVORITE_STANDBY_GLOBAL_INTERVAL_SECONDS:
        return False
    facts = capacity.read_host_facts()
    if facts.memory_available_bytes < FAVORITE_STANDBY_MIN_FREE_BYTES:
        return False
    if facts.load1 > max(1.5, float(facts.cpu_count) * 1.5):
        return False
    if not main_mutation_allowed():
        return False
    with recovery_workers_lock:
        if recovery_workers or standby_health_workers:
            return False
    if any(egress_repair_store.get(str(c.get("target") or "")).get("status") == "waiting_standby" for c in configs):
        return False

    for config in configs:
        index = int(config["index"])
        target = str(config.get("target") or "")
        if not target or not _standby_enabled(config):
            continue
        # 护栏 2：尊重人工锁定热备与已占位收藏的热备
        with standby_manual_pins_lock:
            if index in standby_manual_pins:
                continue
        # 护栏 4：单热备位 30 分钟防抖冷却
        if now - standby_favorite_replace_cooldown.get(index, 0.0) < FAVORITE_STANDBY_COOLDOWN_SECONDS:
            continue
        with dedicated_standby_lock:
            runtime = dict(dedicated_standbys.get(index) or {})
        proc = runtime.get("process")
        if proc is None or proc.poll() is not None or not runtime.get("egress_ok"):
            continue
        if favorite_store.is_favorite(runtime):
            continue
        # 护栏 3：严格同国家同类型策略匹配，绝不降级
        candidate = _standby_strict_favorite_candidate(index, config)
        if candidate is None:
            continue

        candidate_id = str(candidate.get("id") or "").strip()
        with recovery_workers_lock:
            if index in recovery_workers or recovery_workers:
                return False
            recovery_workers.add(index)
        last_favorite_standby_upgrade_at = now
        standby_favorite_replace_cooldown[index] = now

        def _upgrade_worker(sb_index: int = index, sb_target: str = target, cand_id: str = candidate_id, cand: dict[str, Any] = candidate) -> None:
            op_lock = standby_operation_lock(sb_index)
            acquired = op_lock.acquire(blocking=False)
            try:
                if not acquired:
                    return
                recovery_event(sb_target, "favorite_standby_upgrade_started", country=cand.get("country_short"))
                if bring_up_dedicated_standby(sb_index, cand):
                    egress_repair_store.mark_healthy(f"standby:{sb_index}", cand_id)
                    write_dedicated_standby_state()
                    recovery_event(sb_target, "favorite_standby_upgraded", country=cand.get("country_short"))
                    log_to_json("INFO", "Standby", f"已通过先建后拆将收藏节点 {cand_id} 提前占位至专属热备 {sb_index + 1}")
                else:
                    egress_repair_store.cool_candidate(
                        f"standby:{sb_index}", cand_id, _recovery_settings()["candidateCooldownSeconds"],
                        scope="node_global", reason="favorite_standby_upgrade_failed",
                    )
                    recovery_event(sb_target, "favorite_standby_upgrade_failed", country=cand.get("country_short"), reason="candidate_validation_failed")
            finally:
                if acquired:
                    op_lock.release()
                with recovery_workers_lock:
                    recovery_workers.discard(sb_index)

        try:
            threading.Thread(target=_upgrade_worker, daemon=True).start()
            return True
        except Exception:
            with recovery_workers_lock:
                recovery_workers.discard(index)
            return False
    return False


def retry_dedicated_standby(index: int) -> dict[str, Any]:
    config = next((row for row in dedicated_standby_config_snapshot() if row["index"] == index), None)
    if not config:
        return {"ok": False, "error_code": "invalid_request"}
    operation_lock = standby_operation_lock(index)
    if not operation_lock.acquire(blocking=False):
        return {"ok": False, "error_code": "operation_busy"}
    try:
        with standby_manual_pins_lock:
            standby_manual_pins.discard(index)
        egress_repair_store.clear(f"standby:{index}")
        target = config["target"]
        pending = egress_repair_store.get(target)
        if pending.get("status") == "manual_required":
            egress_repair_store.clear(target)
            egress_repair_store.wait_for_standby(target, str(pending.get("failed_candidate_id") or ""), str(pending.get("country") or ""))
        recovery_event(target, "manual_retry")
    finally:
        operation_lock.release()
    maintain_dedicated_standbys_once()
    return {"ok": True}


def dedicated_standby_loop() -> None:
    global last_dedicated_standby_heartbeat
    time.sleep(10)
    while True:
        last_dedicated_standby_heartbeat = time.time()
        try:
            maintain_dedicated_standbys_once()
        except Exception:
            recovery_event("scheduler", "failed", reason="recovery_internal_error")
        time.sleep(1)


def _healthy_dedicated_standby_index(target: str) -> int | None:
    for config in dedicated_standby_config_snapshot():
        index = config["index"]
        if config["target"] != target:
            continue
        with dedicated_standby_lock:
            runtime = dict(dedicated_standbys.get(index) or {})
        process = runtime.get("process")
        if process is None or process.poll() is not None:
            continue
        if not ensure_policy_routing(standby_device(index), standby_table(index)):
            continue
        # A standby is promoted during a live failure.  Its policy route can
        # still be settling for a short time after OpenVPN reports ready, so a
        # single probe would incorrectly discard a usable standby and leave
        # the target waiting forever.  Use the same bounded confirmation for
        # main and ordinary exits before declaring the standby unusable.
        ok, exit_ip = False, ""
        for validation_attempt in range(3):
            ok, exit_ip = check_slot_egress(standby_port(index))
            if ok:
                break
            if validation_attempt < 2:
                time.sleep(1)
        if not ok:
            with dedicated_standby_lock:
                current = dedicated_standbys.get(index)
                if current is not None:
                    current.update(egress_ok=False, exit_ip="", checked_at=time.time(), status="degraded")
            continue
        with dedicated_standby_lock:
            current = dedicated_standbys.get(index)
            if current is not None:
                current["egress_ok"] = True
                current["exit_ip"] = exit_ip
                current["checked_at"] = time.time()
        return index
    return None


def release_unhealthy_target_standbys(target: str) -> None:
    """Release swapped target resources before falling back to a cold repair."""
    for config in dedicated_standby_config_snapshot():
        index = config["index"]
        if config["target"] != target:
            continue
        operation_lock = standby_operation_lock(index)
        if not operation_lock.acquire(blocking=False):
            continue
        try:
            tear_down_dedicated_standby(index)
            with dedicated_standby_lock:
                dedicated_standby_resources.pop(index, None)
            egress_repair_store.clear(f"standby:{index}")
        finally:
            operation_lock.release()


def promote_dedicated_standby_to_slot(slot: int) -> bool:
    slot_lock = slot_operation_lock(slot)
    if not slot_lock.acquire(blocking=False):
        return False
    try:
        index = _healthy_dedicated_standby_index(f"slot:{slot}")
        if index is None:
            return False
        operation_lock = standby_operation_lock(index)
        if not operation_lock.acquire(blocking=False):
            return False
        try:
            with exit_slots_lock:
                previous_target = dict(exit_slots.get(slot) or {})
                desired_country = str(
                    previous_target.get("desired_country")
                    or per_slot_country(slot)
                    or previous_target.get("country_short")
                    or ""
                ).strip().upper()
                desired_proxy_type = normalize_proxy_type(
                    previous_target.get("desired_proxy_type")
                    or per_slot_type(slot)
                    or previous_target.get("ip_type")
                )
            released_device = str(previous_target.get("device") or slot_device(slot))
            released_table = parse_int(previous_target.get("table")) or slot_table(slot)
            runtime = tear_down_dedicated_standby(index, keep_tunnel=True, wait_for_proxy=False)
            process = runtime.get("process")
            if process is None or process.poll() is not None:
                return False
            tear_down_slot(slot, stop_proxy=False)
            runtime["config_path"] = detach_promoted_standby_config(index, runtime, f"slot-{slot}")
            with dedicated_standby_lock:
                dedicated_standby_resources[index] = {
                    "device": released_device,
                    "table": released_table,
                }
            running_country = str(runtime.get("country_short") or "").strip().upper()
            running_proxy_type = normalize_proxy_type(runtime.get("proxy_type"))
            fallback_reasons: list[str] = []
            if desired_country and running_country and desired_country != running_country:
                fallback_reasons.append("cross_country_fallback")
            if desired_proxy_type == "residential" and running_proxy_type and running_proxy_type != "residential":
                fallback_reasons.append("datacenter_fallback")
            fallback_active = bool(fallback_reasons)
            now = time.time()
            promoted_device = str(runtime.get("device") or "")
            with exit_slots_lock:
                exit_slots[slot] = {
                    "slot": slot,
                    "device": promoted_device,
                    "table": runtime.get("table"),
                    "port": slot_port(slot),
                    "node_id": runtime.get("node_id"),
                    "country": runtime.get("country"),
                    "country_short": running_country,
                    "ip": runtime.get("candidate_ip"),
                    "ip_type": runtime.get("proxy_type"),
                    "desired_country": desired_country or running_country,
                    "desired_proxy_type": desired_proxy_type or running_proxy_type,
                    "fallback_active": fallback_active,
                    "fallback_reason": ",".join(fallback_reasons),
                    "fallback_since": now if fallback_active else 0.0,
                    "location": "",
                    "owner": "",
                    "latency_ms": parse_int(runtime.get("latency_ms")) or 0,
                    "process": process,
                    "status": "checking",
                    "since": now,
                    "message": "正在验证已切换的专属备用链路",
                    "config_path": runtime.get("config_path"),
                    "egress_ok": False,
                    "exit_ip": "",
                    "egress_checked_at": 0.0,
                }
            ensure_slot_proxy(slot, promoted_device)
            # 必须实测正式槽位 SOCKS 链路通过后才能标记健康与更新真实延迟
            ok, exit_ip, measured_ms = False, "", 0
            for attempt in range(3):
                t0 = time.monotonic()
                ok, exit_ip = check_slot_egress(slot_port(slot))
                if ok:
                    measured_ms = max(1, int((time.monotonic() - t0) * 1000))
                    break
                if attempt < 2:
                    time.sleep(0.5)
            if not ok:
                log_to_json(
                    "WARNING",
                    "Standby",
                    f"出口位 {slot} 提升专属备用 {index + 1} 后 SOCKS 实测失败，回收本次提升",
                )
                tear_down_slot(slot, stop_proxy=False)
                egress_repair_store.clear(f"standby:{index}")
                write_slots_state()
                write_dedicated_standby_state()
                return False

            final_latency = parse_int(runtime.get("latency_ms")) or measured_ms
            with exit_slots_lock:
                current_slot = exit_slots.get(slot)
                if current_slot is not None:
                    current_slot.update({
                        "status": "up",
                        "egress_ok": True,
                        "exit_ip": exit_ip or str(runtime.get("exit_ip") or ""),
                        "latency_ms": final_latency,
                        "egress_checked_at": time.time(),
                        "message": "已切换到专属备用（降级兜底中）" if fallback_active else "已切换到专属备用",
                    })
            node_id = str(runtime.get("node_id") or "")
            set_slot_pin(slot, "")
            # 仅在用户未配置期望策略时才写入；兜底降级时保留用户原始期望国家与类型
            if not desired_country and running_country:
                set_slot_country(slot, running_country)
            if not desired_proxy_type and running_proxy_type:
                set_slot_type(slot, running_proxy_type)
            egress_repair_store.mark_healthy(f"slot:{slot}", node_id)
            egress_repair_store.clear(f"standby:{index}")
            write_slots_state()
            write_dedicated_standby_state()
            threading.Thread(target=maintain_dedicated_standbys_once, daemon=True).start()
            log_to_json("INFO", "Standby", f"出口位 {slot} 已提升专属备用 {index + 1}")
            return True
        finally:
            operation_lock.release()
    finally:
        slot_lock.release()


def promote_dedicated_standby_to_main() -> bool:
    global active_openvpn_process, active_openvpn_node_id
    global active_openvpn_identity
    global active_openvpn_device, active_openvpn_table, active_openvpn_config_path
    index = _healthy_dedicated_standby_index("main")
    if index is None:
        return False
    operation_lock = standby_operation_lock(index)
    if not operation_lock.acquire(blocking=False):
        return False
    try:
        released_device = current_main_device()
        released_table = current_main_table()
        runtime = tear_down_dedicated_standby(index, keep_tunnel=True, wait_for_proxy=False)
        process = runtime.get("process")
        if process is None or process.poll() is not None:
            return False
        stop_active_openvpn()
        runtime["config_path"] = detach_promoted_standby_config(index, runtime, "main")
        with dedicated_standby_lock:
            dedicated_standby_resources[index] = {
                "device": released_device,
                "table": released_table,
            }
        node_id = str(runtime.get("node_id") or "")
        with lock:
            active_openvpn_process = process
            active_openvpn_node_id = node_id
            active_openvpn_identity = {
                "id": node_id, "country_short": runtime.get("country_short", ""),
                "country": runtime.get("country", ""), "ip_type": runtime.get("proxy_type", ""),
            }
            active_openvpn_device = str(runtime.get("device") or standby_device(index))
            active_openvpn_table = parse_int(runtime.get("table")) or standby_table(index)
            active_openvpn_config_path = str(runtime.get("config_path") or "")
            nodes = read_nodes()
            for node in nodes:
                node["active"] = str(node.get("id") or "") == node_id
            write_json(NODES_FILE, sort_all_nodes(nodes))
        reset_main_proxy_connections()
        # The promoted tunnel has just changed policy routing and the local
        # proxy may need one or two event-loop ticks before it can serve a
        # request. A single immediate probe used to tear down a valid standby
        # on a transient race and leave the main connection waiting forever.
        validation: dict[str, Any] = {"ok": False}
        for validation_attempt in range(3):
            validation = check_proxy_health()
            if validation.get("ok"):
                break
            if validation_attempt < 2:
                time.sleep(1)
        if not validation.get("ok"):
            log_to_json(
                "WARNING",
                "Standby",
                f"主连接专属备用提升后连续验证失败，准备回收本次提升: "
                f"{validation.get('error') or 'unknown'}",
            )
            stop_active_openvpn()
            return False
        set_state(
            active_openvpn_node_id=node_id,
            proxy_ok=True,
            proxy_ip=validation.get("ip", ""),
            proxy_latency_ms=validation.get("latency_ms", 0),
            proxy_error="",
            last_check_message="主连接已切换到专属备用",
        )
        egress_repair_store.mark_healthy("main", node_id)
        egress_repair_store.clear(f"standby:{index}")
        write_dedicated_standby_state()
        threading.Thread(target=maintain_dedicated_standbys_once, daemon=True).start()
        log_to_json("INFO", "Standby", f"主连接已提升专属备用 {index + 1}")
        return True
    finally:
        operation_lock.release()


def manual_promote_dedicated_standby(index: int, *, swap: bool = False) -> dict[str, Any]:
    """手动提前将已就绪的专属热备切换为正式出口（支持主连接与普通出口位，支持零拨号互换 Swap）。

    安全边界：
    1. 切换前先复检热备自身真实出网；若热备已失效则原健康出口零中断。
    2. 保留原健康隧道直至正式代理链路实测通过；若正式链路失败则原子回滚到原隧道。
    3. swap=True 且原出口健康时，直接将原健康隧道降级为专属热备（零额外拨号、无内存峰值）。
    4. swap=False 时，旧健康隧道走有界连接排空后安全释放，并异步补齐新热备。
    """
    global active_openvpn_process, active_openvpn_node_id
    global active_openvpn_identity
    global active_openvpn_device, active_openvpn_table, active_openvpn_config_path

    if index not in standby_target_indices():
        return {"ok": False, "error_code": "invalid_request"}
    config = next((row for row in dedicated_standby_config_snapshot() if row["index"] == index), None)
    if not config or not config.get("target"):
        return {"ok": False, "error_code": "standby_disabled"}
    target = str(config["target"])

    if target == "main":
        if not main_mutation_allowed():
            return {"ok": False, "error_code": "operation_busy"}
        if not _acquire_runtime_mutation(assignment_action=False):
            return {"ok": False, "error_code": "operation_busy"}
        try:
            op_lock = standby_operation_lock(index)
            if not op_lock.acquire(blocking=False):
                return {"ok": False, "error_code": "operation_busy"}
            try:
                with dedicated_standby_lock:
                    sb_rt = dict(dedicated_standbys.get(index) or {})
                sb_proc = sb_rt.get("process")
                if sb_proc is None or sb_proc.poll() is not None or not sb_rt.get("egress_ok"):
                    return {"ok": False, "error_code": "standby_not_ready"}
                sb_dev = str(sb_rt.get("device") or standby_device(index))
                sb_table = parse_int(sb_rt.get("table")) or standby_table(index)
                if not ensure_policy_routing(sb_dev, sb_table):
                    return {"ok": False, "error_code": "standby_unhealthy", "preserved_previous": True}
                # Step 1: 切换前强制复检热备自身真实出口，绝不把失活热备切上主连接
                pre_ok, pre_ip = check_interface_exit_ip(sb_dev, timeout=6)
                if not pre_ok:
                    with dedicated_standby_lock:
                        cur = dedicated_standbys.get(index)
                        if cur is not None:
                            cur.update(egress_ok=False, exit_ip="", checked_at=time.time(), status="degraded")
                    write_dedicated_standby_state()
                    threading.Thread(target=maintain_dedicated_standbys_once, daemon=True).start()
                    recovery_event("main", "manual_standby_promote_rejected", reason="standby_unhealthy")
                    return {"ok": False, "error_code": "standby_unhealthy", "preserved_previous": True}

                # Step 2: 备份当前主连接运行态（暂不销毁，以便失败时原子回滚）
                cur_state = get_state()
                with lock:
                    prev_proc = active_openvpn_process
                    prev_node_id = str(active_openvpn_node_id or "")
                    prev_identity = dict(active_openvpn_identity or {})
                    prev_dev = str(active_openvpn_device or "tun0")
                    prev_table = int(active_openvpn_table or 100)
                    prev_cfg = str(active_openvpn_config_path or "")
                    prev_exit_ip = str(cur_state.get("proxy_ip") or "")
                    prev_ok_flag = bool(cur_state.get("proxy_ok"))
                prev_healthy = bool(prev_proc is not None and prev_proc.poll() is None and prev_node_id and prev_ok_flag)
                can_swap = bool(swap and prev_healthy)

                # 从热备表摘出隧道（不杀进程）
                with dedicated_standby_lock:
                    promoted_rt = dedicated_standbys.pop(index, None) or dict(sb_rt)
                promoted_cfg = detach_promoted_standby_config(index, promoted_rt, "main")
                new_node_id = str(promoted_rt.get("node_id") or "")

                with lock:
                    active_openvpn_process = sb_proc
                    active_openvpn_node_id = new_node_id
                    active_openvpn_identity = {
                        "id": new_node_id,
                        "country_short": promoted_rt.get("country_short", ""),
                        "country": promoted_rt.get("country", ""),
                        "ip_type": promoted_rt.get("proxy_type", ""),
                    }
                    active_openvpn_device = sb_dev
                    active_openvpn_table = sb_table
                    active_openvpn_config_path = promoted_cfg
                reset_main_proxy_connections()

                # Step 3: 实测正式主代理链路；失败则原子切回原健康主隧道
                validation: dict[str, Any] = {"ok": False}
                for attempt in range(2):
                    validation = check_proxy_health()
                    if validation.get("ok"):
                        break
                    if attempt == 0:
                        time.sleep(0.5)
                if not validation.get("ok"):
                    with lock:
                        active_openvpn_process = prev_proc
                        active_openvpn_node_id = prev_node_id
                        active_openvpn_identity = prev_identity
                        active_openvpn_device = prev_dev
                        active_openvpn_table = prev_table
                        active_openvpn_config_path = prev_cfg
                    reset_main_proxy_connections()
                    _cleanup_staged_tunnel(sb_proc, sb_table, promoted_cfg)
                    egress_repair_store.clear(f"standby:{index}")
                    write_dedicated_standby_state()
                    threading.Thread(target=maintain_dedicated_standbys_once, daemon=True).start()
                    recovery_event("main", "manual_standby_promote_failed", reason="standby_promote_failed")
                    return {"ok": False, "error_code": "standby_promote_failed", "preserved_previous": prev_healthy}

                # Step 4: 正式主代理已切通，处置旧主连接（互换 Swap 或清理并补齐新热备）
                final_exit_ip = str(validation.get("ip") or pre_ip or promoted_rt.get("exit_ip") or "")
                now_ts = time.time()
                cached_prev = None
                with lock:
                    nodes = read_nodes()
                    for n in nodes:
                        nid = str(n.get("id") or "")
                        n["active"] = nid == new_node_id
                        if prev_node_id and nid == prev_node_id:
                            cached_prev = dict(n)
                    write_json(NODES_FILE, sort_all_nodes(nodes))
                set_state(
                    active_openvpn_node_id=new_node_id,
                    proxy_ok=True,
                    proxy_ip=final_exit_ip,
                    proxy_latency_ms=int(validation.get("latency_ms") or 0),
                    proxy_error="",
                    last_check_at=now_ts,
                    last_check_message="已手动切换至专属热备" + ("（并互换原节点为热备）" if can_swap else ""),
                )
                with standby_manual_pins_lock:
                    standby_manual_pins.discard(index)
                egress_repair_store.mark_healthy("main", new_node_id)

                if can_swap:
                    prev_candidate_ip = str((cached_prev or {}).get("ip") or prev_identity.get("ip") or prev_exit_ip)
                    prev_country = str(prev_identity.get("country") or (cached_prev or {}).get("country") or "")
                    prev_country_short = str(
                        prev_identity.get("country_short") or (cached_prev or {}).get("country_short") or ""
                    ).upper()
                    prev_proxy_type = normalize_proxy_type(
                        prev_identity.get("ip_type") or (cached_prev or {}).get("ip_type")
                    )
                    prev_latency = parse_int(cur_state.get("proxy_latency_ms")) or parse_int((cached_prev or {}).get("latency_ms"))
                    swapped_rt = {
                        "index": index,
                        "device": prev_dev,
                        "table": prev_table,
                        "port": standby_port(index),
                        "node_id": prev_node_id,
                        "country": prev_country,
                        "country_short": prev_country_short,
                        "proxy_type": prev_proxy_type,
                        "candidate_ip": prev_candidate_ip,
                        "latency_ms": prev_latency,
                        "process": prev_proc,
                        "config_path": prev_cfg,
                        "status": "ready",
                        "egress_ok": True,
                        "exit_ip": prev_exit_ip,
                        "checked_at": now_ts,
                    }
                    with dedicated_standby_lock:
                        dedicated_standbys[index] = swapped_rt
                        dedicated_standby_resources[index] = {"device": prev_dev, "table": prev_table}
                    dedicated_standby_fail_counts[index] = 0
                    standby_last_health_check[index] = time.time()
                    ensure_dedicated_standby_proxy(index)
                    egress_repair_store.mark_healthy(f"standby:{index}", prev_node_id)
                    standby_favorite_replace_cooldown[index] = time.time()
                    recovery_event("main", "manual_standby_swapped", country=promoted_rt.get("country_short"))
                else:
                    with dedicated_standby_lock:
                        dedicated_standby_resources[index] = {"device": prev_dev, "table": prev_table}
                    _cleanup_staged_tunnel(prev_proc, prev_table, prev_cfg)
                    egress_repair_store.clear(f"standby:{index}")
                    recovery_event("main", "manual_standby_promoted", country=promoted_rt.get("country_short"))
                    threading.Thread(target=maintain_dedicated_standbys_once, daemon=True).start()

                write_dedicated_standby_state()
                log_to_json("INFO", "Standby", f"主连接已手动切换至专属备用 {index + 1} (swap={can_swap})")
                return {
                    "ok": True,
                    "target": "main",
                    "swapped": can_swap,
                    "node_id": new_node_id,
                    "exit_ip": final_exit_ip,
                    "country": str(promoted_rt.get("country_short") or "").upper(),
                    "proxy_type": normalize_proxy_type(promoted_rt.get("proxy_type")),
                }
            finally:
                op_lock.release()
        finally:
            _release_runtime_mutation()

    # 普通出口位 slot:i
    if not target.startswith("slot:"):
        return {"ok": False, "error_code": "invalid_request"}
    try:
        slot = int(target.split(":", 1)[1])
    except ValueError:
        return {"ok": False, "error_code": "invalid_request"}

    slot_lock = slot_operation_lock(slot)
    if not slot_lock.acquire(blocking=False):
        return {"ok": False, "error_code": "operation_busy"}
    try:
        op_lock = standby_operation_lock(index)
        if not op_lock.acquire(blocking=False):
            return {"ok": False, "error_code": "operation_busy"}
        try:
            with dedicated_standby_lock:
                sb_rt = dict(dedicated_standbys.get(index) or {})
            sb_proc = sb_rt.get("process")
            if sb_proc is None or sb_proc.poll() is not None or not sb_rt.get("egress_ok"):
                return {"ok": False, "error_code": "standby_not_ready"}
            sb_dev = str(sb_rt.get("device") or standby_device(index))
            sb_table = parse_int(sb_rt.get("table")) or standby_table(index)
            if not ensure_policy_routing(sb_dev, sb_table):
                return {"ok": False, "error_code": "standby_unhealthy", "preserved_previous": True}
            # Step 1: 切换前强制复检热备自身真实出口
            pre_ok, pre_ip = check_interface_exit_ip(sb_dev, timeout=6)
            if not pre_ok:
                with dedicated_standby_lock:
                    cur = dedicated_standbys.get(index)
                    if cur is not None:
                        cur.update(egress_ok=False, exit_ip="", checked_at=time.time(), status="degraded")
                write_dedicated_standby_state()
                threading.Thread(target=maintain_dedicated_standbys_once, daemon=True).start()
                recovery_event(target, "manual_standby_promote_rejected", reason="standby_unhealthy")
                return {"ok": False, "error_code": "standby_unhealthy", "preserved_previous": True}

            # Step 2: 快照旧出口（暂不拆毁，支持失败回滚与优雅排空/互换）
            with exit_slots_lock:
                old_slot = dict(exit_slots.get(slot) or {})
                registry = exit_slot_proxy_registries.get(slot)
                old_gen = registry.current_generation if registry is not None else 0
            old_proc = old_slot.get("process")
            old_healthy = bool(
                old_proc is not None
                and old_proc.poll() is None
                and old_slot.get("status") == "up"
                and old_slot.get("egress_ok") is not False
            )
            can_swap = bool(swap and old_healthy)
            desired_country = str(
                old_slot.get("desired_country")
                or per_slot_country(slot)
                or old_slot.get("country_short")
                or ""
            ).strip().upper()
            desired_proxy_type = normalize_proxy_type(
                old_slot.get("desired_proxy_type")
                or per_slot_type(slot)
                or old_slot.get("ip_type")
            )
            released_device = str(old_slot.get("device") or slot_device(slot))
            released_table = parse_int(old_slot.get("table")) or slot_table(slot)

            with dedicated_standby_lock:
                promoted_rt = dedicated_standbys.pop(index, None) or dict(sb_rt)
            promoted_cfg = detach_promoted_standby_config(index, promoted_rt, f"slot-{slot}")
            running_country = str(promoted_rt.get("country_short") or "").strip().upper()
            running_proxy_type = normalize_proxy_type(promoted_rt.get("proxy_type"))
            fallback_reasons: list[str] = []
            if desired_country and running_country and desired_country != running_country:
                fallback_reasons.append("cross_country_fallback")
            if desired_proxy_type == "residential" and running_proxy_type and running_proxy_type != "residential":
                fallback_reasons.append("datacenter_fallback")
            fallback_active = bool(fallback_reasons)
            now = time.time()
            new_node_id = str(promoted_rt.get("node_id") or "")

            promoted_location = str(promoted_rt.get("location") or "")
            promoted_owner = str(promoted_rt.get("owner") or "")
            if (not promoted_location or not promoted_owner) and new_node_id:
                cached_promoted = next(
                    (n for n in read_nodes() if str(n.get("id") or "").strip() == new_node_id),
                    None,
                )
                if cached_promoted:
                    promoted_location = promoted_location or str(cached_promoted.get("location") or "")
                    promoted_owner = promoted_owner or str(cached_promoted.get("owner") or "")

            with exit_slots_lock:
                exit_slots[slot] = {
                    "slot": slot,
                    "device": sb_dev,
                    "table": sb_table,
                    "port": slot_port(slot),
                    "node_id": new_node_id,
                    "country": promoted_rt.get("country"),
                    "country_short": running_country,
                    "ip": promoted_rt.get("candidate_ip"),
                    "ip_type": promoted_rt.get("proxy_type"),
                    "desired_country": desired_country or running_country,
                    "desired_proxy_type": desired_proxy_type or running_proxy_type,
                    "fallback_active": fallback_active,
                    "fallback_reason": ",".join(fallback_reasons),
                    "fallback_since": now if fallback_active else 0.0,
                    "location": promoted_location,
                    "owner": promoted_owner,
                    "latency_ms": parse_int(promoted_rt.get("latency_ms")) or 0,
                    "process": sb_proc,
                    "status": "checking",
                    "since": now,
                    "message": "正在验证手动切换的专属热备链路",
                    "config_path": promoted_cfg,
                    "egress_ok": False,
                    "exit_ip": "",
                    "egress_checked_at": 0.0,
                }
            # 0ms 动态设备切换（不关闭 127.0.0.1:17928+i 监听）
            ensure_slot_proxy(slot, sb_dev)

            # Step 3: 实测正式槽位 SOCKS 链路；失败则原子切回原健康出口
            socks_ok, socks_ip, measured_ms = False, "", 0
            for attempt in range(2):
                t0 = time.monotonic()
                socks_ok, socks_ip = check_slot_egress(slot_port(slot))
                if socks_ok:
                    measured_ms = max(1, int((time.monotonic() - t0) * 1000))
                    break
                if attempt == 0:
                    time.sleep(0.35)
            if not socks_ok:
                if old_healthy:
                    with exit_slots_lock:
                        exit_slots[slot] = old_slot
                    ensure_slot_proxy(slot, released_device)
                else:
                    tear_down_slot(slot, stop_proxy=False)
                _cleanup_staged_tunnel(sb_proc, sb_table, promoted_cfg)
                egress_repair_store.clear(f"standby:{index}")
                write_slots_state()
                write_dedicated_standby_state()
                threading.Thread(target=maintain_dedicated_standbys_once, daemon=True).start()
                recovery_event(target, "manual_standby_promote_failed", reason="standby_promote_failed")
                return {"ok": False, "error_code": "standby_promote_failed", "preserved_previous": old_healthy}

            # Step 4: 切换成功，持久化状态并处置旧出口（互换 Swap 或优雅排空后补热备）
            final_exit_ip = socks_ip or pre_ip or str(promoted_rt.get("exit_ip") or "")
            final_latency = parse_int(promoted_rt.get("latency_ms")) or measured_ms
            with exit_slots_lock:
                cur_slot = exit_slots.get(slot)
                if cur_slot is not None:
                    cur_slot.update({
                        "status": "up",
                        "egress_ok": True,
                        "exit_ip": final_exit_ip,
                        "latency_ms": final_latency,
                        "egress_checked_at": time.time(),
                        "message": "已手动切换至专属热备" + ("（已互换）" if can_swap else ""),
                    })
            set_slot_pin(slot, "")
            with standby_manual_pins_lock:
                standby_manual_pins.discard(index)
            egress_repair_store.mark_healthy(target, new_node_id)

            if can_swap:
                swapped_rt = {
                    "index": index,
                    "device": released_device,
                    "table": released_table,
                    "port": standby_port(index),
                    "node_id": str(old_slot.get("node_id") or ""),
                    "country": str(old_slot.get("country") or ""),
                    "country_short": str(old_slot.get("country_short") or "").upper(),
                    "proxy_type": normalize_proxy_type(old_slot.get("ip_type")),
                    "candidate_ip": str(old_slot.get("ip") or ""),
                    "location": str(old_slot.get("location") or ""),
                    "owner": str(old_slot.get("owner") or ""),
                    "latency_ms": parse_int(old_slot.get("latency_ms")) or 0,
                    "process": old_proc,
                    "config_path": str(old_slot.get("config_path") or ""),
                    "status": "ready",
                    "egress_ok": True,
                    "exit_ip": str(old_slot.get("exit_ip") or ""),
                    "checked_at": time.time(),
                }
                with dedicated_standby_lock:
                    dedicated_standbys[index] = swapped_rt
                    dedicated_standby_resources[index] = {"device": released_device, "table": released_table}
                dedicated_standby_fail_counts[index] = 0
                standby_last_health_check[index] = time.time()
                ensure_dedicated_standby_proxy(index)
                egress_repair_store.mark_healthy(f"standby:{index}", str(old_slot.get("node_id") or ""))
                standby_favorite_replace_cooldown[index] = time.time()
                recovery_event(target, "manual_standby_swapped", country=running_country)
            else:
                egress_repair_store.clear(f"standby:{index}")
                recovery_event(target, "manual_standby_promoted", country=running_country)

                def _drain_and_refill(reg=registry, gen=old_gen, prev=old_slot, sb_idx=index, r_dev=released_device, r_tbl=released_table, was_healthy=old_healthy) -> None:
                    if was_healthy and reg is not None:
                        reg.drain_generation(gen, timeout=12.0)
                    _cleanup_staged_tunnel(prev.get("process"), r_tbl if prev.get("process") else 0, prev.get("config_path"))
                    with dedicated_standby_lock:
                        dedicated_standby_resources[sb_idx] = {"device": r_dev, "table": r_tbl}
                    maintain_dedicated_standbys_once()

                threading.Thread(target=_drain_and_refill, daemon=True).start()

            write_slots_state()
            write_dedicated_standby_state()
            log_to_json("INFO", "Standby", f"出口位 {slot} 已手动切换至专属备用 {index + 1} (swap={can_swap})")
            return {
                "ok": True,
                "target": target,
                "swapped": can_swap,
                "node_id": new_node_id,
                "exit_ip": final_exit_ip,
                "country": running_country,
                "proxy_type": running_proxy_type,
            }
        finally:
            op_lock.release()
    finally:
        slot_lock.release()

def _slot_proxy_bound_device(i: int) -> str:
    with exit_slots_lock:
        bound = str(exit_slot_proxy_devices.get(i) or "")
        if bound:
            return bound
        slot = exit_slots.get(i) or {}
        return str(slot.get("device") or slot_device(i))


def ensure_slot_proxy(i: int, device: str | None = None, *, force_restart: bool = False) -> None:
    selected_device = str(device or runtime_slot_device(i))
    previous_stop = None
    previous_registry = None
    with exit_slots_lock:
        existing_stop = exit_slot_proxy_stops.get(i)
        if existing_stop is not None and not existing_stop.is_set() and not force_restart:
            previous_dev = exit_slot_proxy_devices.get(i)
            exit_slot_proxy_devices[i] = selected_device
            if previous_dev != selected_device:
                registry = exit_slot_proxy_registries.get(i)
                if registry is not None:
                    registry.advance_generation()
            return
        previous_stop = exit_slot_proxy_stops.pop(i, None)
        previous_registry = exit_slot_proxy_registries.pop(i, None)
        exit_slot_proxy_devices.pop(i, None)
    if previous_registry is not None:
        previous_registry.close_all()
    if previous_stop is not None:
        previous_stop.set()
        time.sleep(0.25)
    with exit_slots_lock:
        stop_ev = threading.Event()
        registry = proxy_server.ConnRegistry()
        exit_slot_proxy_stops[i] = stop_ev
        exit_slot_proxy_registries[i] = registry
        exit_slot_proxy_devices[i] = selected_device
    ready_event = threading.Event()
    threading.Thread(
        target=proxy_server.start_proxy_server,
        args=(
            SLOT_PROXY_HOST,
            slot_port(i),
            lambda slot_idx=i: _slot_proxy_bound_device(slot_idx),
            stop_ev,
            registry,
        ),
        kwargs={"ready_event": ready_event},
        daemon=True,
    ).start()
    ready_event.wait(timeout=3.0)

def bring_up_slot(i: int, node: dict[str, Any]) -> bool:
    main_assignment_thread.slot_candidate_failure_code = ""
    candidate_id = str(node.get("id") or "").strip()
    used = (
        main_reserved_candidate_ids()
        | reserved_slot_candidate_ids(exclude_slot=i)
    )
    if not reserve_candidate(candidate_id, used):
        return False
    try:
        return _bring_up_reserved_slot(i, node, candidate_id)
    finally:
        release_candidate_reservation(candidate_id)


def _bring_up_reserved_slot(i: int, node: dict[str, Any], candidate_id: str) -> bool:
    dev, table = _allocate_free_tunnel_resource(slot_device(i), slot_table(i))
    kill_unregistered_slot_openvpn_processes(i)
    cfg_path = slot_config_path(i)
    try:
        CONFIG_DIR.mkdir(exist_ok=True, parents=True)
        cfg_path.write_text(node.get("config_text") or "", encoding="utf-8")
    except Exception as e:
        print(f"[多出口] 槽位 {i} 写入配置失败: {e}", flush=True)
        return False

    extra = ["--setenv", SLOT_PROCESS_MARKER, str(i)]
    ok, message, process = run_openvpn_until_ready(
        str(cfg_path), keep_alive=True, route_nopull=True,
        timeout=OPENVPN_TEST_TIMEOUT_SECONDS, dev=dev, extra_args=extra,
        report_status=False,
    )
    if not ok or process is None:
        print(f"[多出口] 槽位 {i} 节点 {node.get('id')} 连接失败: {message}", flush=True)
        try:
            if cfg_path.exists():
                cfg_path.unlink()
        except Exception:
            pass
        failure_code = _candidate_dial_failure_code(message)
        if candidate_id and failure_code and mark_candidate_unavailable(
            candidate_id, failure_code
        ):
            main_assignment_thread.slot_candidate_failure_code = failure_code
        return False

    if not setup_policy_routing(dev, table):
        stop_process(process)
        cleanup_policy_routing(table)
        return False
    ensure_slot_proxy(i, dev)
    with exit_slots_lock:
        exit_slots[i] = {
            "slot": i, "device": dev, "table": table, "port": slot_port(i),
            "node_id": node.get("id"), "country": node.get("country"),
            "country_short": node.get("country_short"),
            "ip": node.get("ip") or node.get("remote_host"),
            "ip_type": node.get("ip_type"), "location": node.get("location"),
            "owner": node.get("owner"), "latency_ms": node.get("latency_ms"),
            "process": process, "status": "up", "since": time.time(), "message": "",
            "config_path": str(cfg_path),
            "egress_ok": False, "exit_ip": "", "egress_checked_at": 0.0,
        }
    _slot_egress_wake.set()
    print(f"[多出口] 槽位 {i} 已就绪: {node.get('country')} {node.get('ip')} -> 代理 127.0.0.1:{slot_port(i)} (设备 {dev})", flush=True)
    log_to_json("INFO", "MultiExit", f"槽位 {i} 就绪: {node.get('country')} {node.get('ip')} 端口 {slot_port(i)}")
    return True

def mark_slot_pending(i: int, reason: str) -> None:
    with exit_slots_lock:
        exit_slots[i] = {
            "slot": i, "device": slot_device(i), "table": slot_table(i), "port": slot_port(i),
            "node_id": "", "country": "", "country_short": "", "ip": "", "ip_type": "",
            "location": "", "owner": "", "latency_ms": 0,
            "process": None, "status": "pending", "since": time.time(), "message": reason,
        }

def mark_slot_paused(i: int) -> None:
    with exit_slots_lock:
        exit_slots[i] = {
            "slot": i, "device": slot_device(i), "table": slot_table(i), "port": slot_port(i),
            "node_id": "", "country": "", "country_short": "", "ip": "", "ip_type": "",
            "location": "", "owner": "", "latency_ms": 0,
            "process": None, "status": "paused", "since": time.time(), "message": "已手动停止",
        }


def mark_slot_disconnected(
    i: int,
    reason: str,
    *,
    candidate_id: str = "",
    country: str = "",
) -> None:
    """保留出口占位和故障身份，等待人工更换，不让监督器反复重试。"""
    with exit_slots_lock:
        previous = dict(exit_slots.get(i) or {})
        exit_slots[i] = {
            "slot": i,
            "device": slot_device(i),
            "table": slot_table(i),
            "port": slot_port(i),
            "node_id": str(candidate_id or previous.get("node_id") or ""),
            "country": str(previous.get("country") or ""),
            "country_short": str(country or previous.get("country_short") or "").upper(),
            "ip": str(previous.get("ip") or ""),
            "ip_type": str(previous.get("ip_type") or ""),
            "location": str(previous.get("location") or ""),
            "owner": str(previous.get("owner") or ""),
            "latency_ms": previous.get("latency_ms", 0),
            "process": None,
            "status": "disconnected",
            "since": time.time(),
            "message": reason,
            "egress_ok": False,
            "exit_ip": "",
        }

def tear_down_slot(i: int, stop_proxy: bool = True) -> None:
    with exit_slots_lock:
        slot = exit_slots.pop(i, None)
        stop_ev = exit_slot_proxy_stops.pop(i, None) if stop_proxy else None
        registry = exit_slot_proxy_registries.pop(i, None) if stop_proxy else exit_slot_proxy_registries.get(i)
        if stop_proxy:
            exit_slot_proxy_devices.pop(i, None)
    if registry is not None:
        closed = registry.close_all()
        if closed:
            print(f"[多出口] 槽位 {i} 切换前已重置 {closed} 条下游连接", flush=True)
    if slot and slot.get("process"):
        stop_process(slot["process"])
    cleanup_policy_routing(parse_int((slot or {}).get("table")) or slot_table(i))
    try:
        p = Path(str((slot or {}).get("config_path") or slot_config_path(i)))
        if p.exists():
            p.unlink()
    except Exception:
        pass
    if stop_proxy and stop_ev is not None:
        stop_ev.set()
        print(f"[多出口] 槽位 {i} 已拆除（含代理端口 {slot_port(i)}）", flush=True)

def slot_process_alive(i: int) -> bool:
    with exit_slots_lock:
        slot = exit_slots.get(i)
    if not slot:
        return False
    p = slot.get("process")
    return p is not None and p.poll() is None

def write_slots_state() -> None:
    country_map = get_slot_country_map()
    isp_map = get_slot_isp_map()
    with exit_slots_lock:
        snapshot = []
        for i in sorted(exit_slots.keys()):
            s = exit_slots[i]
            repair = egress_repair_store.get(f"slot:{i}")
            p = s.get("process")
            alive = p is not None and p.poll() is None
            snapshot.append({
                "slot": i, "device": s.get("device"), "port": s.get("port"),
                "node_id": s.get("node_id", ""), "country": s.get("country", ""),
                "country_short": s.get("country_short", ""), "ip": s.get("ip", ""),
                "ip_type": s.get("ip_type", ""), "location": s.get("location", ""),
                "owner": s.get("owner", ""), "latency_ms": s.get("latency_ms", 0),
                "status": "up" if alive else s.get("status", "down"),
                "message": s.get("message", ""), "since": s.get("since", 0),
                "country_filter": country_map.get(str(i), ""),
                "isp_filter": isp_map.get(str(i), ""),
                "exit_ip": s.get("exit_ip", ""),
                "egress_ok": s.get("egress_ok"),
                "repair_status": repair.get("status", ""),
                "auto_repair_attempted": int(repair.get("attempt_count") or 0) > 0,
                "last_error_code": repair.get("error_code", ""),
            })
    cfg = get_exit_slot_config()
    write_json(SLOTS_FILE, {
        "updated_at": time.time(), "desired_count": cfg["count"],
        "country": cfg["country"], "residential_only": cfg["residential_only"],
        "proxy_host": "127.0.0.1", "slots": snapshot,
    })

def build_3xui_outbounds() -> dict[str, Any]:
    with exit_slots_lock:
        live = [dict(s) for i, s in sorted(exit_slots.items())
                if s.get("process") is not None and s["process"].poll() is None]
    outbounds = []
    rules = []
    for s in live:
        tag = f"res-{s['slot']}-{(s.get('country_short') or 'XX').lower()}"
        outbounds.append({
            "tag": tag, "protocol": "socks",
            "settings": {"servers": [{"address": "127.0.0.1", "port": s["port"]}]},
        })
        rules.append({"type": "field", "inboundTag": [f"inbound-{s['slot']}"], "outboundTag": tag})
    return {
        "_note": "将 outbounds 合并进 3x-ui 的 Xray 配置；routing.rules 里的 inboundTag 改成你的实际 inbound 标签即可实现每入站走一个住宅出口。",
        "outbounds": outbounds,
        "routing": {"rules": rules},
    }

def supervise_exit_slots_once() -> None:
    # 非阻塞互斥：周期线程与 API 触发线程可能并发，避免对同一槽位重复拨号/累加路由规则
    if not exit_slots_supervise_lock.acquire(blocking=False):
        return
    try:
        active = set(get_active_slots())
        paused = get_paused_slots() & active

        with exit_slots_lock:
            known_indices = sorted(set(exit_slots.keys()) | set(exit_slot_proxy_stops.keys()))
        # 拆除已删除（不在启用列表）的槽位
        for i in known_indices:
            if i not in active:
                tear_down_slot(i, stop_proxy=True)

        for i in sorted(active):
            operation_lock = slot_operation_lock(i)
            if not operation_lock.acquire(blocking=False):
                continue
            try:
                if i in paused:
                    # 已停止：确保隧道+代理已拆除，并保留占位以便 UI 显示与端口预留
                    with exit_slots_lock:
                        has_runtime = (i in exit_slot_proxy_stops) or (
                            i in exit_slots and exit_slots[i].get("process") is not None)
                    if has_runtime:
                        tear_down_slot(i, stop_proxy=True)
                    mark_slot_paused(i)
                    continue
                # A live OpenVPN PID can outlive its TUN device.  Reap that
                # detached runtime before trusting slot_process_alive(); the
                # next branch will then run the normal repair path.
                kill_unregistered_slot_openvpn_processes(i)
                repair = egress_repair_store.get(f"slot:{i}")
                if repair.get("status") == "manual_required":
                    with exit_slots_lock:
                        current_status = str(exit_slots.get(i, {}).get("status") or "")
                    if current_status != "disconnected":
                        tear_down_slot(i, stop_proxy=False)
                        mark_slot_disconnected(
                            i,
                            "恢复预算已耗尽，等待人工重试或更换出口",
                            candidate_id=str(repair.get("failed_candidate_id") or ""),
                            country=str(repair.get("country") or ""),
                        )
                    continue
                if slot_process_alive(i):
                    continue
                with exit_slots_lock:
                    failed_runtime = dict(exit_slots.get(i) or {})
                if failed_runtime.get("node_id"):
                    repair_slot_once(i, failed_runtime, _lock_held=True)
                    continue
                if promote_initial_slot_standby(i):
                    continue
                tear_down_slot(i, stop_proxy=False)  # 清理死进程/路由，保留已分配的代理端口
                used = reserved_slot_candidate_ids(exclude_slot=i)
                node = pick_slot_node(i, used)
                if node:
                    if not bring_up_slot(i, node):
                        repair_slot_once(
                            i,
                            {
                                "node_id": node.get("id"),
                                "country": node.get("country_short"),
                            },
                            _lock_held=True,
                        )
                else:
                    scope = per_slot_country(i) or "不限地区"
                    mark_slot_pending(i, f"暂无满足类型/运营商限制且未被占用的节点（{scope}），等待节点池或专属备用补齐")
            finally:
                operation_lock.release()

        write_slots_state()
    finally:
        exit_slots_supervise_lock.release()

@_slot_mutation_guard({"ok": False, "error_code": "operation_busy"})
def switch_slot_node(i: int, lock_timeout: float = 0) -> dict[str, Any]:
    """手动为某槽位切换到另一个住宅节点（运营商/IP 质量不满意时重摇）。"""
    cfg = get_exit_slot_config()
    if i not in cfg["active"]:
        return {"ok": False, "error": f"槽位 #{i} 不存在"}
    if i in cfg["paused"]:
        return {"ok": False, "error": f"槽位 #{i} 已停止，请先启动再换 IP"}
    operation_lock = slot_operation_lock(i)
    acquired = (
        operation_lock.acquire(timeout=lock_timeout)
        if lock_timeout > 0
        else operation_lock.acquire(blocking=False)
    )
    if not acquired:
        return {"ok": False, "error": "供给器正忙，请稍后重试"}
    try:
        # 手动换 IP 视为放弃锁定，清除该槽 pin，确保按地区切到“不同”节点
        set_slot_pin(i, "")
        # 当前节点仍在 runtime 保留集合中，确保本次会切到不同 IP。
        used = reserved_slot_candidate_ids()
        proxy_type = per_slot_type(i)
        picks = select_slot_nodes(
            used, 1, per_slot_country(i), cfg["residential_only"] and not proxy_type,
            per_slot_isp(i), proxy_type,
        )
        if not picks:
            return {"ok": False, "error": "没有其他可用住宅节点可切换（可放宽地区/运营商过滤或稍后重试）"}
        tear_down_slot(i, stop_proxy=False)
        if bring_up_slot(i, picks[0]):
            egress_repair_store.mark_healthy(f"slot:{i}", str(picks[0].get("id") or ""))
            write_slots_state()
            return {"ok": True, "ip": picks[0].get("ip"), "country": picks[0].get("country")}
        failed_node_id = str(picks[0].get("id") or "")
        if failed_node_id:
            slot_bad_nodes[failed_node_id] = time.time() + SLOT_BAD_NODE_COOLDOWN
        mark_slot_pending(i, "手动切换后连接失败，待自动重试")
        write_slots_state()
        failure_code = str(
            getattr(main_assignment_thread, "slot_candidate_failure_code", "") or ""
        )
        return _candidate_failure_response(failure_code, "assign_failed")
    finally:
        operation_lock.release()

def _replace_healthy_slot_make_before_break(
    i: int,
    node: dict[str, Any],
    node_id: str,
    old_slot: dict[str, Any],
) -> dict[str, Any]:
    """先建后拆替换健康普通出口：新候选全链路验证通过前绝不中断旧出口。"""
    main_assignment_thread.slot_candidate_failure_code = ""
    facts = capacity.read_host_facts()
    if facts.memory_available_bytes < 96 * 1024 * 1024:
        recovery_event(f"slot:{i}", "resource_pressure", reason="mbb_deferred_low_memory")
        return {
            "ok": False,
            "error_code": "resource_pressure",
            "error": "可用内存不足，已推迟先建后拆替换以保护当前健康出口",
            "preserved_previous": True,
        }
    used = main_reserved_candidate_ids() | reserved_slot_candidate_ids(exclude_slot=i)
    if not reserve_candidate(node_id, used):
        return {"ok": False, "error_code": "candidate_in_use", "preserved_previous": True}
    temp_dev, temp_table = _allocate_free_tunnel_resource("", 0)
    temp_cfg = CONFIG_DIR / f".slot_{i}_mbb_{int(time.time() * 1000)}.ovpn"
    process = None
    try:
        try:
            CONFIG_DIR.mkdir(exist_ok=True, parents=True)
            temp_cfg.write_text(str(node.get("config_text") or ""), encoding="utf-8")
        except OSError as exc:
            return {"ok": False, "error": f"写入临时配置失败: {exc}", "error_code": "assign_failed", "preserved_previous": True}

        extra = ["--setenv", SLOT_PROCESS_MARKER, str(i)]
        ok, message, process = run_openvpn_until_ready(
            str(temp_cfg),
            keep_alive=True,
            route_nopull=True,
            timeout=OPENVPN_TEST_TIMEOUT_SECONDS,
            dev=temp_dev,
            extra_args=extra,
            report_status=False,
        )
        if not ok or process is None:
            _cleanup_staged_tunnel(process, 0, temp_cfg)
            failure_code = _candidate_dial_failure_code(message)
            if failure_code and mark_candidate_unavailable(node_id, failure_code):
                main_assignment_thread.slot_candidate_failure_code = failure_code
            resp = _candidate_failure_response(failure_code, "assign_failed")
            resp["preserved_previous"] = True
            return resp

        if not setup_policy_routing(temp_dev, temp_table):
            _cleanup_staged_tunnel(process, temp_table, temp_cfg)
            return {"ok": False, "error_code": "assign_failed", "preserved_previous": True}

        iface_ok, iface_ip = check_interface_exit_ip(temp_dev, timeout=6)
        if not iface_ok:
            mark_candidate_unavailable(node_id, "candidate_egress_failed")
            _cleanup_staged_tunnel(process, temp_table, temp_cfg)
            resp = _candidate_failure_response("candidate_egress_failed", "assign_failed")
            resp["preserved_previous"] = True
            return resp

        with exit_slots_lock:
            registry = exit_slot_proxy_registries.get(i)
            old_gen = registry.current_generation if registry is not None else 0
            exit_slots[i] = {
                "slot": i,
                "device": temp_dev,
                "table": temp_table,
                "port": slot_port(i),
                "node_id": node_id,
                "country": node.get("country"),
                "country_short": node.get("country_short"),
                "ip": node.get("ip") or node.get("remote_host"),
                "ip_type": node.get("ip_type"),
                "desired_country": str(node.get("country_short") or "").upper(),
                "desired_proxy_type": normalize_proxy_type(node.get("ip_type")),
                "fallback_active": False,
                "fallback_reason": "",
                "fallback_since": 0.0,
                "location": node.get("location"),
                "owner": node.get("owner"),
                "latency_ms": node.get("latency_ms"),
                "process": process,
                "status": "up",
                "since": time.time(),
                "message": "",
                "config_path": str(temp_cfg),
                "egress_ok": True,
                "exit_ip": iface_ip,
                "egress_checked_at": time.time(),
            }

        ensure_slot_proxy(i, temp_dev)
        socks_ok, socks_ip = False, ""
        measured_ms = 0
        for attempt in range(2):
            t0 = time.monotonic()
            socks_ok, socks_ip = check_slot_egress(slot_port(i))
            if socks_ok:
                measured_ms = max(1, int((time.monotonic() - t0) * 1000))
                break
            if attempt == 0:
                time.sleep(0.3)
        if not socks_ok:
            # 切回原健康出口，清理新临时隧道
            with exit_slots_lock:
                exit_slots[i] = old_slot
            ensure_slot_proxy(i, str(old_slot.get("device") or slot_device(i)))
            _cleanup_staged_tunnel(process, temp_table, temp_cfg)
            mark_candidate_unavailable(node_id, "candidate_egress_failed")
            resp = _candidate_failure_response("candidate_egress_failed", "assign_failed")
            resp["preserved_previous"] = True
            return resp

        with exit_slots_lock:
            cur = exit_slots.get(i)
            if cur is not None:
                cur["exit_ip"] = socks_ip or iface_ip
                if not parse_int(cur.get("latency_ms")):
                    cur["latency_ms"] = measured_ms

        # 异步优雅排空旧代际连接后再回收旧隧道资源
        def _drain_and_reap_old(reg=registry, gen=old_gen, old=old_slot) -> None:
            if reg is not None:
                reg.drain_generation(gen, timeout=15.0)
            _cleanup_staged_tunnel(
                old.get("process"),
                parse_int(old.get("table")) or 0,
                old.get("config_path"),
            )

        threading.Thread(target=_drain_and_reap_old, daemon=True).start()
        log_to_json("INFO", "MultiExit", f"槽位 {i} 已通过先建后拆切换至 {node.get('country')} {node.get('ip')}")
        return {"ok": True}
    finally:
        release_candidate_reservation(node_id)


@_slot_mutation_guard({"ok": False, "error_code": "operation_busy"})
def assign_node_to_slot(i: int, node_id: str) -> dict[str, Any]:
    """把指定节点(IP)分配到某个已存在的槽位并锁定，立即拨号。"""
    cfg = get_exit_slot_config()
    if i not in cfg["active"]:
        return {"ok": False, "error": f"槽位 #{i} 不存在"}
    node_id = str(node_id or "").strip()
    node = next((n for n in read_nodes() if n.get("id") == node_id), None)
    if not node:
        return {"ok": False, "error": "未找到该节点"}
    if node.get("probe_status") != "available":
        return {"ok": False, "error": "该节点当前不可用，请先在列表中检测/更新"}
    used_ids = (
        main_reserved_candidate_ids()
        | reserved_slot_candidate_ids(exclude_slot=i)
    )
    if candidate_conflicts_with_ids(node, used_ids):
        return {"ok": False, "error_code": "candidate_in_use"}
    with exit_slots_lock:
        for idx, s in exit_slots.items():
            if idx != i and s.get("node_id") == node_id:
                return {"ok": False, "error": f"该节点已被槽位 #{idx} 使用，无法重复分配"}
    operation_lock = slot_operation_lock(i)
    if not operation_lock.acquire(blocking=False):
        return {"ok": False, "error": "供给器正忙，请稍后重试"}
    try:
        # 指派即视为启用该槽位（若之前被停止则恢复）
        with lock:
            _cfg = load_ui_config()
            _paused = get_paused_slots(); _paused.discard(i)
            _save_slot_lists(_cfg, paused=_paused)
        with exit_slots_lock:
            existing_slot = dict(exit_slots.get(i) or {})
        existing_proc = existing_slot.get("process")
        existing_healthy = bool(
            existing_proc is not None
            and existing_proc.poll() is None
            and existing_slot.get("status") == "up"
            and existing_slot.get("egress_ok") is not False
        )
        if existing_healthy and str(existing_slot.get("node_id") or "") == node_id:
            set_slot_pin(i, node_id)
            egress_repair_store.mark_healthy(f"slot:{i}", node_id)
            write_slots_state()
            return {
                "ok": True,
                "slot": i,
                "ip": existing_slot.get("ip") or node.get("ip"),
                "country": existing_slot.get("country") or node.get("country"),
            }
        if existing_healthy and str(existing_slot.get("node_id") or "") != node_id:
            mbb_result = _replace_healthy_slot_make_before_break(i, node, node_id, existing_slot)
            if mbb_result.get("ok"):
                set_slot_pin(i, node_id)
                egress_repair_store.mark_healthy(f"slot:{i}", node_id)
                write_slots_state()
                return {"ok": True, "slot": i, "ip": node.get("ip"), "country": node.get("country")}
            return mbb_result

        set_slot_pin(i, node_id)
        tear_down_slot(i, stop_proxy=False)
        if bring_up_slot(i, node):
            egress_repair_store.mark_healthy(f"slot:{i}", node_id)
            write_slots_state()
            return {"ok": True, "slot": i, "ip": node.get("ip"), "country": node.get("country")}
        mark_slot_pending(i, f"分配节点 {node_id} 后连接失败，待自动重试")
        write_slots_state()
        failure_code = str(
            getattr(main_assignment_thread, "slot_candidate_failure_code", "") or ""
        )
        return _candidate_failure_response(failure_code, "assign_failed")
    finally:
        operation_lock.release()

@_slot_mutation_guard({"ok": False, "error_code": "operation_busy"})
def add_slot_with_node(node_id: str) -> dict[str, Any]:
    """新增一个槽位并锁定到指定节点(IP)。"""
    node_id = str(node_id or "").strip()
    node = next((n for n in read_nodes() if n.get("id") == node_id), None)
    if not node:
        return {"ok": False, "error": "未找到该节点"}
    if node.get("probe_status") != "available":
        return {"ok": False, "error": "该节点当前不可用，请先在列表中检测/更新"}
    if candidate_conflicts_with_ids(
        node, main_reserved_candidate_ids() | reserved_slot_candidate_ids()
    ):
        return {"ok": False, "error_code": "candidate_in_use"}
    with exit_slots_lock:
        for idx, s in exit_slots.items():
            if s.get("node_id") == node_id:
                return {"ok": False, "error": f"该节点已被槽位 #{idx} 使用"}
    with lock:
        active = get_active_slots()
        dynamic_max = min(MAX_EXIT_SLOTS, _capacity_limits().regular_exit_slots_max)
        if len(active) >= dynamic_max:
            return {"ok": False, "error": f"当前 VPS 自动上限为 {dynamic_max} 个普通出口位"}
        new_idx = next((i for i in range(dynamic_max) if i not in active), None)
        if new_idx is None:
            return {"ok": False, "error": f"当前 VPS 自动上限为 {dynamic_max} 个普通出口位"}
        active = sorted(active + [new_idx])
        cfg = load_ui_config()
        _save_slot_lists(cfg, active=active)
    set_slot_pin(new_idx, node_id)
    result = assign_node_to_slot(new_idx, node_id)
    if result.get("ok"):
        result["message"] = f"已新增槽位 #{new_idx}（端口 {slot_port(new_idx)}）并锁定该节点"
    else:
        delete_slot(new_idx)
    return result

def check_slot_egress(port: int) -> tuple[bool, str]:
    """经槽位 SOCKS 检查 IP 与普通 HTTPS，避免单一检测站抖动误杀节点。"""
    proxy_url = f"socks5h://127.0.0.1:{port}"
    for url in ("https://api.ipify.org", "https://icanhazip.com", "https://ifconfig.me/ip"):
        try:
            res = subprocess.run(
                ["curl", "-sS", "-x", proxy_url, url, "--max-time", "6"],
                capture_output=True, text=True, timeout=8,
            )
            ip = (res.stdout or "").strip()
            if res.returncode == 0 and ip and len(ip) <= 64:
                return True, ip
        except Exception:
            pass
    for url in ("https://www.gstatic.com/generate_204", "https://cp.cloudflare.com/generate_204"):
        try:
            res = subprocess.run(
                [
                    "curl", "-sS", "-o", os.devnull, "-w", "%{http_code}",
                    "-x", proxy_url, url, "--max-time", "6",
                ],
                capture_output=True, text=True, timeout=8,
            )
            status = int((res.stdout or "0").strip())
            if res.returncode == 0 and 200 <= status < 400:
                return True, ""
        except (OSError, subprocess.SubprocessError, ValueError):
            pass
    return False, ""


def record_slot_egress_probe(
    i: int,
    ok: bool,
    exit_ip: str = "",
    failure_threshold: int | None = None,
) -> bool:
    """Persist a slot probe without turning one transient miss into a fault.

    Returns ``True`` only when a failure has reached the configured threshold
    and the caller should start recovery.  Until then a previously healthy
    slot remains healthy, so a successful client-side probe is not contradicted
    by one flaky health endpoint.
    """
    threshold = max(1, int(failure_threshold or _recovery_settings()["failureThreshold"]))
    checked_at = time.time()
    with exit_slots_lock:
        slot = exit_slots.get(i)
        if slot is None:
            return False
        slot["egress_checked_at"] = checked_at
        if ok:
            slot_egress_fail_counts[i] = 0
            slot["exit_ip"] = exit_ip or str(slot.get("exit_ip") or "")
            slot["egress_ok"] = True
            return False
        count = slot_egress_fail_counts.get(i, 0) + 1
        slot_egress_fail_counts[i] = count
        if count < threshold:
            return False
        slot["exit_ip"] = ""
        slot["egress_ok"] = False
        return True

SPEEDTEST_CACHE_TTL_SECONDS = 15.0
SPEEDTEST_CANDIDATE_CACHE_TTL_SECONDS = 60.0
SPEEDTEST_CANDIDATE_DISPLAY_TTL_SECONDS = 1800.0
SPEEDTEST_CACHE_MAX_ENTRIES = 128
SPEEDTEST_MIN_MEM_AVAILABLE_BYTES = 96 * 1024 * 1024
SPEEDTEST_CANDIDATE_MIN_MEM_AVAILABLE_BYTES = 112 * 1024 * 1024
SPEEDTEST_CONNECT_TIMEOUT = 6
SPEEDTEST_MAX_TIME = 10
SPEEDTEST_URLS = (
    "https://speed.cloudflare.com/__down?bytes=1500000",
    "https://speed.cloudflare.com/__down?bytes=500000",
)
_speedtest_lock = threading.Lock()
_speedtest_cache_lock = threading.Lock()
_speedtest_cache: dict[str, dict[str, Any]] = {}


def _speedtest_mem_available_bytes() -> int | None:
    try:
        for line in Path("/proc/meminfo").read_text(encoding="utf-8", errors="ignore").splitlines():
            if line.startswith("MemAvailable:"):
                parts = line.split()
                if len(parts) >= 2:
                    return int(parts[1]) * 1024
    except (OSError, ValueError):
        return None
    return None


def _speed_diagnosis(
    ttfb_ms: int,
    download_bps: int,
    dns_timeouts_15m: int,
    speedtest_ok: bool | None,
) -> str:
    if speedtest_ok is False:
        return "congested"
    if dns_timeouts_15m >= 3:
        return "congested"
    if speedtest_ok is True:
        if ttfb_ms > 1500:
            return "congested"
        if ttfb_ms > 800 or (0 < download_bps < 300 * 1024) or dns_timeouts_15m >= 1:
            return "slow"
        return "healthy"
    if dns_timeouts_15m >= 1:
        return "slow"
    return ""


def _prune_speedtest_cache_locked() -> None:
    if len(_speedtest_cache) <= SPEEDTEST_CACHE_MAX_ENTRIES:
        return
    ordered = sorted(
        _speedtest_cache.items(),
        key=lambda item: float(item[1].get("tested_at") or 0),
    )
    for key, _ in ordered[: len(_speedtest_cache) - SPEEDTEST_CACHE_MAX_ENTRIES]:
        _speedtest_cache.pop(key, None)


def _speedtest_fields_for(
    target_key: str,
    node_id: str,
    device: str,
    *,
    max_age: float | None = None,
) -> dict[str, Any]:
    dns_timeouts = proxy_server.dns_failure_count(device) if device else 0
    with _speedtest_cache_lock:
        cached = dict(_speedtest_cache.get(target_key) or {})
    if not node_id or cached.get("node_id") != node_id:
        cached = {}
    if cached and max_age is not None:
        tested = float(cached.get("tested_at") or 0)
        if tested <= 0 or (time.time() - tested) > max_age:
            cached = {}
    ttfb_ms = parse_int(cached.get("ttfb_ms")) if cached else 0
    download_bps = parse_int(cached.get("download_bps")) if cached else 0
    tested_at = float(cached.get("tested_at") or 0) if cached else 0.0
    speedtest_ok = cached.get("speedtest_ok") if cached else None
    diagnosis = _speed_diagnosis(ttfb_ms, download_bps, dns_timeouts, speedtest_ok)
    result: dict[str, Any] = {}
    if tested_at > 0:
        result["ttfb_ms"] = ttfb_ms
        result["download_bps"] = download_bps
        result["speed_tested_at"] = tested_at
    if dns_timeouts > 0:
        result["dns_timeouts_15m"] = dns_timeouts
    if diagnosis:
        result["speed_diagnosis"] = diagnosis
    return result


def _run_curl_speedtest(port: int, *, include_proxy_auth: bool = False) -> dict[str, Any]:
    proxy_url = f"socks5h://127.0.0.1:{int(port)}"
    auth_args: list[str] = []
    if include_proxy_auth:
        user, password = proxy_server.get_proxy_credentials()
        if user is not None and password is not None:
            auth_args = ["--proxy-user", f"{user}:{password}"]
    last_error = "speedtest_failed"
    write_fmt = (
        '{"http":%{http_code},"ttfb":%{time_starttransfer},'
        '"total":%{time_total},"bytes":%{size_download},"speed":%{speed_download}}'
    )
    for url in SPEEDTEST_URLS:
        cmd = [
            "curl",
            "-sS",
            "-L",
            "-o",
            os.devnull,
            "-x",
            proxy_url,
            *auth_args,
            "--connect-timeout",
            str(SPEEDTEST_CONNECT_TIMEOUT),
            "--max-time",
            str(SPEEDTEST_MAX_TIME),
            "-w",
            write_fmt,
            url,
        ]
        try:
            res = subprocess.run(
                cmd,
                capture_output=True,
                text=True,
                timeout=SPEEDTEST_MAX_TIME + 3,
            )
            stdout = (res.stdout or "").strip()
            if stdout:
                metrics = json.loads(stdout)
                http_code = int(metrics.get("http") or 0)
                downloaded = int(metrics.get("bytes") or 0)
                ttfb_s = float(metrics.get("ttfb") or 0.0)
                total_s = float(metrics.get("total") or 0.0)
                speed_bps = int(round(float(metrics.get("speed") or 0.0)))
                if res.returncode == 0 and 200 <= http_code < 400 and downloaded > 0:
                    ttfb_ms = max(1, int(round(ttfb_s * 1000.0))) if ttfb_s > 0 else 0
                    if speed_bps <= 0 and total_s > 0:
                        speed_bps = int(round(downloaded / max(total_s - ttfb_s, 0.05)))
                    return {
                        "ok": True,
                        "ttfb_ms": ttfb_ms,
                        "download_bps": max(0, speed_bps),
                        "bytes": downloaded,
                    }
                last_error = f"http_{http_code}" if http_code else f"curl_exit_{res.returncode}"
            else:
                last_error = f"curl_exit_{res.returncode}"
        except subprocess.TimeoutExpired:
            last_error = "timeout"
        except (OSError, ValueError, TypeError, json.JSONDecodeError) as exc:
            last_error = type(exc).__name__.lower()
    return {
        "ok": False,
        "ttfb_ms": 0,
        "download_bps": 0,
        "bytes": 0,
        "error": last_error,
    }


def run_egress_speedtest(target_type: str, index: int = 0) -> dict[str, Any]:
    """针对主连接、固定出口或专属热备执行按需流式测速（零内存缓存，串行锁 + 内存护栏）。"""
    if target_type == "main":
        if not main_connection_enabled():
            return {"ok": False, "error_code": "main_disabled"}
        state = get_state()
        running = active_openvpn_running()
        node_id = str(active_openvpn_node_id or "") if running else ""
        if not running or not node_id or not state.get("proxy_ok"):
            return {"ok": False, "error_code": "egress_not_ready"}
        target_key = "main"
        port = int(state.get("proxy_port") or LOCAL_PROXY_PORT)
        device = current_main_device()
        include_auth = True
    elif target_type == "slot":
        try:
            slot_idx = int(index)
        except (TypeError, ValueError):
            return {"ok": False, "error_code": "invalid_request"}
        with exit_slots_lock:
            slot = dict(exit_slots.get(slot_idx) or {})
        if not slot:
            return {"ok": False, "error_code": "slot_not_found"}
        node_id = str(slot.get("node_id") or "")
        if not node_id or not slot.get("egress_ok") or slot.get("status") not in ("up", "ready"):
            return {"ok": False, "error_code": "egress_not_ready"}
        target_key = f"slot:{slot_idx}"
        port = parse_int(slot.get("port")) or slot_port(slot_idx)
        device = runtime_slot_device(slot_idx)
        include_auth = False
    elif target_type == "standby":
        try:
            st_idx = int(index)
        except (TypeError, ValueError):
            return {"ok": False, "error_code": "invalid_request"}
        config = next((row for row in dedicated_standby_config_snapshot() if row["index"] == st_idx), None)
        if not config or not config.get("target") or not _standby_enabled(config):
            return {"ok": False, "error_code": "standby_disabled"}
        with dedicated_standby_lock:
            runtime = dict(dedicated_standbys.get(st_idx) or {})
        process = runtime.get("process")
        alive = process is not None and process.poll() is None
        node_id = str(runtime.get("node_id") or "")
        if not alive or not node_id or not runtime.get("egress_ok"):
            return {"ok": False, "error_code": "egress_not_ready"}
        target_key = f"standby:{st_idx}"
        port = parse_int(runtime.get("port")) or standby_port(st_idx)
        device = str(runtime.get("device") or standby_device(st_idx))
        include_auth = False
    else:
        return {"ok": False, "error_code": "invalid_request"}

    now = time.time()
    dns_timeouts = proxy_server.dns_failure_count(device) if device else 0
    with _speedtest_cache_lock:
        cached = dict(_speedtest_cache.get(target_key) or {})
    if (
        cached
        and cached.get("node_id") == node_id
        and now - float(cached.get("tested_at") or 0) < SPEEDTEST_CACHE_TTL_SECONDS
    ):
        ttfb_ms = parse_int(cached.get("ttfb_ms"))
        download_bps = parse_int(cached.get("download_bps"))
        speedtest_ok = bool(cached.get("speedtest_ok"))
        return {
            "ok": True,
            "target": target_key,
            "node_id": node_id,
            "speedtest_ok": speedtest_ok,
            "ttfb_ms": ttfb_ms,
            "download_bps": download_bps,
            "bytes": parse_int(cached.get("bytes")),
            "tested_at": float(cached.get("tested_at") or now),
            "dns_timeouts_15m": dns_timeouts,
            "diagnosis": _speed_diagnosis(ttfb_ms, download_bps, dns_timeouts, speedtest_ok),
            "error": str(cached.get("error") or ""),
            "cached": True,
        }

    mem_avail = _speedtest_mem_available_bytes()
    if mem_avail is not None and mem_avail < SPEEDTEST_MIN_MEM_AVAILABLE_BYTES:
        return {"ok": False, "error_code": "low_memory"}

    if not _speedtest_lock.acquire(blocking=False):
        return {"ok": False, "error_code": "speedtest_busy"}
    try:
        measurement = _run_curl_speedtest(port, include_proxy_auth=include_auth)
        tested_at = time.time()
        dns_timeouts = proxy_server.dns_failure_count(device) if device else 0
        speedtest_ok = bool(measurement.get("ok"))
        ttfb_ms = parse_int(measurement.get("ttfb_ms"))
        download_bps = parse_int(measurement.get("download_bps"))
        downloaded_bytes = parse_int(measurement.get("bytes"))
        err_msg = str(measurement.get("error") or "")
        diagnosis = _speed_diagnosis(ttfb_ms, download_bps, dns_timeouts, speedtest_ok)
        record = {
            "node_id": node_id,
            "speedtest_ok": speedtest_ok,
            "ttfb_ms": ttfb_ms,
            "download_bps": download_bps,
            "bytes": downloaded_bytes,
            "tested_at": tested_at,
            "error": err_msg,
        }
        with _speedtest_cache_lock:
            _speedtest_cache[target_key] = record
        return {
            "ok": True,
            "target": target_key,
            "node_id": node_id,
            "speedtest_ok": speedtest_ok,
            "ttfb_ms": ttfb_ms,
            "download_bps": download_bps,
            "bytes": downloaded_bytes,
            "tested_at": tested_at,
            "dns_timeouts_15m": dns_timeouts,
            "diagnosis": diagnosis,
            "error": err_msg,
            "cached": False,
        }
    finally:
        _speedtest_lock.release()


def speedtest_main() -> dict[str, Any]:
    return run_egress_speedtest("main", 0)


def speedtest_slot(i: int) -> dict[str, Any]:
    return run_egress_speedtest("slot", i)


def speedtest_standby(index: int) -> dict[str, Any]:
    return run_egress_speedtest("standby", index)


def _run_interface_curl_speedtest(interface: str) -> dict[str, Any]:
    last_error = "speedtest_failed"
    write_fmt = (
        '{"http":%{http_code},"ttfb":%{time_starttransfer},'
        '"total":%{time_total},"bytes":%{size_download},"speed":%{speed_download}}'
    )
    for url in SPEEDTEST_URLS:
        cmd = [
            "curl",
            "-sS",
            "-L",
            "--ipv4",
            "--noproxy",
            "*",
            "--interface",
            interface,
            "-o",
            os.devnull,
            "--connect-timeout",
            str(SPEEDTEST_CONNECT_TIMEOUT),
            "--max-time",
            str(SPEEDTEST_MAX_TIME),
            "-w",
            write_fmt,
            url,
        ]
        try:
            res = subprocess.run(
                cmd,
                capture_output=True,
                text=True,
                timeout=SPEEDTEST_MAX_TIME + 3,
            )
            stdout = (res.stdout or "").strip()
            if stdout:
                metrics = json.loads(stdout)
                http_code = int(metrics.get("http") or 0)
                downloaded = int(metrics.get("bytes") or 0)
                ttfb_s = float(metrics.get("ttfb") or 0.0)
                total_s = float(metrics.get("total") or 0.0)
                speed_bps = int(round(float(metrics.get("speed") or 0.0)))
                if res.returncode == 0 and 200 <= http_code < 400 and downloaded > 0:
                    ttfb_ms = max(1, int(round(ttfb_s * 1000.0))) if ttfb_s > 0 else 0
                    if speed_bps <= 0 and total_s > 0:
                        speed_bps = int(round(downloaded / max(total_s - ttfb_s, 0.05)))
                    return {
                        "ok": True,
                        "ttfb_ms": ttfb_ms,
                        "download_bps": max(0, speed_bps),
                        "bytes": downloaded,
                    }
                if res.returncode == 28:
                    last_error = "timeout"
                else:
                    last_error = f"http_{http_code}" if http_code else f"curl_exit_{res.returncode}"
            else:
                last_error = "timeout" if res.returncode == 28 else f"curl_exit_{res.returncode}"
        except subprocess.TimeoutExpired:
            last_error = "timeout"
        except (OSError, ValueError, TypeError, json.JSONDecodeError) as exc:
            last_error = type(exc).__name__.lower()
    return {
        "ok": False,
        "ttfb_ms": 0,
        "download_bps": 0,
        "bytes": 0,
        "error": last_error,
    }


def speedtest_candidate(candidate_id: str) -> dict[str, Any]:
    """对候选节点池中的单个未连接节点执行临时隔离隧道流式测速（严格串行 + 112 MiB 内存护栏 + 必回收）。"""
    node_id = str(candidate_id or "").strip()
    if not node_id or len(node_id) > 256:
        return {"ok": False, "error_code": "invalid_request"}
    node = next((n for n in read_nodes() if str(n.get("id") or "").strip() == node_id), None)
    if node is None:
        return {"ok": False, "error_code": "candidate_not_found"}
    if node.get("probe_status") != "available" or not str(node.get("config_text") or "").strip():
        return {"ok": False, "error_code": "candidate_unavailable"}

    target_key = f"candidate:{node_id}"
    now = time.time()
    with _speedtest_cache_lock:
        cached = dict(_speedtest_cache.get(target_key) or {})
    if (
        cached
        and cached.get("node_id") == node_id
        and now - float(cached.get("tested_at") or 0) < SPEEDTEST_CANDIDATE_CACHE_TTL_SECONDS
    ):
        ttfb_ms = parse_int(cached.get("ttfb_ms"))
        download_bps = parse_int(cached.get("download_bps"))
        speedtest_ok = bool(cached.get("speedtest_ok"))
        return {
            "ok": True,
            "target": target_key,
            "node_id": node_id,
            "speedtest_ok": speedtest_ok,
            "ttfb_ms": ttfb_ms,
            "download_bps": download_bps,
            "bytes": parse_int(cached.get("bytes")),
            "tested_at": float(cached.get("tested_at") or now),
            "dns_timeouts_15m": 0,
            "diagnosis": _speed_diagnosis(ttfb_ms, download_bps, 0, speedtest_ok),
            "error": str(cached.get("error") or ""),
            "cached": True,
        }

    mem_avail = _speedtest_mem_available_bytes()
    if mem_avail is not None and mem_avail < SPEEDTEST_CANDIDATE_MIN_MEM_AVAILABLE_BYTES:
        return {"ok": False, "error_code": "low_memory"}

    if not _speedtest_lock.acquire(blocking=False):
        return {"ok": False, "error_code": "speedtest_busy"}

    probe_capacity_owned = False
    tun_index = None
    test_route_table = None
    process = None
    temp_path = test_config_path(f"speed_{node_id}")
    try:
        probe_capacity_owned = openvpn_probe_capacity.acquire(timeout=1.0)
        if not probe_capacity_owned:
            return {"ok": False, "error_code": "operation_busy"}

        CONFIG_DIR.mkdir(exist_ok=True, parents=True)
        temp_path.write_text(str(node.get("config_text") or ""), encoding="utf-8")
        tun_index = get_free_test_index()
        interface = f"tun{tun_index}"
        dial_ok, _dial_msg, process = run_openvpn_until_ready(
            str(temp_path),
            keep_alive=True,
            route_nopull=True,
            timeout=10,
            dev=interface,
            report_status=False,
        )
        if not dial_ok:
            measurement = {"ok": False, "ttfb_ms": 0, "download_bps": 0, "bytes": 0, "error": "dial_failed"}
        else:
            test_route_table = TEST_ROUTE_TABLE_BASE + tun_index
            if not setup_policy_routing(interface, test_route_table):
                measurement = {"ok": False, "ttfb_ms": 0, "download_bps": 0, "bytes": 0, "error": "route_failed"}
            else:
                measurement = _run_interface_curl_speedtest(interface)

        tested_at = time.time()
        speedtest_ok = bool(measurement.get("ok"))
        ttfb_ms = parse_int(measurement.get("ttfb_ms"))
        download_bps = parse_int(measurement.get("download_bps"))
        downloaded_bytes = parse_int(measurement.get("bytes"))
        err_msg = str(measurement.get("error") or "")
        diagnosis = _speed_diagnosis(ttfb_ms, download_bps, 0, speedtest_ok)
        record = {
            "node_id": node_id,
            "speedtest_ok": speedtest_ok,
            "ttfb_ms": ttfb_ms,
            "download_bps": download_bps,
            "bytes": downloaded_bytes,
            "tested_at": tested_at,
            "error": err_msg,
        }
        with _speedtest_cache_lock:
            _speedtest_cache[target_key] = record
            _prune_speedtest_cache_locked()
        return {
            "ok": True,
            "target": target_key,
            "node_id": node_id,
            "speedtest_ok": speedtest_ok,
            "ttfb_ms": ttfb_ms,
            "download_bps": download_bps,
            "bytes": downloaded_bytes,
            "tested_at": tested_at,
            "dns_timeouts_15m": 0,
            "diagnosis": diagnosis,
            "error": err_msg,
            "cached": False,
        }
    finally:
        if test_route_table is not None:
            cleanup_policy_routing(test_route_table)
        stop_process(process)
        if tun_index is not None:
            release_test_index(tun_index)
        if probe_capacity_owned:
            openvpn_probe_capacity.release()
        try:
            temp_path.unlink(missing_ok=True)
        except OSError:
            pass
        _speedtest_lock.release()


def managed_slot_snapshot(i: int) -> dict[str, Any]:
    """返回 Gateway 控制面需要的槽位安全快照。"""
    with exit_slots_lock:
        slot = dict(exit_slots.get(i) or {})
    if not slot:
        return {"ok": False, "error_code": "slot_not_found"}
    country = str(get_slot_country_map().get(str(i)) or slot.get("country_short") or "").upper()
    node_id = str(slot.get("node_id") or "")
    nodes_snapshot = read_nodes()
    current_node = next(
        (
            node
            for node in nodes_snapshot
            if str(node.get("id") or "") == node_id
            and str(node.get("country_short") or "").strip().upper() == country
        ),
        None,
    )
    quality_node = current_node or next(
        (node for node in nodes_snapshot if str(node.get("id") or "") == node_id),
        None,
    )
    country_name = str((current_node or {}).get("country") or slot.get("country") or "")
    actual_ip_type = str(
        slot.get("ip_type")
        or (quality_node or {}).get("ip_type")
        or (quality_node or {}).get("proxy_type")
        or ""
    ).strip()
    resolved_proxy_type = (
        normalize_proxy_type(actual_ip_type)
        if actual_ip_type
        else (get_slot_type_map().get(str(i)) or "datacenter")
    )
    resolved_ip_quality = str(
        (quality_node or {}).get("quality") or slot.get("quality") or ""
    ).strip().lower()
    repair = egress_repair_store.get(f"slot:{i}")
    return {
        "ok": True,
        "slot": i,
        "country": country,
        "country_name": country_name,
        "proxy_type": resolved_proxy_type,
        **({"ip_quality": resolved_ip_quality} if resolved_ip_quality else {}),
        **_node_quality_fields(slot, quality_node),
        **_favorite_fields_for_node(current_node or slot),
        **_speedtest_fields_for(f"slot:{i}", node_id, runtime_slot_device(i)),
        "port": parse_int(slot.get("port")) or slot_port(i),
        "status": slot.get("status") or "down",
        "node_id": node_id,
        "candidate_ip": slot.get("ip") or "",
        "exit_ip": slot.get("exit_ip") or "",
        "egress_ok": bool(slot.get("egress_ok")),
        "latency_ms": parse_int(slot.get("latency_ms")),
        "checked_at": slot.get("egress_checked_at") or 0,
        "desired_country": str(slot.get("desired_country") or country).upper(),
        "desired_proxy_type": str(slot.get("desired_proxy_type") or get_slot_type_map().get(str(i)) or resolved_proxy_type),
        "fallback_active": bool(slot.get("fallback_active")),
        "fallback_reason": str(slot.get("fallback_reason") or ""),
        "fallback_since": float(slot.get("fallback_since") or 0),
        "repair_status": repair.get("status", ""),
        "auto_repair_attempted": int(repair.get("attempt_count") or 0) > 0,
        "last_error_code": repair.get("error_code", ""),
    }

def managed_slots_snapshot() -> list[dict[str, Any]]:
    """返回全部受管槽位的安全快照，供 Gateway 重启恢复使用。"""
    with exit_slots_lock:
        indices = sorted(exit_slots)
    return [snapshot for i in indices if (snapshot := managed_slot_snapshot(i)).get("ok")]

@_slot_mutation_guard({"ok": False, "error_code": "operation_busy"})
def assign_managed_slot(i: int, node_id: str, country: str = "", proxy_type: str = "") -> dict[str, Any]:
    """将一个可用候选装载到指定受管槽位，并在失败时恢复原节点和筛选元数据。"""
    try:
        slot = int(i)
    except (TypeError, ValueError):
        return {"ok": False, "error_code": "invalid_request"}
    node_id = str(node_id or "").strip()
    active = get_active_slots()
    node = next((n for n in read_nodes() if str(n.get("id") or "") == node_id), None)
    if slot not in active or node is None:
        return {"ok": False, "error_code": "slot_not_found" if slot not in active else "candidate_not_found"}
    if node.get("probe_status") != "available":
        return {"ok": False, "error_code": "candidate_unavailable"}
    used_ids = (
        main_reserved_candidate_ids()
        | reserved_slot_candidate_ids(exclude_slot=slot)
    )
    if candidate_conflicts_with_ids(node, used_ids):
        return {"ok": False, "error_code": "candidate_in_use"}
    normalized_country = str(country or node.get("country_short") or "").strip().upper()
    normalized_type = normalize_proxy_type(proxy_type or node.get("proxy_type") or node.get("ip_type"))
    if not re.fullmatch(r"[A-Z]{2}", normalized_country) or not normalized_type:
        return {"ok": False, "error_code": "invalid_request"}
    with exit_slots_lock:
        for idx, current in exit_slots.items():
            if idx != slot and current.get("node_id") == node_id:
                return {"ok": False, "error_code": "candidate_in_use"}
        previous = dict(exit_slots.get(slot) or {})
    old_node_id = str(previous.get("node_id") or get_slot_pin_map().get(str(slot)) or "").strip()
    previous_ready = previous.get("status") == "up" and bool(old_node_id)
    old_country = get_slot_country_map().get(str(slot), "")
    old_type = get_slot_type_map().get(str(slot), "")
    set_slot_country(slot, normalized_country)
    set_slot_type(slot, normalized_type)
    result = assign_node_to_slot(slot, node_id)
    if result.get("ok"):
        snapshot = managed_slot_snapshot(slot)
        snapshot["ok"] = True
        return snapshot
    if result.get("error_code") == "candidate_dial_failed":
        mark_blacklisted(node, f"分配到出口位失败：{str(result.get('error') or '拨号失败')}")
    if old_country:
        set_slot_country(slot, old_country)
    else:
        set_slot_country(slot, "")
    if old_type:
        set_slot_type(slot, old_type)
    else:
        set_slot_type(slot, "")
    if previous_ready and old_node_id != node_id and not result.get("preserved_previous"):
        restored = assign_node_to_slot(slot, old_node_id)
        if not restored.get("ok"):
            return {
                "ok": False,
                "state": "repair_required",
                "error_code": "rollback_failed",
                "candidate_rejected": result.get("candidate_rejected") is True,
            }
    elif not previous_ready:
        set_slot_pin(slot, "")
    failure_code = str(result.get("error_code") or "")
    return _candidate_failure_response(
        failure_code if result.get("candidate_rejected") is True else "",
        "assign_failed",
    )

@_slot_mutation_guard({"ok": False, "error_code": "operation_busy"})
def create_managed_slot(country: str, proxy_type: str, candidate_id: str = "") -> dict[str, Any]:
    country = str(country or "").strip().upper()
    normalized_type = normalize_proxy_type(proxy_type)
    if not re.fullmatch(r"[A-Z]{2}", country) or not normalized_type:
        return {"ok": False, "error_code": "invalid_request"}
    candidate_id = str(candidate_id or "").strip()
    used_ids = reserved_slot_candidate_ids() | main_reserved_candidate_ids()
    if candidate_id:
        candidate = next((node for node in read_nodes() if str(node.get("id") or "") == candidate_id), None)
        if candidate is None or candidate.get("probe_status") != "available":
            return {"ok": False, "error_code": "candidate_not_found"}
        if (
            str(candidate.get("country_short") or "").strip().upper() != country
            or normalize_proxy_type(candidate.get("ip_type")) != normalized_type
        ):
            return {"ok": False, "error_code": "candidate_mismatch"}
        if candidate_conflicts_with_ids(candidate, used_ids):
            return {"ok": False, "error_code": "candidate_in_use"}
        candidates = [candidate]
    else:
        candidates = select_slot_nodes(
            used_ids, MANAGED_SLOT_CANDIDATE_ATTEMPTS,
            country, False, "", normalized_type,
        )
    if not candidates:
        return {"ok": False, "error_code": "no_matching_candidate"}
    last_failure: dict[str, Any] = {}
    for candidate in candidates:
        node_id = str(candidate.get("id") or "")
        result = add_slot_with_node(node_id)
        if not result.get("ok"):
            last_failure = dict(result)
            if node_id:
                slot_bad_nodes[node_id] = time.time() + SLOT_BAD_NODE_COOLDOWN
            continue
        slot = parse_int(result.get("slot"))
        try:
            set_slot_country(slot, country)
            set_slot_type(slot, normalized_type)
            return managed_slot_snapshot(slot)
        except Exception:
            delete_slot(slot)
            return {"ok": False, "error_code": "slot_configuration_failed"}
    return _candidate_failure_response(
        str(last_failure.get("error_code") or "")
        if last_failure.get("candidate_rejected") is True else "",
        "slot_create_failed",
    )

@_slot_mutation_guard({"ok": False, "error_code": "operation_busy"})
def rotate_managed_slot(i: int) -> dict[str, Any]:
    last_failure: dict[str, Any] = {}
    for _ in range(MANAGED_SLOT_CANDIDATE_ATTEMPTS):
        result = switch_slot_node(i, lock_timeout=10)
        if result.get("ok"):
            return managed_slot_snapshot(i)
        last_failure = dict(result)
    return _candidate_failure_response(
        str(last_failure.get("error_code") or "")
        if last_failure.get("candidate_rejected") is True else "",
        "slot_rotate_failed",
    )

def check_managed_slot(i: int) -> dict[str, Any]:
    snapshot = managed_slot_snapshot(i)
    if not snapshot.get("ok"):
        return snapshot

    tunnel_running = slot_process_alive(i)
    route_ok = ensure_policy_routing(runtime_slot_device(i), runtime_slot_table(i)) if tunnel_running else False
    ok, exit_ip = check_slot_egress(parse_int(snapshot.get("port"))) if route_ok else (False, "")
    checked_at = time.time()
    if ok:
        with exit_slots_lock:
            slot = exit_slots.get(i)
            if slot is not None:
                slot["egress_ok"] = True
                slot["exit_ip"] = exit_ip or str(slot.get("exit_ip") or "")
                slot["egress_checked_at"] = checked_at
        write_slots_state()
        candidate_id = str(snapshot.get("node_id") or "").strip()
        if candidate_id:
            egress_repair_store.mark_healthy(f"slot:{i}", candidate_id)
        snapshot = managed_slot_snapshot(i)
        snapshot["egress_ok"] = True
        snapshot["exit_ip"] = exit_ip
        snapshot["checked_at"] = checked_at
        snapshot["auto_repair_performed"] = False
        return snapshot

    candidate_id = str(snapshot.get("node_id") or "").strip()
    if tunnel_running:
        tunnel_egress_ok, _tunnel_exit_ip = check_interface_exit_ip(runtime_slot_device(i))
        if tunnel_egress_ok:
            # 隧道本身健康但本地 SOCKS 转发异常：优先仅重建本地 SOCKS 监听并复测，避免误杀健康隧道
            ensure_slot_proxy(i, runtime_slot_device(i), force_restart=True)
            healed_ok, healed_ip = check_slot_egress(parse_int(snapshot.get("port")))
            if healed_ok:
                healed_at = time.time()
                with exit_slots_lock:
                    slot = exit_slots.get(i)
                    if slot is not None:
                        slot["egress_ok"] = True
                        slot["exit_ip"] = healed_ip or str(slot.get("exit_ip") or "")
                        slot["egress_checked_at"] = healed_at
                write_slots_state()
                if candidate_id:
                    egress_repair_store.mark_healthy(f"slot:{i}", candidate_id)
                recovery_event(f"slot:{i}", "socks_self_healed")
                healed_snap = managed_slot_snapshot(i)
                healed_snap["egress_ok"] = True
                healed_snap["exit_ip"] = healed_ip
                healed_snap["checked_at"] = healed_at
                healed_snap["auto_repair_performed"] = False
                return healed_snap
            return {
                "ok": False,
                "error_code": "egress_check_failed",
                "candidate_rejected": False,
                "auto_repair_performed": False,
            }
        if candidate_id:
            mark_candidate_unavailable(candidate_id, "candidate_egress_failed")

    with exit_slots_lock:
        slot = exit_slots.get(i)
        if slot is not None:
            slot["egress_ok"] = False
            slot["exit_ip"] = ""
            slot["egress_checked_at"] = checked_at
    write_slots_state()

    repair = repair_slot_once(i, snapshot)
    repair_code = str(repair.get("error_code") or "replacement_failed")
    if repair.get("auto_repair_performed"):
        print(
            f"[多出口] 手动检测确认槽位 {i} 的隧道或真实出口失效，执行本次故障唯一一次自动修复",
            flush=True,
        )
        log_to_json(
            "WARNING",
            "MultiExit",
            f"手动检测确认槽位 {i} 出口失效，已执行一次同国家替换",
        )
    elif repair_code == "manual_repair_required":
        print(
            f"[多出口] 手动复核槽位 {i}：本次故障此前已尝试自动修复，不重复更换节点",
            flush=True,
        )
        log_to_json(
            "INFO",
            "MultiExit",
            f"手动复核槽位 {i}：本次故障此前已尝试，不重复更换节点",
        )
    if repair.get("ok"):
        repair["auto_repair_performed"] = True
        return repair
    if repair_code == "slot_busy":
        return {
            "ok": False,
            "error_code": "operation_busy",
            "auto_repair_performed": False,
        }
    current = managed_slot_snapshot(i)
    if not current.get("ok"):
        repair["auto_repair_performed"] = bool(repair.get("auto_repair_performed"))
        return repair
    current["egress_ok"] = False
    current["auto_repair_performed"] = bool(repair.get("auto_repair_performed"))
    current["last_error_code"] = repair_code
    return current

@_slot_mutation_guard({"ok": False, "error_code": "operation_busy"})
def delete_managed_slot(i: int) -> dict[str, Any]:
    result = delete_slot(i)
    if not result.get("ok"):
        return {"ok": False, "error_code": "slot_not_found"}
    set_slot_country(i, "")
    set_slot_type(i, "")
    set_slot_isp(i, "")
    set_slot_pin(i, "")
    egress_repair_store.clear(f"slot:{i}")
    return {"ok": True, "slot": i}


def automatic_slot_candidates(i: int, country: str) -> list[dict[str, Any]]:
    """只找原国家节点，住宅 IP 优先，其次才是同国家其他类型。"""
    country = str(country or "").strip().upper()
    if not re.fullmatch(r"[A-Z]{2}", country):
        return []
    used = reserved_slot_candidate_ids(exclude_slot=i)
    residential = select_slot_nodes(
        used,
        MAX_EXIT_SLOTS * 1024,
        country,
        True,
    )
    residential_ids = {str(node.get("id") or "") for node in residential}
    fallback = [
        node
        for node in select_slot_nodes(
            used | residential_ids,
            MAX_EXIT_SLOTS * 1024,
            country,
            False,
        )
        if str(node.get("id") or "") not in residential_ids
    ]
    return residential + fallback


def repair_slot_once(i: int, failed_snapshot: dict[str, Any], *, _lock_held: bool = False) -> dict[str, Any]:
    operation_lock = slot_operation_lock(i)
    acquired_here = False
    if not _lock_held:
        if not operation_lock.acquire(blocking=False):
            return {"ok": False, "error_code": "slot_busy", "auto_repair_performed": False}
        acquired_here = True
    try:
        key = f"slot:{i}"
        if egress_repair_store.get(key).get("status") == "manual_required":
            return {"ok": False, "error_code": "manual_repair_required", "auto_repair_performed": False}
        failed_id = str(failed_snapshot.get("node_id") or "")
        country = str(failed_snapshot.get("country_short") or failed_snapshot.get("country") or per_slot_country(i) or "").upper()
        if failed_id:
            cooldown_sec = _recovery_settings()["candidateCooldownSeconds"]
            slot_bad_nodes[failed_id] = time.time() + cooldown_sec
            egress_repair_store.cool_candidate(key, failed_id, cooldown_sec, scope="node_global", reason="slot_egress_failed")
            mark_candidate_unavailable(failed_id, "candidate_egress_failed")
        egress_repair_store.wait_for_standby(key, failed_id, country)
        if promote_dedicated_standby_to_slot(i):
            result = managed_slot_snapshot(i)
            result.update(auto_repair_performed=True, standby_promoted=True)
            return result
        recovery_event(key, "waiting_standby")
        return {"ok": False, "error_code": "recovery_pending", "auto_repair_performed": False}
    finally:
        if acquired_here:
            operation_lock.release()

_slot_egress_wake = threading.Event()


def slot_egress_checker_loop() -> None:
    """周期对每个运行中的槽位做真实出口检测；节点'假活不转发'时标记并自动漂移到其他节点。"""
    global last_slot_egress_heartbeat
    _slot_egress_wake.wait(timeout=20)
    while True:
        _slot_egress_wake.clear()
        last_slot_egress_heartbeat = time.time()
        try:
            active = set(get_active_slots())
            paused = get_paused_slots()
            for i in sorted(active):
                if i in paused:
                    continue
                if not slot_process_alive(i):
                    with exit_slots_lock:
                        s_dead = dict(exit_slots.get(i) or {})
                    if s_dead.get("node_id") and s_dead.get("status") not in ("pending", "paused", "disconnected"):
                        slot_egress_fail_counts[i] = 0
                        with exit_slots_lock:
                            if i in exit_slots:
                                exit_slots[i]["egress_ok"] = False
                                exit_slots[i]["exit_ip"] = ""
                                exit_slots[i]["status"] = "down"
                        snapshot = managed_slot_snapshot(i)
                        recovery_event(f"slot:{i}", "failure_confirmed", reason="openvpn_process_exited")
                        result = repair_slot_once(i, snapshot)
                        if not result.get("ok"):
                            log_to_json(
                                "WARNING",
                                "MultiExit",
                                f"槽位 {i} 进程退出后自动修复暂未完成: {result.get('error_code') or 'unknown'}",
                            )
                    continue
                with exit_slots_lock:
                    cur_slot = exit_slots.get(i) or {}
                    last_checked = float(cur_slot.get("egress_checked_at") or 0.0)
                    was_ok = bool(cur_slot.get("egress_ok"))
                interval = _recovery_settings()["healthIntervalSeconds"]
                if was_ok and last_checked > 0 and (time.time() - last_checked) < interval:
                    continue
                route_ok = ensure_policy_routing(runtime_slot_device(i), runtime_slot_table(i))
                ok, ip = check_slot_egress(slot_port(i)) if route_ok else (False, "")
                confirmed_failure = record_slot_egress_probe(i, ok, ip)
                with exit_slots_lock:
                    s = exit_slots.get(i)
                    nid = s.get("node_id") if s else ""
                if ok:
                    if nid:
                        egress_repair_store.mark_healthy(f"slot:{i}", str(nid))
                    continue
                if not confirmed_failure:
                    continue
                slot_egress_fail_counts[i] = 0
                snapshot = managed_slot_snapshot(i)
                recovery_event(f"slot:{i}", "failure_confirmed")
                result = repair_slot_once(i, snapshot)
                if not result.get("ok"):
                    log_to_json(
                        "WARNING",
                        "MultiExit",
                        f"槽位 {i} 自动修复停止: {result.get('error_code') or 'unknown'}",
                    )
        except Exception as e:
            print(f"[多出口] 出口健康检测异常: {e}", flush=True)
        _slot_egress_wake.wait(timeout=_recovery_settings()["healthIntervalSeconds"])

def exit_slots_loop() -> None:
    global last_exit_slots_heartbeat
    while True:
        last_exit_slots_heartbeat = time.time()
        try:
            supervise_exit_slots_once()
        except Exception as e:
            print(f"[多出口] 供给器循环异常: {e}", flush=True)
            log_to_json("ERROR", "MultiExit", f"供给器循环异常: {e}")
        time.sleep(EXIT_SLOTS_CHECK_INTERVAL)

def collector_retry_delay(result: str) -> int:
    # 启动尚未交付时，分批预算耗尽不能沿用平稳期的十分钟退避。
    # 资源压力与操作冲突仍保留原退避；平稳期有效候选池已充裕时自适应拉长间隔，降低低配 VPS 无谓拨号与日志写入。
    missing = not active_openvpn_running() or any(
        not slot_process_alive(slot)
        for slot in get_active_slots() if slot not in get_paused_slots()
    )
    if "Stop: batch_budget" in result and missing:
        return min(COLLECTOR_BUSY_RETRY_SECONDS, COLLECTOR_FAILURE_BACKOFF_SECONDS)
    if not missing and ("Stop: batch_budget" in result or "Stop: resource_pressure" in result):
        match = re.search(r"Valid pool:\s*(\d+)", result)
        watermark = min(COLLECTOR_HEALTHY_POOL_WATERMARK, TARGET_VALID_POOL_SIZE)
        if match and int(match.group(1)) >= watermark:
            return max(COLLECTOR_BUSY_RETRY_SECONDS, COLLECTOR_HEALTHY_POOL_RETRY_SECONDS)
    return COLLECTOR_BUSY_RETRY_SECONDS


def collector_loop() -> None:
    global last_collector_heartbeat
    if COLLECTOR_INITIAL_DELAY_SECONDS > 0:
        time.sleep(COLLECTOR_INITIAL_DELAY_SECONDS)
    while True:
        last_collector_heartbeat = time.time()
        success = False
        res = ""
        try:
            print("[守护线程] 开始执行节点拉取与可用性检测周期任务...", flush=True)
            log_to_json("INFO", "Main", "开始执行节点拉取与可用性检测周期任务...")
            res = maintain_valid_nodes(force=False)
            success = res.startswith("Fetched ")
            log_to_json("INFO", "Main", f"周期同步与检测任务完成，结果: {res}")
        except Exception as exc:
            err_msg = f"周期节点同步任务执行异常: {exc}"
            print(f"[错误] {err_msg}", flush=True)
            log_to_json("ERROR", "Main", err_msg)
            set_state(last_check_at=time.time(), last_check_message=f"check error: {exc}")

        if res == "operation_busy" or "Stop: batch_budget" in res or "Stop: resource_pressure" in res:
            pool_resume_requested.clear()
            sleep_time = collector_retry_delay(res)
            if sleep_time > COLLECTOR_BUSY_RETRY_SECONDS:
                if pool_resume_requested.wait(sleep_time):
                    pool_resume_requested.clear()
                continue
        elif main_connection_enabled() and not active_openvpn_running() and not success:
            sleep_time = COLLECTOR_FAILURE_BACKOFF_SECONDS
        else:
            if pool_resume_requested.wait(CHECK_INTERVAL_SECONDS):
                pool_resume_requested.clear()
                time.sleep(collector_retry_delay(res))
            continue

        time.sleep(sleep_time)

LOGIN_HTML = r"""<!DOCTYPE html>
<html lang="zh-CN">
<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
  <title>AimiliVPN - 安全登录</title>
  <link href="https://fonts.googleapis.com/css2?family=Outfit:wght@300;400;500;600;700&display=swap" rel="stylesheet">
  <style>
    :root {
      --bg-dark: #090d16;
      --bg-surface: rgba(15, 23, 42, 0.45);
      --border-color: rgba(255, 255, 255, 0.08);
      --text-primary: #f8fafc;
      --text-secondary: #94a3b8;
      --primary: #6366f1;
      --primary-gradient: linear-gradient(135deg, #6366f1 0%, #4f46e5 100%);
      --primary-hover: linear-gradient(135deg, #4f46e5 0%, #3730a3 100%);
      --success: #10b981;
      --danger: #f43f5e;
    }

    body {
      margin: 0;
      padding: 0;
      font-family: 'Outfit', -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
      background-color: var(--bg-dark);
      background-image:
        radial-gradient(at 0% 0%, rgba(99, 102, 241, 0.15) 0px, transparent 50%),
        radial-gradient(at 100% 0%, rgba(16, 185, 129, 0.08) 0px, transparent 50%);
      height: 100vh;
      display: flex;
      align-items: center;
      justify-content: center;
      overflow: hidden;
    }

    .login-container {
      width: 100%;
      max-width: 400px;
      padding: 24px;
      box-sizing: border-box;
    }

    .login-card {
      background: var(--bg-surface);
      backdrop-filter: blur(16px);
      -webkit-backdrop-filter: blur(16px);
      border: 1px solid var(--border-color);
      border-radius: 20px;
      padding: 40px 32px;
      box-shadow: 0 20px 40px rgba(0, 0, 0, 0.3);
      text-align: center;
      transition: all 0.3s cubic-bezier(0.4, 0, 0.2, 1);
    }

    .brand-logo {
      width: 64px;
      height: 64px;
      background: rgba(99, 102, 241, 0.1);
      border: 1px solid rgba(99, 102, 241, 0.25);
      border-radius: 16px;
      display: flex;
      align-items: center;
      justify-content: center;
      margin: 0 auto 24px auto;
      color: var(--primary);
      position: relative;
    }

    .brand-logo::after {
      content: '';
      position: absolute;
      width: 100%;
      height: 100%;
      border-radius: 16px;
      border: 1px solid var(--success);
      opacity: 0.5;
      animation: ripple 2s infinite ease-out;
    }

    @keyframes ripple {
      0% { transform: scale(1); opacity: 0.5; }
      100% { transform: scale(1.3); opacity: 0; }
    }

    .login-title {
      font-size: 24px;
      font-weight: 700;
      color: var(--text-primary);
      margin: 0 0 8px 0;
      letter-spacing: 0.5px;
    }

    .login-subtitle {
      font-size: 14px;
      color: var(--text-secondary);
      margin: 0 0 32px 0;
    }

    .form-group {
      margin-bottom: 20px;
      text-align: left;
    }

    .form-label {
      display: block;
      font-size: 13px;
      font-weight: 500;
      color: var(--text-secondary);
      margin-bottom: 8px;
      margin-left: 4px;
    }

    .input-wrapper {
      position: relative;
    }

    .input-field {
      width: 100%;
      height: 48px;
      background: rgba(255, 255, 255, 0.03);
      border: 1px solid var(--border-color);
      border-radius: 10px;
      padding: 0 16px;
      box-sizing: border-box;
      color: var(--text-primary);
      font-family: inherit;
      font-size: 15px;
      outline: none;
      transition: all 0.2s ease;
    }

    .input-field:focus {
      border-color: var(--primary);
      box-shadow: 0 0 0 3px rgba(99, 102, 241, 0.2);
      background: rgba(15, 23, 42, 0.6);
    }

    .error-message {
      color: var(--danger);
      font-size: 13px;
      margin-top: 8px;
      min-height: 18px;
      text-align: left;
      margin-left: 4px;
      display: none;
    }

    .login-btn {
      width: 100%;
      height: 48px;
      background: var(--primary-gradient);
      border: none;
      border-radius: 10px;
      color: white;
      font-family: inherit;
      font-size: 15px;
      font-weight: 600;
      cursor: pointer;
      transition: all 0.2s ease;
      display: flex;
      align-items: center;
      justify-content: center;
      gap: 8px;
      box-shadow: 0 4px 12px rgba(99, 102, 241, 0.25);
    }

    .login-btn:hover {
      background: var(--primary-hover);
      transform: translateY(-1px);
      box-shadow: 0 6px 16px rgba(99, 102, 241, 0.35);
    }

    .login-btn:active {
      transform: translateY(1px);
    }

    .login-btn:disabled {
      opacity: 0.6;
      cursor: not-allowed;
      transform: none !important;
    }
  </style>
</head>
<body>
  <div class="login-container">
    <div class="login-card">
      <div class="brand-logo">
        <svg xmlns="http://www.w3.org/2000/svg" width="28" height="28" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2">
          <path stroke-linecap="round" stroke-linejoin="round" d="M12 15v2m-6 4h12a2 2 0 002-2v-6a2 2 0 00-2-2H6a2 2 0 00-2 2v6a2 2 0 002 2zm10-10V7a4 4 0 00-8 0v4h8z" />
        </svg>
      </div>
      <h2 class="login-title">AimiliVPN</h2>
      <p class="login-subtitle">请输入您的管理账号和安全密码以继续</p>

      <form id="login_form" onsubmit="handleLogin(event)">
        <div class="form-group">
          <label class="form-label" for="username">管理账号</label>
          <div class="input-wrapper">
            <input type="text" id="username" name="username" class="input-field" placeholder="请输入管理账号" required autocomplete="username">
          </div>
        </div>
        <div class="form-group" style="margin-top: 16px;">
          <label class="form-label" for="password">安全密码</label>
          <div class="input-wrapper">
            <input type="password" id="password" name="password" class="input-field" placeholder="请输入安全密码" required autocomplete="current-password">
          </div>
          <div id="error_text" class="error-message"></div>
        </div>

        <button type="submit" id="submit_btn" class="login-btn">
          <span>登录</span>
        </button>
      </form>
    </div>
  </div>

  <script>
    async function handleLogin(e) {
      e.preventDefault();
      const uname = document.getElementById("username").value.trim();
      const pwd = document.getElementById("password").value.trim();
      const errorText = document.getElementById("error_text");
      const submitBtn = document.getElementById("submit_btn");

      errorText.style.display = "none";
      submitBtn.disabled = true;
      submitBtn.querySelector("span").textContent = "正在验证...";

      try {
        const response = await fetch("./api/login", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ username: uname, password: pwd })
        });

        const data = await response.json();
        if (response.ok && data.ok) {
          window.location.reload();
        } else {
          errorText.textContent = data.error || "账号或密码不正确，请重新输入";
          errorText.style.display = "block";
          submitBtn.disabled = false;
          submitBtn.querySelector("span").textContent = "登录";
        }
      } catch (err) {
        errorText.textContent = "连接服务器失败，请稍后重试";
        errorText.style.display = "block";
        submitBtn.disabled = false;
        submitBtn.querySelector("span").textContent = "登录";
      }
    }
  </script>
</body>
</html>
"""

INDEX_HTML = r"""<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>AimiliVPN 节点池管理系统</title>
  <style>
    @import url('https://fonts.googleapis.com/css2?family=Outfit:wght@300;400;500;600;700&family=JetBrains+Mono:wght@400;500&display=swap');

    :root {
      --bg-dark: #0b0f19;
      --bg-surface: rgba(22, 30, 49, 0.6);
      --bg-surface-hover: rgba(30, 41, 67, 0.85);
      --border-color: rgba(255, 255, 255, 0.08);
      --border-color-hover: rgba(99, 102, 241, 0.35);
      --text-primary: #f3f4f6;
      --text-secondary: #9ca3af;
      --primary: #6366f1;
      --primary-gradient: linear-gradient(135deg, #6366f1 0%, #4f46e5 100%);
      --primary-hover: linear-gradient(135deg, #4f46e5 0%, #3730a3 100%);
      --success: #10b981;
      --success-gradient: linear-gradient(135deg, #34d399 0%, #059669 100%);
      --danger: #f43f5e;
      --danger-gradient: linear-gradient(135deg, #fb7185 0%, #e11d48 100%);
      --warning: #f59e0b;
      --warning-gradient: linear-gradient(135deg, #fbbf24 0%, #d97706 100%);
      --active-row-bg: rgba(16, 185, 129, 0.06);
      --active-row-border: rgba(16, 185, 129, 0.25);
    }

    body {
      margin: 0;
      font-family: 'Outfit', -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
      background-color: var(--bg-dark);
      background-image:
        radial-gradient(at 0% 0%, rgba(99, 102, 241, 0.15) 0px, transparent 50%),
        radial-gradient(at 100% 0%, rgba(16, 185, 129, 0.08) 0px, transparent 50%),
        radial-gradient(at 50% 100%, rgba(79, 70, 229, 0.05) 0px, transparent 50%);
      background-attachment: fixed;
      color: var(--text-primary);
      min-height: 100vh;
      -webkit-font-smoothing: antialiased;
    }

    header {
      padding: 16px 32px;
      background: rgba(11, 15, 25, 0.7);
      backdrop-filter: blur(20px);
      -webkit-backdrop-filter: blur(20px);
      border-bottom: 1px solid var(--border-color);
      display: flex;
      justify-content: space-between;
      gap: 16px;
      align-items: center;
      position: sticky;
      top: 0;
      z-index: 100;
    }

    .brand {
      display: flex;
      flex-direction: column;
    }

    h1 {
      font-size: 20px;
      font-weight: 700;
      margin: 0;
      background: linear-gradient(135deg, #a5b4fc 0%, #6366f1 100%);
      -webkit-background-clip: text;
      -webkit-text-fill-color: transparent;
      letter-spacing: -0.5px;
      display: flex;
      align-items: center;
      gap: 8px;
    }

    .status {
      font-size: 13px;
      color: var(--text-secondary);
      margin-top: 4px;
      display: flex;
      align-items: center;
      gap: 8px;
    }

    .status-dot {
      width: 8px;
      height: 8px;
      border-radius: 50%;
      background: var(--success);
      box-shadow: 0 0 10px var(--success);
      display: inline-block;
    }

    .btn-group {
      display: flex;
      gap: 12px;
    }

    button, .btn-telegram {
      height: 38px;
      border: 1px solid var(--border-color);
      border-radius: 8px;
      padding: 0 16px;
      font-weight: 600;
      font-size: 13px;
      cursor: pointer;
      transition: all 0.2s cubic-bezier(0.4, 0, 0.2, 1);
      display: inline-flex;
      align-items: center;
      justify-content: center;
      gap: 6px;
      background: rgba(255, 255, 255, 0.04);
      color: var(--text-primary);
      white-space: nowrap;
      text-decoration: none;
      box-sizing: border-box;
    }

    button:hover {
      background: rgba(255, 255, 255, 0.08);
      border-color: rgba(255, 255, 255, 0.15);
      transform: translateY(-1px);
    }

    .btn-telegram {
      background: rgba(43, 162, 223, 0.15);
      border: 1px solid rgba(43, 162, 223, 0.3);
      color: #2ba2df;
    }

    .btn-telegram:hover {
      background: rgba(43, 162, 223, 0.25);
      border-color: rgba(43, 162, 223, 0.5);
      color: #2ba2df;
      transform: translateY(-1px);
    }

    .btn-primary {
      background: var(--primary-gradient);
      color: white;
      border: none;
      box-shadow: 0 4px 12px rgba(99, 102, 241, 0.2);
    }

    .btn-primary:hover {
      background: var(--primary-hover);
      box-shadow: 0 6px 16px rgba(99, 102, 241, 0.35);
    }

    .btn-danger {
      background: var(--danger-gradient);
      color: white;
      border: none;
      box-shadow: 0 4px 12px rgba(244, 63, 94, 0.2);
    }

    .btn-danger:hover {
      opacity: 0.95;
      box-shadow: 0 6px 16px rgba(244, 63, 94, 0.35);
    }

    button:disabled {
      opacity: 0.4;
      cursor: not-allowed;
      transform: none !important;
      box-shadow: none !important;
    }

    main {
      padding: 24px 32px;
      max-width: 1400px;
      margin: 0 auto;
    }

    .active-card {
      background: linear-gradient(135deg, rgba(99, 102, 241, 0.12) 0%, rgba(79, 70, 229, 0.04) 100%);
      backdrop-filter: blur(20px);
      -webkit-backdrop-filter: blur(20px);
      border: 1px solid rgba(99, 102, 241, 0.25);
      border-radius: 16px;
      padding: 24px;
      display: flex;
      justify-content: space-between;
      align-items: center;
      gap: 24px;
      box-shadow: 0 8px 32px rgba(99, 102, 241, 0.12);
      transition: all 0.3s ease;
      width: 100%;
      box-sizing: border-box;
    }

    .active-card-info {
      display: flex;
      align-items: center;
      gap: 20px;
      flex-wrap: wrap;
    }

    .active-card-details {
      display: flex;
      flex-direction: column;
      gap: 6px;
    }

    .active-card-title {
      font-size: 14px;
      font-weight: 700;
      text-transform: uppercase;
      letter-spacing: 1px;
      color: #a5b4fc;
      display: flex;
      align-items: center;
      gap: 8px;
    }

    .active-card-value {
      font-size: 24px;
      font-weight: 700;
      color: var(--text-primary);
    }

    .active-card-meta {
      display: flex;
      gap: 16px;
      font-size: 13px;
      color: var(--text-secondary);
      flex-wrap: wrap;
    }

    .active-card-meta span strong {
      color: var(--text-primary);
    }

    .stats {
      display: grid;
      grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
      gap: 16px;
      margin-bottom: 24px;
    }

    .stat {
      background: var(--bg-surface);
      backdrop-filter: blur(12px);
      -webkit-backdrop-filter: blur(12px);
      border: 1px solid var(--border-color);
      border-radius: 12px;
      padding: 20px;
      transition: all 0.3s cubic-bezier(0.4, 0, 0.2, 1);
      position: relative;
      overflow: hidden;
      display: flex;
      justify-content: space-between;
      align-items: center;
    }

    .stat:hover {
      background: var(--bg-surface-hover);
      border-color: var(--border-color-hover);
      transform: translateY(-2px);
      box-shadow: 0 8px 24px rgba(99, 102, 241, 0.1);
    }

    .stat-info {
      display: flex;
      flex-direction: column;
    }

    .stat strong {
      font-size: 32px;
      font-weight: 700;
      display: block;
      margin-bottom: 4px;
      background: linear-gradient(135deg, #ffffff 0%, #cbd5e1 100%);
      -webkit-background-clip: text;
      -webkit-text-fill-color: transparent;
    }

    .stat span {
      font-size: 13px;
      color: var(--text-secondary);
      font-weight: 500;
    }

    .stat-icon-wrapper {
      width: 44px;
      height: 44px;
      border-radius: 10px;
      background: rgba(255, 255, 255, 0.04);
      display: flex;
      align-items: center;
      justify-content: center;
      border: 1px solid rgba(255, 255, 255, 0.06);
    }

    .stat-icon {
      width: 22px;
      height: 22px;
      color: var(--primary);
    }

    .stat:nth-child(2) .stat-icon { color: var(--warning); }
    .stat:nth-child(3) .stat-icon { color: var(--success); }

    /* New style additions */
    .header-badge-link {
      display: inline-flex;
      align-items: center;
      gap: 6px;
      padding: 4px 10px;
      background: rgba(255, 255, 255, 0.05);
      border: 1px solid var(--border-color);
      border-radius: 6px;
      color: var(--text-secondary);
      text-decoration: none;
      font-size: 12px;
      font-weight: 600;
      transition: all 0.2s ease;
      height: 24px;
      box-sizing: border-box;
    }
    .header-badge-link:hover {
      background: rgba(255, 255, 255, 0.1);
      border-color: var(--border-color-hover);
      color: var(--text-primary);
      transform: translateY(-1px);
    }
    .flex-row-container {
      display: flex;
      gap: 20px;
      flex-wrap: wrap;
      margin-bottom: 24px;
    }
    .flex-row-container > * {
      flex: 1;
      min-width: 320px;
      margin-bottom: 0 !important;
    }
    .vps-recommend-tab {
      position: fixed;
      right: 0;
      top: 50%;
      transform: translateY(-50%);
      width: 38px;
      background: var(--primary-gradient);
      border: 1px solid var(--border-color-hover);
      border-right: none;
      border-radius: 8px 0 0 8px;
      padding: 16px 6px;
      color: white;
      font-weight: 700;
      font-size: 13px;
      line-height: 1.4;
      text-align: center;
      cursor: pointer;
      z-index: 999;
      box-shadow: -4px 0 20px rgba(99, 102, 241, 0.3);
      transition: all 0.3s ease;
      writing-mode: vertical-rl;
      text-orientation: mixed;
      display: flex;
      align-items: center;
      justify-content: center;
      gap: 4px;
    }
    .vps-recommend-tab:hover {
      padding-right: 10px;
      box-shadow: -4px 0 25px rgba(99, 102, 241, 0.5);
    }

    .vps-links {
      display: grid;
      grid-template-columns: repeat(2, 1fr);
      gap: 16px;
    }

    @media (max-width: 576px) {
      .vps-links {
        grid-template-columns: 1fr;
      }
    }

    .vps-item {
      background: rgba(255, 255, 255, 0.02);
      border: 1px solid rgba(255, 255, 255, 0.04);
      border-radius: 12px;
      padding: 20px;
      display: flex;
      flex-direction: column;
      gap: 14px;
      justify-content: space-between;
      transition: all 0.2s cubic-bezier(0.4, 0, 0.2, 1);
      box-shadow: 0 4px 20px rgba(0, 0, 0, 0.15);
    }

    .vps-item:hover {
      background: rgba(255, 255, 255, 0.05);
      border-color: rgba(99, 102, 241, 0.3);
      transform: translateY(-2px);
      box-shadow: 0 8px 30px rgba(99, 102, 241, 0.1);
    }

    .vps-tag {
      font-size: 11px;
      font-weight: 700;
      padding: 4px 10px;
      border-radius: 6px;
      width: fit-content;
      text-transform: uppercase;
      letter-spacing: 0.5px;
    }

    .tag-normal {
      background: rgba(99, 102, 241, 0.15);
      color: #a5b4fc;
      border: 1px solid rgba(99, 102, 241, 0.2);
    }

    .tag-premium {
      background: rgba(16, 185, 129, 0.15);
      color: #6ee7b7;
      border: 1px solid rgba(16, 185, 129, 0.2);
    }

    .vps-desc {
      font-size: 13px;
      color: var(--text-secondary);
      line-height: 1.6;
      flex: 1;
    }

    .vps-btn {
      align-self: stretch;
      text-decoration: none;
      background: rgba(255, 255, 255, 0.05);
      border: 1px solid rgba(255, 255, 255, 0.08);
      color: var(--text-primary);
      font-size: 12px;
      font-weight: 600;
      padding: 8px 16px;
      border-radius: 8px;
      transition: all 0.2s ease;
      text-align: center;
    }

    .vps-item:hover .vps-btn {
      background: var(--primary-gradient);
      border-color: transparent;
      color: white;
      box-shadow: 0 4px 10px rgba(99, 102, 241, 0.2);
    }

    .vps-footer {
      border-top: 1px dashed rgba(255, 255, 255, 0.08);
      padding-top: 12px;
      font-size: 13px;
      color: var(--text-secondary);
      text-align: center;
    }

    .forum-link {
      color: #818cf8;
      font-weight: 700;
      text-decoration: none;
      transition: color 0.2s ease;
    }

    .forum-link:hover {
      color: #a5b4fc;
      text-decoration: underline;
    }

    .toolbar {
      background: var(--bg-surface);
      backdrop-filter: blur(12px);
      -webkit-backdrop-filter: blur(12px);
      border: 1px solid var(--border-color);
      border-radius: 12px;
      padding: 16px;
      margin-bottom: 24px;
      display: flex;
      gap: 16px;
      flex-wrap: wrap;
      align-items: center;
    }

    .toolbar select {
      width: 180px;
      height: 42px;
      background: rgba(255, 255, 255, 0.03);
      border: 1px solid var(--border-color);
      border-radius: 8px;
      padding: 0 12px;
      color: var(--text-primary);
      font-family: inherit;
      font-size: 14px;
      outline: none;
      transition: all 0.2s ease;
      cursor: pointer;
    }

    .toolbar select:focus {
      border-color: var(--primary);
      box-shadow: 0 0 0 2px rgba(99, 102, 241, 0.2);
      background: #0f172a;
    }

    .toolbar input {
      flex: 1;
      min-width: 250px;
      height: 42px;
      background: rgba(255, 255, 255, 0.03);
      border: 1px solid var(--border-color);
      border-radius: 8px;
      padding: 0 16px;
      color: var(--text-primary);
      font-family: inherit;
      font-size: 14px;
      transition: all 0.2s ease;
    }

    .toolbar input:focus {
      outline: none;
      border-color: var(--primary);
      box-shadow: 0 0 0 2px rgba(99, 102, 241, 0.2);
      background: rgba(15, 23, 42, 0.8);
    }

    .table-wrapper {
      background: var(--bg-surface);
      backdrop-filter: blur(12px);
      -webkit-backdrop-filter: blur(12px);
      border: 1px solid var(--border-color);
      border-radius: 16px;
      overflow: hidden;
      box-shadow: 0 8px 32px rgba(0, 0, 0, 0.2);
    }

    .table-container {
      overflow-x: auto;
    }

    table {
      width: 100%;
      border-collapse: collapse;
      text-align: left;
      table-layout: fixed;
    }

    th, td {
      padding: 14px 20px;
      border-bottom: 1px solid var(--border-color);
      font-size: 14px;
    }

    th {
      background: rgba(17, 24, 39, 0.4);
      font-size: 12px;
      font-weight: 700;
      text-transform: uppercase;
      letter-spacing: 0.8px;
      color: var(--text-secondary);
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }

    tr {
      transition: background 0.2s ease;
    }

    tr:hover {
      background: rgba(255, 255, 255, 0.015);
    }

    .active-row {
      background: var(--active-row-bg) !important;
      outline: 2px solid var(--success) !important;
      outline-offset: -2px;
      position: relative;
      z-index: 5;
    }

    .active-row td {
      border-bottom: 1px solid var(--active-row-border);
      border-top: 1px solid var(--active-row-border);
    }

    .badge {
      padding: 4px 10px;
      border-radius: 6px;
      font-size: 12px;
      font-weight: 600;
      display: inline-flex;
      align-items: center;
      gap: 6px;
      border: 1px solid transparent;
    }

    .badge-pulse {
      width: 6px;
      height: 6px;
      border-radius: 50%;
      background: currentColor;
      animation: pulse 1.5s infinite;
      display: inline-block;
    }

    @keyframes pulse {
      0% { transform: scale(0.9); opacity: 1; }
      50% { transform: scale(1.6); opacity: 0.4; }
      100% { transform: scale(0.9); opacity: 1; }
    }

    @keyframes spin {
      from { transform: rotate(0deg); }
      to { transform: rotate(360deg); }
    }

    .available {
      background: rgba(16, 185, 129, 0.1);
      color: #34d399;
      border-color: rgba(16, 185, 129, 0.2);
    }

    .unavailable {
      background: rgba(244, 63, 94, 0.1);
      color: #fb7185;
      border-color: rgba(244, 63, 94, 0.2);
    }

    .not_checked {
      background: rgba(245, 158, 11, 0.1);
      color: #fbbf24;
      border-color: rgba(245, 158, 11, 0.2);
    }

    .current-badge {
      background: rgba(99, 102, 241, 0.15);
      color: #818cf8;
      border-color: rgba(99, 102, 241, 0.3);
    }

    .table-actions {
      display: flex;
      gap: 8px;
    }

    .connect-btn {
      background: transparent;
      color: #818cf8;
      border: 1px solid rgba(99, 102, 241, 0.4);
      border-radius: 6px;
      padding: 0 12px;
      height: 30px;
      font-size: 12px;
      font-weight: 600;
      transition: all 0.2s ease;
      cursor: pointer;
    }

    .connect-btn:hover:not(:disabled) {
      background: var(--primary-gradient);
      color: white;
      border-color: transparent;
      box-shadow: 0 4px 10px rgba(99, 102, 241, 0.3);
    }

    .connect-btn:disabled {
      opacity: 0.3;
      cursor: not-allowed;
    }

    .test-btn {
      background: transparent;
      color: #34d399;
      border: 1px solid rgba(16, 185, 129, 0.4);
      border-radius: 6px;
      padding: 0 12px;
      height: 30px;
      font-size: 12px;
      font-weight: 600;
      cursor: pointer;
      transition: all 0.2s ease;
    }

    .test-btn:hover:not(:disabled) {
      background: var(--success-gradient);
      color: white;
      border-color: transparent;
      box-shadow: 0 4px 10px rgba(16, 185, 129, 0.3);
    }

    .test-btn:disabled {
      opacity: 0.4;
      cursor: not-allowed;
    }

    .mono {
      font-family: 'JetBrains Mono', Consolas, monospace;
      font-size: 13px;
      color: #e2e8f0;
    }

    .latency-val {
      font-weight: 600;
      padding: 2px 6px;
      border-radius: 4px;
      font-size: 12px;
    }

    .latency-good {
      background: rgba(16, 185, 129, 0.1);
      color: #34d399;
    }

    .latency-medium {
      background: rgba(245, 158, 11, 0.1);
      color: #fbbf24;
    }

    .latency-poor {
      background: rgba(244, 63, 94, 0.1);
      color: #fb7185;
    }

    @media (max-width: 768px) {
      header {
        flex-direction: column;
        align-items: flex-start;
        padding: 16px 20px;
      }
      .btn-group {
        width: 100%;
        margin-top: 12px;
      }
      .btn-group button, .btn-group .btn-telegram {
        flex: 1;
      }
      .btn-group .dropdown {
        flex: 1;
        display: flex;
      }
      .btn-group .dropdown button {
        width: 100%;
        flex: 1;
      }
      main {
        padding: 16px 20px;
      }
      .active-card {
        flex-direction: column;
        align-items: flex-start;
        gap: 16px;
      }
      .active-card button {
        width: 100%;
      }
    }

    /* Admin dropdown styles */
    .dropdown {
      position: relative;
      display: inline-block;
    }
    .dropdown-content {
      display: none;
      position: absolute;
      right: 0;
      margin-top: 6px;
      min-width: 140px;
      background: rgba(22, 30, 49, 0.95);
      border: 1px solid var(--border-color);
      border-radius: 8px;
      box-shadow: 0 10px 25px rgba(0,0,0,0.5);
      z-index: 1000;
      overflow: hidden;
      backdrop-filter: blur(10px);
      -webkit-backdrop-filter: blur(10px);
    }
    .dropdown-content a {
      display: flex;
      align-items: center;
      gap: 8px;
      padding: 10px 16px;
      color: var(--text-primary);
      text-decoration: none;
      font-size: 13px;
      font-weight: 500;
      transition: background 0.2s;
    }
    .dropdown-content a:hover {
      background: rgba(255,255,255,0.08);
    }

    /* Modal styles */
    .modal {
      display: none;
      position: fixed;
      z-index: 10000;
      left: 0;
      top: 0;
      width: 100%;
      height: 100%;
      overflow: auto;
      background-color: rgba(9, 13, 22, 0.7);
      backdrop-filter: blur(8px);
      -webkit-backdrop-filter: blur(8px);
      align-items: center;
      justify-content: center;
    }
    .modal-content {
      background: rgba(22, 30, 49, 0.9);
      border: 1px solid var(--border-color);
      border-radius: 20px;
      width: 90%;
      max-width: 480px;
      padding: 32px;
      box-shadow: 0 20px 50px rgba(0, 0, 0, 0.5);
      position: relative;
      box-sizing: border-box;
      animation: modalFadeIn 0.3s cubic-bezier(0.4, 0, 0.2, 1);
    }
    @keyframes modalFadeIn {
      from { transform: scale(0.95); opacity: 0; }
      to { transform: scale(1); opacity: 1; }
    }

    /* Inputs in settings */
    .form-group {
      margin-bottom: 20px;
      text-align: left;
    }
    .form-label {
      display: block;
      font-size: 13px;
      font-weight: 500;
      color: var(--text-secondary);
      margin-bottom: 8px;
      margin-left: 4px;
    }
    .input-field {
      width: 100%;
      height: 40px;
      background: rgba(255, 255, 255, 0.03);
      border: 1px solid var(--border-color);
      border-radius: 8px;
      padding: 0 12px;
      box-sizing: border-box;
      color: var(--text-primary);
      font-family: inherit;
      font-size: 14px;
      outline: none;
      transition: all 0.2s ease;
    }
    .input-field:focus {
      border-color: var(--primary);
      box-shadow: 0 0 0 3px rgba(99, 102, 241, 0.2);
      background: rgba(15, 23, 42, 0.6);
    }
    select option {
      background-color: #0f172a;
      color: #f8fafc;
    }

    /* Option Card Styles for Proxy/Routing Settings */
    .option-group {
      display: grid;
      grid-template-columns: repeat(3, 1fr);
      gap: 10px;
      margin-top: 6px;
    }

    @media (max-width: 480px) {
      .option-group {
        grid-template-columns: 1fr;
      }
    }

    .option-card {
      background: rgba(255, 255, 255, 0.02);
      border: 1px solid var(--border-color);
      border-radius: 10px;
      padding: 12px 14px;
      cursor: pointer;
      transition: all 0.2s cubic-bezier(0.4, 0, 0.2, 1);
      user-select: none;
      position: relative;
      text-align: left;
    }

    .option-card:hover {
      background: rgba(255, 255, 255, 0.05);
      border-color: rgba(99, 102, 241, 0.25);
      transform: translateY(-1px);
    }

    .option-card.active {
      background: rgba(99, 102, 241, 0.08);
      border-color: var(--primary);
      box-shadow: 0 0 12px rgba(99, 102, 241, 0.15);
    }

    .option-card-title {
      font-size: 13px;
      font-weight: 600;
      color: var(--text-primary);
      margin-bottom: 4px;
    }

    .option-card-desc {
      font-size: 11px;
      color: var(--text-secondary);
      line-height: 1.3;
    }
  </style>
</head>
<body>
<header>
  <div class="brand">
    <h1>
      <svg xmlns="http://www.w3.org/2000/svg" style="width:24px; height:24px; color:#818cf8;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2.5"><path stroke-linecap="round" stroke-linejoin="round" d="M9 12l2 2 4-4m5.618-4.016A11.955 11.955 0 0112 2.944a11.955 11.955 0 01-8.618 3.04A12.02 12.02 0 003 9c0 5.591 3.824 10.29 9 11.622 5.176-1.332 9-6.03 9-11.622 0-1.042-.133-2.052-.382-3.016z" /></svg>
      AimiliVPN 节点管理系统
    </h1>
    <div id="status" class="status" style="display: none;"><span class="status-dot"></span>服务加载中...</div>
  </div>
  <div class="btn-group">

    <div class="dropdown">
      <button id="github_btn" class="btn-primary" style="background: rgba(255, 255, 255, 0.08); border: 1px solid var(--border-color); color: var(--text-primary);">
        <svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" fill="currentColor" viewBox="0 0 16 16" style="vertical-align: middle; margin-right: 4px;"><path d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27.68 0 1.36.09 2 .27 1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.012 8.012 0 0 0 16 8c0-4.42-3.58-8-8-8z"/></svg>
        GITHUB
        <svg xmlns="http://www.w3.org/2000/svg" style="width:12px; height:12px; margin-left: 2px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="3"><path stroke-linecap="round" stroke-linejoin="round" d="M19 9l-7 7-7-7" /></svg>
      </button>
      <div id="github_dropdown" class="dropdown-content">
        <a href="https://github.com/Guli-Joy/aimili-vpngate" target="_blank">源码仓库</a>
      </div>
    </div>
    <button id="refresh" class="btn-primary" style="background: var(--success-gradient);">
      <svg xmlns="http://www.w3.org/2000/svg" style="width:16px; height:16px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M4 4v5h.582m15.356 2A8.001 8.001 0 1121.21 8H18.5" /></svg>
      更新节点
    </button>
    <div class="dropdown">
      <button id="admin_btn" class="btn-primary" style="background: rgba(255, 255, 255, 0.08); border: 1px solid var(--border-color); color: var(--text-primary);">
        <svg xmlns="http://www.w3.org/2000/svg" style="width:16px; height:16px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M16 7a4 4 0 11-8 0 4 4 0 018 0zM12 14a7 7 0 00-7 7h14a7 7 0 00-7-7z" /></svg>
        管理员
        <svg xmlns="http://www.w3.org/2000/svg" style="width:12px; height:12px; margin-left: 2px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="3"><path stroke-linecap="round" stroke-linejoin="round" d="M19 9l-7 7-7-7" /></svg>
      </button>
      <div id="admin_dropdown" class="dropdown-content">
        <a href="javascript:void(0)" onclick="openCredentialsModal()">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:14px; height:14px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M12 15v2m-6 4h12a2 2 0 002-2v-6a2 2 0 00-2-2H6a2 2 0 00-2 2v6a2 2 0 002 2zm10-10V7a4 4 0 00-8 0v4h8z" /></svg>
          网页安全
        </a>
        <a href="javascript:void(0)" onclick="openNetworkModal()">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:14px; height:14px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M10.325 4.317c.426-1.756 2.924-1.756 3.35 0a1.724 1.724 0 002.573 1.066c1.543-.94 3.31.826 2.37 2.37a1.724 1.724 0 001.065 2.572c1.756.426 1.756 2.924 0 3.35a1.724 1.724 0 00-1.066 2.573c.94 1.543-.826 3.31-2.37 2.37a1.724 1.724 0 00-2.572 1.065c-.426 1.756-2.924 1.756-3.35 0a1.724 1.724 0 00-2.573-1.066c-1.543.94-3.31-.826-2.37-2.37a1.724 1.724 0 00-1.065-2.572c-1.756-.426-1.756-2.924 0-3.35a1.724 1.724 0 001.066-2.573c-.94-1.543.826-3.31 2.37-2.37.996.608 2.296.07 2.572-1.065z" /><path stroke-linecap="round" stroke-linejoin="round" d="M15 12a3 3 0 11-6 0 3 3 0 016 0z" /></svg>
          代理设置
        </a>
        <a href="javascript:void(0)" onclick="openGatewayModal()">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:14px; height:14px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M19 11H5m14 0a2 2 0 012 2v6a2 2 0 01-2 2H5a2 2 0 01-2-2v-6a2 2 0 012-2m14 0V9a2 2 0 00-2-2M5 11V9a2 2 0 012-2m0 0V5a2 2 0 012-2h6a2 2 0 012 2v2M7 7h10" /></svg>
          网关设置
        </a>
        <a href="javascript:void(0)" onclick="openExitSlotsModal()">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:14px; height:14px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M3.055 11H5a2 2 0 012 2v1a2 2 0 002 2 2 2 0 012 2v2.945M8 3.935V5.5A2.5 2.5 0 0010.5 8h.5a2 2 0 012 2 2 2 0 104 0 2 2 0 012-2h1.064M15 20.488V18a2 2 0 012-2h3.064M21 12a9 9 0 11-18 0 9 9 0 0118 0z" /></svg>
          多出口住宅IP
        </a>
        <a href="javascript:void(0)" onclick="openLogsModal()">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:14px; height:14px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M9 12h6m-6 4h6m2 5H7a2 2 0 01-2-2V5a2 2 0 012-2h5.586a1 1 0 01.707.293l5.414 5.414a1 1 0 01.293.707V19a2 2 0 01-2 2z" /></svg>
          日志
        </a>
        <a href="javascript:void(0)" onclick="logoutAdmin()" style="color: var(--danger); border-top: 1px solid rgba(255,255,255,0.05);">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:14px; height:14px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M17 16l4-4m0 0l-4-4m4 4H7m6 4v1a3 3 0 01-3 3H6a3 3 0 01-3-3V7a3 3 0 013-3h4a3 3 0 013 3v1" /></svg>
          退出
        </a>
      </div>
    </div>
  </div>
</header>
<main>

    <!-- 当前连接活动节点卡片 -->
    <section class="active-node-section" id="active_node_card" style="margin-bottom: 24px;">
      <!-- Rendered dynamically by render() -->
    </section>

  <section id="node_summary" style="display:flex; align-items:center; gap:18px; flex-wrap:wrap; margin-bottom:16px; padding:13px 16px; background:var(--bg-surface); border:1px solid var(--border-color); border-radius:12px; color:var(--text-secondary); font-size:13px;">
    <span>VPNGate 官方：<strong id="official_node_count" style="color:var(--text-primary);">0</strong> 个节点 / <strong id="official_country_count" style="color:var(--text-primary);">0</strong> 个国家</span>
    <span>当前展示：<strong id="current_node_count" style="color:var(--success);">0</strong> 个有效节点 / <strong id="current_country_count" style="color:var(--success);">0</strong> 个国家</span>
    <span id="country_refresh_status" style="margin-left:auto; color:var(--text-secondary);">国家补充：空闲</span>
  </section>

  <section class="toolbar">
    <select id="country_filter">
      <option value="">现有国家：全部</option>
    </select>
    <select id="supplement_country" title="从 VPNGate 最新官方目录选择要补充的国家">
      <option value="">补充国家：请选择</option>
    </select>
    <button id="btn_supplement_country" class="btn-primary" type="button" style="height:42px; padding:0 16px; border-radius:8px; white-space:nowrap;">补充所选国家</button>
    <select id="ip_type_filter">
      <option value="">所有IP类型</option>
      <option value="residential">住宅IP</option>
      <option value="hosting">机房IP</option>
    </select>
    <button id="btn_exit_slots" class="toolbar-btn" type="button" onclick="toggleExitSlotsPanel()" style="margin-left: auto; height: 42px; gap: 6px;">
      <svg xmlns="http://www.w3.org/2000/svg" style="width:16px; height:16px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M3.055 11H5a2 2 0 012 2v1a2 2 0 002 2 2 2 0 012 2v2.945M8 3.935V5.5A2.5 2.5 0 0010.5 8h.5a2 2 0 012 2 2 2 0 104 0 2 2 0 012-2h1.064M15 20.488V18a2 2 0 012-2h3.064M21 12a9 9 0 11-18 0 9 9 0 0118 0z" /></svg>
      多出口住宅IP
    </button>
    <button id="btn_favorites" class="toolbar-btn" type="button" onclick="toggleFavoritesView()" style="height: 42px; gap: 6px;">
      <svg xmlns="http://www.w3.org/2000/svg" style="width:16px; height:16px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2">
        <path stroke-linecap="round" stroke-linejoin="round" d="M11.049 2.927c.3-.921 1.603-.921 1.902 0l1.519 4.674a1 1 0 00.95.69h4.907c.961 0 1.371 1.24.588 1.81l-3.97 2.883a1 1 0 00-.364 1.118l1.518 4.674c.3.922-.755 1.688-1.538 1.118l-3.971-2.883a1 1 0 00-1.175 0l-3.97 2.883c-.783.57-1.838-.197-1.538-1.118l1.518-4.674a1 1 0 00-.364-1.118l-3.97-2.883c-.783-.57-.372-1.81.588-1.81h4.906a1 1 0 00.951-.69l1.519-4.674z" />
      </svg>
      收藏菜单
    </button>
  </section>

  <!-- 多出口住宅 IP 内联面板（集成在主界面，由工具栏「多出口住宅IP」按钮或管理员菜单切换显示） -->
  <div id="exit_slots_panel" style="display: none; background: rgba(22, 30, 49, 0.85); backdrop-filter: blur(10px); -webkit-backdrop-filter: blur(10px); border: 1px solid var(--border-color); border-radius: 16px; padding: 20px; margin-bottom: 20px; animation: modalFadeIn 0.25s ease-out;">
    <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 16px;">
      <h3 style="margin: 0; font-size: 16px; font-weight: 700; color: var(--text-primary); display: flex; align-items: center; gap: 8px;">
        <svg xmlns="http://www.w3.org/2000/svg" style="width:18px; height:18px; color: var(--primary);" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M3.055 11H5a2 2 0 012 2v1a2 2 0 002 2 2 2 0 012 2v2.945M8 3.935V5.5A2.5 2.5 0 0010.5 8h.5a2 2 0 012 2 2 2 0 104 0 2 2 0 012-2h1.064M15 20.488V18a2 2 0 012-2h3.064M21 12a9 9 0 11-18 0 9 9 0 0118 0z" /></svg>
        多出口住宅 IP
      </h3>
      <button type="button" onclick="toggleExitSlotsPanel()" style="background: transparent; border: none; padding: 4px; cursor: pointer; color: var(--text-secondary); width: 28px; height: 28px; display: flex; align-items: center; justify-content: center; border-radius: 50%;" onmouseover="this.style.background='rgba(255,255,255,0.05)'" onmouseout="this.style.background='transparent'">
        <svg xmlns="http://www.w3.org/2000/svg" style="width:18px; height:18px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2.5"><path stroke-linecap="round" stroke-linejoin="round" d="M6 18L18 6M6 6l12 12" /></svg>
      </button>
    </div>

    <div id="exit_slots_error" style="color: var(--danger); font-size: 13px; margin-bottom: 12px; padding: 8px 12px; background: rgba(244,63,94,0.1); border: 1px solid rgba(244,63,94,0.2); border-radius: 6px; display: none;"></div>
    <div id="exit_slots_success" style="color: var(--success); font-size: 13px; margin-bottom: 12px; padding: 8px 12px; background: rgba(16,185,129,0.1); border: 1px solid rgba(16,185,129,0.2); border-radius: 6px; display: none;"></div>

    <div style="font-size: 12px; color: var(--text-secondary); line-height: 1.5; padding: 10px 12px; background: rgba(255,255,255,0.02); border: 1px solid rgba(255,255,255,0.05); border-radius: 6px; margin-bottom: 16px;">
      每个出口槽位 = 一条独立 VPN 隧道 + 一个独立本地代理端口，连接不同住宅节点，互不影响。也可在下方节点列表用「多出口▾」把指定 IP 指派到槽位。再把端口配置进 3x-ui 的多 outbound 即可实现「每入站一个住宅 IP」。
    </div>

    <form id="exit_slots_form" onsubmit="saveExitSlots(event)">
      <div style="display: grid; grid-template-columns: 1fr 1fr; gap: 12px; margin-bottom: 14px;">
        <div class="form-group">
          <label class="form-label" for="slot_count">出口数量 (0 = 关闭)</label>
          <input type="number" id="slot_count" class="input-field" min="0" max="16" value="0">
        </div>
        <div class="form-group">
          <label class="form-label" for="slot_country">国家过滤 (留空=不限)</label>
          <input type="text" id="slot_country" class="input-field" placeholder="如 JP 或 JP,KR">
        </div>
      </div>
      <div class="form-group" style="margin-bottom: 14px;">
        <label class="form-label" for="slot_isp">运营商(ISP)过滤 (留空=不限，全局默认)</label>
        <input type="text" id="slot_isp" class="input-field" placeholder="如 NTT,So-net,KDDI（逗号分隔，匹配运营主体）">
      </div>
      <div class="form-group" style="margin-bottom: 14px; display: flex; align-items: center; gap: 8px;">
        <input type="checkbox" id="slot_residential" checked style="width: 16px; height: 16px; cursor: pointer;">
        <label for="slot_residential" style="font-size: 13px; color: var(--text-secondary); cursor: pointer; margin: 0;">仅使用住宅/移动 IP（推荐；关闭则允许机房 IP 补位）</label>
      </div>
      <div style="display: flex; gap: 12px; justify-content: flex-end; margin-bottom: 8px;">
        <button type="button" onclick="exportThreeXui()" style="height: 40px; padding: 0 16px; font-weight: 600; border-radius: 8px; border: 1px solid var(--border-color); background: transparent; color: var(--text-primary); cursor: pointer;">导出 3x-ui 配置</button>
        <button type="submit" id="exit_slots_submit_btn" class="btn-primary" style="height: 40px; padding: 0 20px; font-weight: 600; border-radius: 8px;">应用</button>
      </div>
    </form>

    <div id="exit_slots_list" style="margin-top: 8px; max-height: 360px; overflow-y: auto;">
      <div style="color: var(--text-secondary); font-size: 13px; text-align: center; padding: 16px;">正在加载槽位状态...</div>
    </div>

    <div id="exit_slots_3xui_wrap" style="display:none; margin-top: 14px;">
      <label class="form-label">3x-ui / Xray 出站配置（合并到你的 Xray 配置，routing 里 inboundTag 改成实际入站标签）</label>
      <textarea id="exit_slots_3xui" readonly style="width:100%; height: 160px; font-family: monospace; font-size: 11px; background: rgba(0,0,0,0.25); border: 1px solid var(--border-color); color: var(--text-primary); border-radius: 8px; padding: 10px; resize: vertical;"></textarea>
      <div style="text-align:right; margin-top:6px;">
        <button type="button" onclick="copyThreeXui()" style="height: 32px; padding: 0 14px; font-size: 12px; font-weight: 600; border-radius: 6px; border: 1px solid var(--border-color); background: transparent; color: var(--text-primary); cursor: pointer;">复制</button>
      </div>
    </div>
  </div>
  <div id="favorites_panel" style="display: none; background: rgba(22, 30, 49, 0.85); backdrop-filter: blur(10px); -webkit-backdrop-filter: blur(10px); border: 1px solid var(--border-color); border-radius: 16px; padding: 20px; margin-bottom: 20px; animation: modalFadeIn 0.25s ease-out;">
    <div style="display: flex; flex-direction: column; gap: 16px;">
      <div style="display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 16px;">
        <div style="display: flex; flex-direction: column; gap: 4px;">
          <span style="font-size: 15px; font-weight: 600; color: var(--text-primary); display: flex; align-items: center; gap: 6px;">
            ⭐ 收藏专属管理面板
          </span>
          <span style="font-size: 13px; color: var(--text-secondary);">
            在这里管理您的收藏节点过滤，以及设置出站连接漂移策略。
          </span>
        </div>
        <div style="display: flex; gap: 12px; align-items: center;">
          <button id="btn_toggle_fav_routing" type="button" class="toolbar-btn" style="height: 36px; padding: 0 14px; font-size: 13px; border-radius: 6px;" onclick="toggleFavRouting()">
            启用仅用收藏出站
          </button>
        </div>
      </div>

      <div style="border-top: 1px solid rgba(255,255,255,0.06); padding-top: 16px;">
        <label style="display: flex; align-items: flex-start; gap: 10px; cursor: pointer; user-select: none;">
          <input type="checkbox" id="fav_fail_fallback_checkbox" style="margin-top: 3px; cursor: pointer;" onchange="handleFavFallbackChange(this.checked)" checked />
          <div style="display: flex; flex-direction: column; gap: 2px;">
            <span style="font-size: 14px; font-weight: 500; color: var(--text-primary);">收藏节点失效后自动切换其他（非收藏）可用节点</span>
            <span style="font-size: 12px; color: var(--text-secondary);">勾选此项，当所有收藏节点不可用时，系统将自动使用其他最快的非收藏可用节点，保障网络连接不中断。</span>
          </div>
        </label>
        <div id="fav_fallback_warning" style="display: none; margin-top: 12px; padding: 10px 14px; background: rgba(244, 63, 94, 0.1); border: 1px solid rgba(244, 63, 94, 0.25); border-radius: 8px; font-size: 12px; color: var(--danger); line-height: 1.4; animation: modalFadeIn 0.2s ease-out;">
          ⚠️ <strong>警告</strong>：您已取消勾选此项。如果当前收藏的节点均不可用，系统将<strong>无法切换</strong>到其他可用节点，可能导致网络<strong>彻底断开连接</strong>！
        </div>
      </div>
    </div>
  </div>

  <div class="table-wrapper">
    <div class="table-container">
      <table>
        <thead>
          <tr>
            <th style="width: 90px;">状态</th>
            <th style="width: 220px;">IP 地址 : 端口</th>
            <th>物理位置</th>
            <th>运营主体 / ISP</th>
            <th style="width: 110px;">IP 类型</th>
            <th style="width: 180px;">操作</th>
          </tr>
        </thead>
        <tbody id="rows"></tbody>
      </table>
    </div>

    <!-- 分页控制栏 -->
    <div class="pagination-container" style="padding: 16px; display: none; justify-content: space-between; align-items: center; border-top: 1px solid var(--border-color); flex-wrap: wrap; gap: 12px;">
      <div style="font-size: 13px; color: var(--text-secondary);">
        显示第 <span id="page_start" style="color: var(--text-primary); font-weight:600;">0</span> - <span id="page_end" style="color: var(--text-primary); font-weight:600;">0</span> 条，共 <span id="filtered_count" style="color: var(--text-primary); font-weight:600;">0</span> 条备选节点
      </div>
      <div style="display: flex; gap: 8px; align-items: center;">
        <button id="btn_first_page" class="connect-btn" style="height: 32px; padding: 0 10px;">首页</button>
        <button id="btn_prev_page" class="connect-btn" style="height: 32px; padding: 0 10px;">上一页</button>
        <span style="font-size: 13px; color: var(--text-secondary); margin: 0 8px;">
          页码 <strong id="current_page_val" style="color: var(--primary);">1</strong> / <strong id="total_pages_val">1</strong>
        </span>
        <button id="btn_next_page" class="connect-btn" style="height: 32px; padding: 0 10px;">下一页</button>
        <button id="btn_last_page" class="connect-btn" style="height: 32px; padding: 0 10px;">尾页</button>
      </div>
    </div>
  </div>

  <!-- Credentials Modal (网页安全设置) -->
  <div id="credentials_modal" class="modal">
    <div class="modal-content">
      <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 24px;">
        <h3 style="margin: 0; font-size: 18px; font-weight: 700; color: var(--text-primary); display: flex; align-items: center; gap: 8px;">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:20px; height:20px; color: var(--primary);" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M12 15v2m-6 4h12a2 2 0 002-2v-6a2 2 0 00-2-2H6a2 2 0 00-2 2v6a2 2 0 002 2zm10-10V7a4 4 0 00-8 0v4h8z" /></svg>
          网页安全
        </h3>
        <button type="button" onclick="closeCredentialsModal()" style="background: transparent; border: none; padding: 4px; cursor: pointer; color: var(--text-secondary); width: 28px; height: 28px; display: flex; align-items: center; justify-content: center; border-radius: 50%;" onmouseover="this.style.background='rgba(255,255,255,0.05)'" onmouseout="this.style.background='transparent'">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:18px; height:18px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2.5"><path stroke-linecap="round" stroke-linejoin="round" d="M6 18L18 6M6 6l12 12" /></svg>
        </button>
      </div>

      <div id="credentials_error" style="color: var(--danger); font-size: 13px; margin-bottom: 16px; padding: 8px 12px; background: rgba(244,63,94,0.1); border: 1px solid rgba(244,63,94,0.2); border-radius: 6px; display: none;"></div>
      <div id="credentials_success" style="color: var(--success); font-size: 13px; margin-bottom: 16px; padding: 8px 12px; background: rgba(16,185,129,0.1); border: 1px solid rgba(16,185,129,0.2); border-radius: 6px; display: none;"></div>

      <form id="credentials_form" onsubmit="saveCredentials(event)">
        <div class="form-group" style="margin-bottom: 12px;">
          <label class="form-label" for="cred_username">管理账号</label>
          <input type="text" id="cred_username" class="input-field" required placeholder="请输入管理账号">
        </div>

        <div class="form-group" style="margin-bottom: 12px;">
          <label class="form-label" for="cred_password">安全密码</label>
          <input type="password" id="cred_password" class="input-field" placeholder="留空则保留当前密码">
        </div>

        <div class="form-group" style="margin-bottom: 12px;">
          <label class="form-label" for="cred_port">网页管理端口</label>
          <input type="number" id="cred_port" class="input-field" required min="1" max="65535" placeholder="8787">
        </div>

        <div class="form-group" style="margin-bottom: 20px;">
          <label class="form-label" for="cred_suffix">登录安全后缀 (仅字母和数字)</label>
          <input type="text" id="cred_suffix" class="input-field" required pattern="[A-Za-z0-9]+" placeholder="EJsW2EeBo9lY">
        </div>

        <div style="display: flex; gap: 12px; justify-content: flex-end;">
          <button type="button" onclick="closeCredentialsModal()" style="height: 40px; padding: 0 16px; font-weight: 600; border-radius: 8px; border: 1px solid var(--border-color); background: transparent; color: var(--text-secondary); cursor: pointer;">取消</button>
          <button type="submit" id="credentials_submit_btn" class="btn-primary" style="height: 40px; padding: 0 20px; font-weight: 600; border-radius: 8px;">保存修改</button>
        </div>
      </form>
    </div>
  </div>

  <!-- Network Modal (代理及网络设置，包括出站路由) -->
  <div id="network_modal" class="modal">
    <div class="modal-content" style="max-width: 480px;">
      <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 24px;">
        <h3 style="margin: 0; font-size: 18px; font-weight: 700; color: var(--text-primary); display: flex; align-items: center; gap: 8px;">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:20px; height:20px; color: var(--primary);" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M10.325 4.317c.426-1.756 2.924-1.756 3.35 0a1.724 1.724 0 002.573 1.066c1.543-.94 3.31.826 2.37 2.37a1.724 1.724 0 001.065 2.572c1.756.426 1.756 2.924 0 3.35a1.724 1.724 0 00-1.066 2.573c.94 1.543-.826 3.31-2.37 2.37a1.724 1.724 0 00-2.572 1.065c-.426 1.756-2.924 1.756-3.35 0a1.724 1.724 0 00-2.573-1.066c-1.543.94-3.31-.826-2.37-2.37a1.724 1.724 0 00-1.065-2.572c-1.756-.426-1.756-2.924 0-3.35a1.724 1.724 0 001.066-2.573c-.94-1.543.826-3.31 2.37-2.37.996.608 2.296.07 2.572-1.065z" /><path stroke-linecap="round" stroke-linejoin="round" d="M15 12a3 3 0 11-6 0 3 3 0 016 0z" /></svg>
          代理设置
        </h3>
        <button type="button" onclick="closeNetworkModal()" style="background: transparent; border: none; padding: 4px; cursor: pointer; color: var(--text-secondary); width: 28px; height: 28px; display: flex; align-items: center; justify-content: center; border-radius: 50%;" onmouseover="this.style.background='rgba(255,255,255,0.05)'" onmouseout="this.style.background='transparent'">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:18px; height:18px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2.5"><path stroke-linecap="round" stroke-linejoin="round" d="M6 18L18 6M6 6l12 12" /></svg>
        </button>
      </div>

      <div id="network_error" style="color: var(--danger); font-size: 13px; margin-bottom: 16px; padding: 8px 12px; background: rgba(244,63,94,0.1); border: 1px solid rgba(244,63,94,0.2); border-radius: 6px; display: none;"></div>
      <div id="network_success" style="color: var(--success); font-size: 13px; margin-bottom: 16px; padding: 8px 12px; background: rgba(16,185,129,0.1); border: 1px solid rgba(16,185,129,0.2); border-radius: 6px; display: none;"></div>

      <form id="network_form" onsubmit="saveNetwork(event)">
        <div class="form-group" style="margin-bottom: 16px;">
          <label class="form-label" for="net_proxy_port">HTTP/SOCKS5 代理出站端口</label>
          <input type="number" id="net_proxy_port" class="input-field" required min="1024" max="65535" placeholder="7928">
        </div>

        <div style="border-top: 1px dashed rgba(255,255,255,0.08); padding-top: 16px; margin-bottom: 16px;">
          <div class="form-group" style="margin-bottom: 16px;">
            <label class="form-label">IP 出站路由模式</label>
            <input type="hidden" id="net_routing_mode" value="auto">
            <div class="option-group" id="routing_mode_group">
              <div class="option-card active" data-value="auto" onclick="setRoutingMode('auto')">
                <div class="option-card-title">自动配置</div>
                <div class="option-card-desc">智能切换，最稳定</div>
              </div>
              <div class="option-card" data-value="fixed_ip" onclick="setRoutingMode('fixed_ip')">
                <div class="option-card-title">固定 IP</div>
                <div class="option-card-desc">锁定IP，不自动切换</div>
              </div>
              <div class="option-card" data-value="fixed_region" onclick="setRoutingMode('fixed_region')">
                <div class="option-card-title">固定地区</div>
                <div class="option-card-desc">锁定特定国家地区</div>
              </div>
            </div>
          </div>

          <div id="net_force_country_group" class="form-group" style="margin-bottom: 16px; display: none;">
            <label class="form-label" for="net_force_country">锁定国家地区</label>
            <select id="net_force_country" class="input-field" style="background: rgba(255, 255, 255, 0.03); border: 1px solid var(--border-color); color: var(--text-primary); outline: none; cursor: pointer; width: 100%; height: 40px; border-radius: 8px; padding: 0 12px;">
              <option value="">正在加载节点国家...</option>
            </select>
          </div>

          <div class="form-group" style="margin-bottom: 16px;">
            <label class="form-label">IP 出站类型过滤</label>
            <input type="hidden" id="net_routing_ip_type" value="all">
            <div class="option-group" id="routing_ip_type_group">
              <div class="option-card active" data-value="all" onclick="setRoutingIpType('all')">
                <div class="option-card-title">所有IP</div>
                <div class="option-card-desc">机房 + 住宅</div>
              </div>
              <div class="option-card" data-value="residential" onclick="setRoutingIpType('residential')">
                <div class="option-card-title">住宅IP</div>
                <div class="option-card-desc">静态家宽</div>
              </div>
              <div class="option-card" data-value="hosting" onclick="setRoutingIpType('hosting')">
                <div class="option-card-title">机房IP</div>
                <div class="option-card-desc">普通机房</div>
              </div>
            </div>
          </div>

          <div class="form-group" style="margin-bottom: 16px;">
            <label class="form-label" for="net_routing_isp">运营商(ISP)过滤（留空=不限）</label>
            <input type="text" id="net_routing_isp" class="input-field" placeholder="如 NTT,So-net,KDDI,SoftBank（逗号分隔，匹配运营主体）">
            <div style="font-size: 11px; color: var(--text-secondary); margin-top: 4px; line-height: 1.4;">仅自动切换到运营主体/ASN 含上述关键字的节点。配合「固定地区」即可实现「只切某地区某运营商」的纯净住宅出口。</div>
          </div>

          <div id="net_routing_warning" style="font-size: 12px; color: var(--text-secondary); line-height: 1.4; padding: 8px 12px; background: rgba(255, 255, 255, 0.02); border: 1px solid rgba(255, 255, 255, 0.05); border-radius: 6px; margin-top: 8px;">
            ℹ️ <strong>自动配置</strong>：全自动测试并选择最佳IP。在使用过程中，如果当前连接节点没有失效，将不再更换IP；如果当前节点失效，系统将立刻秒级自动漂移到其他最快的可用节点。
          </div>
        </div>

        <div style="display: flex; gap: 12px; justify-content: flex-end;">
          <button type="button" onclick="closeNetworkModal()" style="height: 40px; padding: 0 16px; font-weight: 600; border-radius: 8px; border: 1px solid var(--border-color); background: transparent; color: var(--text-secondary); cursor: pointer;">取消</button>
          <button type="submit" id="network_submit_btn" class="btn-primary" style="height: 40px; padding: 0 20px; font-weight: 600; border-radius: 8px;">保存修改</button>
        </div>
      </form>
    </div>
  </div>

  <!-- VPS 购买推荐 Modal -->
  <div id="vps_recommend_modal" class="modal">
    <div class="modal-content" style="max-width: 640px;">
      <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 24px;">
        <h3 style="margin: 0; font-size: 18px; font-weight: 700; color: var(--text-primary); display: flex; align-items: center; gap: 8px;">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:20px; height:20px; color: var(--warning);" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M9.663 17h4.673M12 3v1m6.364.364l-.707.707M21 12h-1M4 12H3m3.343-5.657l-.707-.707m2.828 9.9a5 5 0 117.072 0l-.548.547A3.374 3.374 0 0014 18.469V19a2 2 0 11-4 0v-.531c0-.895-.356-1.754-.988-2.386l-.548-.547z" /></svg>
          VPS 购买推荐
        </h3>
        <button type="button" onclick="closeVpsModal()" style="background: transparent; border: none; padding: 4px; cursor: pointer; color: var(--text-secondary); width: 28px; height: 28px; display: flex; align-items: center; justify-content: center; border-radius: 50%;" onmouseover="this.style.background='rgba(255,255,255,0.05)'" onmouseout="this.style.background='transparent'">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:18px; height:18px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2.5"><path stroke-linecap="round" stroke-linejoin="round" d="M6 18L18 6M6 6l12 12" /></svg>
        </button>
      </div>

      <div class="vps-links">
        <div class="vps-item">
          <span class="vps-tag tag-normal">RNVPS (RackNerd) 推荐</span>
          <span class="vps-desc">超低折扣价格，性价比极高，日常使用实惠方便，海外多机房可选，非常适合普通大众用户。</span>
          <a href="https://my.racknerd.com/aff.php?aff=18708" target="_blank" class="vps-btn">点击进入官网</a>
        </div>
        <div class="vps-item">
          <span class="vps-tag tag-premium">搬瓦工 (Bandwagon) 推荐</span>
          <span class="vps-desc">直连三网顶级专线，经典高带宽 CN2 GIA/9929 优化线路，极致速度且超凡稳定，高端用户首选。</span>
          <a href="https://bandwagonhost.com/aff.php?aff=81790" target="_blank" class="vps-btn">点击进入官网</a>
        </div>
      </div>
    </div>
  </div>

  <div class="vps-recommend-tab" onclick="openVpsModal()">VPS购买推荐</div>

  <!-- Gateway Modal (网关自检与代理测试) -->
  <div id="gateway_modal" class="modal">
    <div class="modal-content" style="max-width: 600px; width: 90%;">
      <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 20px;">
        <h3 style="margin: 0; font-size: 18px; font-weight: 700; color: var(--text-primary); display: flex; align-items: center; gap: 8px;">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:20px; height:20px; color: var(--primary);" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M19 11H5m14 0a2 2 0 012 2v6a2 2 0 01-2 2H5a2 2 0 01-2-2v-6a2 2 0 012-2m14 0V9a2 2 0 00-2-2M5 11V9a2 2 0 012-2m0 0V5a2 2 0 012-2h6a2 2 0 012 2v2M7 7h10" /></svg>
          网关设置与自检
        </h3>
        <button type="button" onclick="closeGatewayModal()" style="background: transparent; border: none; padding: 4px; cursor: pointer; color: var(--text-secondary); width: 28px; height: 28px; display: flex; align-items: center; justify-content: center; border-radius: 50%;" onmouseover="this.style.background='rgba(255,255,255,0.05)'" onmouseout="this.style.background='transparent'">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:18px; height:18px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2.5"><path stroke-linecap="round" stroke-linejoin="round" d="M6 18L18 6M6 6l12 12" /></svg>
        </button>
      </div>

      <!-- 服务列表 -->
      <div id="gateway_services_list" style="display: flex; flex-direction: column; gap: 12px; margin-bottom: 24px;">
        <div style="text-align: center; color: var(--text-secondary); padding: 20px 0;">
          <svg style="animation: spin 1s linear infinite; width: 20px; height: 20px; display: inline-block; margin-bottom: 8px;" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3"><circle cx="12" cy="12" r="10" stroke="currentColor" stroke-opacity="0.2" fill="none"></circle><path d="M4 12a8 8 0 018-8" stroke="currentColor" fill="none"></path></svg>
          <div>正在加载系统网关状态...</div>
        </div>
      </div>

      <!-- 分割线 -->
      <div style="border-top: 1px dashed rgba(255, 255, 255, 0.08); margin: 20px 0;"></div>

      <!-- 本地代理出口检测 -->
      <div style="background: rgba(255, 255, 255, 0.02); border: 1px solid var(--border-color); border-radius: 12px; padding: 16px;">
        <div style="display: flex; align-items: center; gap: 12px; margin-bottom: 12px;">
          <div class="stat-icon-wrapper" style="background: rgba(99, 102, 241, 0.1); border-color: rgba(99, 102, 241, 0.2); width: 36px; height: 36px; border-radius: 8px; flex-shrink: 0;">
            <svg xmlns="http://www.w3.org/2000/svg" class="stat-icon" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2" style="color: var(--primary); width: 18px; height: 18px;"><path stroke-linecap="round" stroke-linejoin="round" d="M8.111 16.404a5.5 5.5 0 017.778 0M12 20h.01m-7.08-7.071a10.5 10.5 0 0114.14 0M1.414 8.05a16 16 0 0121.172 0" /></svg>
          </div>
          <div>
            <h4 style="margin: 0; font-size: 14px; font-weight: 600; color: var(--text-primary);">本地代理出口检测</h4>
            <p style="margin: 2px 0 0 0; font-size: 12px; color: var(--text-secondary);">检测 HTTP/SOCKS5 代理出站连通性与 IP</p>
          </div>
        </div>

        <div style="display: flex; justify-content: space-between; align-items: center; background: rgba(0, 0, 0, 0.2); border-radius: 8px; padding: 12px; margin-bottom: 12px; flex-wrap: wrap; gap: 10px;">
          <div style="font-size: 13px; color: var(--text-secondary);">
            测试状态: <span id="proxy_status_badge" class="badge not_checked" style="margin-left: 4px;">未检测</span>
          </div>
          <div style="font-size: 13px; color: var(--text-secondary); text-align: right;">
            出口 IP: <span id="proxy_ip_val" class="mono" style="font-weight: 600; color: var(--text-primary);">-</span>
            <span id="proxy_latency_val" style="margin-left: 6px;"></span>
          </div>
        </div>

        <div style="display: flex; gap: 12px; justify-content: flex-end;">
          <button id="btn_test_proxy" class="btn-primary" style="height: 36px; padding: 0 16px; font-size: 13px;">
            <svg xmlns="http://www.w3.org/2000/svg" style="width:14px; height:14px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z" /></svg>
            开始检测
          </button>
        </div>
      </div>

      <div style="display: flex; justify-content: flex-end; margin-top: 20px;">
        <button type="button" onclick="closeGatewayModal()" style="height: 38px; padding: 0 20px; font-weight: 600; border-radius: 8px; border: 1px solid var(--border-color); background: transparent; color: var(--text-secondary); cursor: pointer;">关闭</button>
      </div>
    </div>
  </div>

  <!-- Logs Modal (日志监控与分类筛选) -->
  <div id="logs_modal" class="modal">
    <div class="modal-content" style="max-width: 800px; width: 95%;">
      <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 20px; flex-wrap: wrap; gap: 12px;">
        <h3 style="margin: 0; font-size: 18px; font-weight: 700; color: var(--text-primary); display: flex; align-items: center; gap: 8px;">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:20px; height:20px; color: var(--primary);" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M9 12h6m-6 4h6m2 5H7a2 2 0 01-2-2V5a2 2 0 012-2h5.586a1 1 0 01.707.293l5.414 5.414a1 1 0 01.293.707V19a2 2 0 01-2 2z" /></svg>
          今日运行日志
        </h3>

        <div style="display: flex; align-items: center; gap: 10px; margin-left: auto;">
          <label class="form-label" for="log_filter_select" style="margin: 0; font-size: 13px; color: var(--text-secondary);">日志筛选:</label>
          <select id="log_filter_select" class="input-field" style="width: 140px; height: 32px; font-size: 12px; border-radius: 6px; padding: 0 8px; background: rgba(255, 255, 255, 0.03);" onchange="filterAndRenderLogs()">
            <option value="all">全部日志</option>
            <option value="proxy">代理相关 (Proxy)</option>
            <option value="vpn">VPN 连接 (VPN)</option>
            <option value="system">系统运行 (Main/Route)</option>
          </select>
        </div>

        <button type="button" onclick="closeLogsModal()" style="background: transparent; border: none; padding: 4px; cursor: pointer; color: var(--text-secondary); width: 28px; height: 28px; display: flex; align-items: center; justify-content: center; border-radius: 50%;" onmouseover="this.style.background='rgba(255,255,255,0.05)'" onmouseout="this.style.background='transparent'">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:18px; height:18px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2.5"><path stroke-linecap="round" stroke-linejoin="round" d="M6 18L18 6M6 6l12 12" /></svg>
        </button>
      </div>

      <!-- Terminal Log Container -->
      <div id="log_terminal_container" style="background: #050811; border: 1px solid rgba(255, 255, 255, 0.05); border-radius: 10px; height: 400px; padding: 16px; overflow-y: auto; font-family: 'JetBrains Mono', Consolas, Courier, monospace; font-size: 12px; line-height: 1.5; text-align: left; white-space: pre-wrap; word-break: break-all; color: #a5b4fc; box-shadow: inset 0 4px 20px rgba(0,0,0,0.8); position: relative; margin-bottom: 20px;">
        <div style="color: var(--text-secondary); text-align: center; margin-top: 150px;">
          暂无今日运行日志记录。
        </div>
      </div>

      <div style="display: flex; justify-content: space-between; align-items: center;">
        <div style="display: flex; gap: 8px;">
          <button type="button" onclick="copyLogContent()" class="btn-primary" style="height: 38px; padding: 0 16px; background: rgba(255,255,255,0.05); color: var(--text-primary); border: 1px solid var(--border-color);">
            <svg xmlns="http://www.w3.org/2000/svg" style="width:14px; height:14px; margin-right: 4px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M8 5H6a2 2 0 00-2 2v12a2 2 0 002 2h10a2 2 0 002-2v-1M8 5a2 2 0 002 2h2a2 2 0 002-2M8 5a2 2 0 012-2h2a2 2 0 012 2m0 0h2a2 2 0 012 2v3m2 4H10m0 0l3-3m-3 3l3 3" /></svg>
            一键复制
          </button>
          <button type="button" onclick="exportLogContent()" class="btn-primary" style="height: 38px; padding: 0 16px; background: rgba(255,255,255,0.05); color: var(--text-primary); border: 1px solid var(--border-color);">
            <svg xmlns="http://www.w3.org/2000/svg" style="width:14px; height:14px; margin-right: 4px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M4 16v1a3 3 0 003 3h10a3 3 0 003-3v-1m-4-4l-4 4m0 0l-4-4m4 4V4" /></svg>
            导出日志
          </button>
        </div>
        <button type="button" onclick="closeLogsModal()" style="height: 38px; padding: 0 20px; font-weight: 600; border-radius: 8px; border: 1px solid var(--border-color); background: transparent; color: var(--text-secondary); cursor: pointer;">关闭</button>
      </div>
    </div>
  </div>
</main>
<script>
let nodes=[], state={}, countryCatalog=[], countryRefresh={}, nodeStats={}, testingNodeIds = new Set();
let slotByNode = {}, slotMeta = { count: 0, max: 16 };
let currentPage = 1;
const pageSize = 99999;
let currentPageNodes = [];
let countryRefreshTimer = null;

const $=id=>document.getElementById(id);
const esc=s=>String(s||"").replace(/[&<>"']/g,c=>({"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;","'":"&#039;"}[c]));
const base=p=>(p||"").split(/[\\/]/).pop();
function time(ts){return ts?new Date(ts*1000).toLocaleString():"从未"}
function speed(v){return v?`${(v*8/1000/1000).toFixed(1)} Mbps`:"-"}

const translateQuality = q => {
  const dict = {"normal": "普通", "proxy": "代理", "datacenter": "数据中心", "mobile": "移动端"};
  return dict[q] || q || "-";
};

const translateIpType = t => {
  const dict = {"residential": "住宅 IP", "hosting": "机房 IP", "mobile": "移动网", "proxy": "代理 IP"};
  return dict[t] || t || "-";
};

const translateCountry = c => {
  const dict = {
    "Japan": "日本",
    "Korea Republic of": "韩国",
    "Korea": "韩国",
    "Republic of Korea": "韩国",
    "Thailand": "泰国",
    "United States": "美国",
    "United Kingdom": "英国",
    "Russian Federation": "俄罗斯",
    "Russian": "俄罗斯",
    "Viet Nam": "越南",
    "Vietnam": "越南",
    "China": "中国",
    "Taiwan": "台湾",
    "Taiwan Province of China": "台湾",
    "Hong Kong": "香港",
    "Singapore": "新加坡",
    "Malaysia": "马来西亚",
    "Indonesia": "印度尼西亚",
    "India": "印度",
    "Philippines": "菲律宾",
    "Australia": "澳大利亚",
    "New Zealand": "新西兰",
    "Canada": "加拿大",
    "Ukraine": "乌克兰",
    "France": "法国",
    "Germany": "德国",
    "Netherlands": "荷兰",
    "Sweden": "瑞典",
    "Norway": "挪威",
    "Spain": "西班牙",
    "Turkey": "土耳其",
    "South Africa": "南非",
    "Brazil": "巴西",
    "Argentina": "阿根廷",
    "Chile": "智利",
    "Mexico": "墨西哥",
    "Egypt": "埃及",
    "Romania": "罗马尼亚",
    "Poland": "波兰",
    "Kazakhstan": "哈萨克斯坦",
    "Georgia": "格鲁吉亚",
    "Mongolia": "蒙古",
    "Saudi Arabia": "沙特阿拉伯",
    "Iran": "伊朗",
    "Iraq": "伊拉克",
    "Colombia": "哥伦比亚",
    "Cambodia": "柬埔寨",
    "Ireland": "爱尔兰",
    "Italy": "意大利",
    "Switzerland": "瑞士",
    "Belgium": "比利时",
    "Austria": "奥地利",
    "Denmark": "丹麦",
    "Finland": "芬兰",
    "Portugal": "葡萄牙",
    "Greece": "希腊",
    "Czech Republic": "捷克",
    "Hungary": "匈牙利",
    "Israel": "以色列",
    "United Arab Emirates": "阿联酋",
    "UAE": "阿联酋",
    "Macao": "澳门",
    "Macau": "澳门",
    "Iceland": "冰岛",
    "Luxembourg": "卢森堡"
  };
  return dict[c] || c || "-";
};

const translateStatus = s => {
  const dict = {"available": "可用", "unavailable": "不可用", "not_checked": "待检测"};
  return dict[s] || s || "待检测";
};

function getLatencyClass(ms) {
  if (!ms) return '';
  if (ms < 50) return 'latency-good';
  if (ms < 150) return 'latency-medium';
  return 'latency-poor';
}

function updateCountryFilter() {
  const select = $("country_filter");
  const selectedValue = select.value;
  const counts = {};
  nodes.forEach(n => {
    const country = n ? translateCountry(n.country) : "";
    if (country && country !== "-") counts[country] = (counts[country] || 0) + 1;
  });
  const countries = Object.keys(counts).sort();

  select.innerHTML = '<option value="">现有国家：全部</option>' +
    countries.map(c => `<option value="${esc(c)}">${esc(c)}（${counts[c]}）</option>`).join("");

  if (countries.includes(selectedValue)) {
    select.value = selectedValue;
  } else {
    select.value = "";
  }
}

function updateSupplementCountryOptions() {
  const select = $("supplement_country");
  const selectedValue = select.value;
  const entries = countryCatalog
    .filter(item => item && item.code && Number(item.candidateCount || 0) > 0)
    .slice()
    .sort((a, b) => String(a.name || a.code).localeCompare(String(b.name || b.code), "zh-CN"));
  select.innerHTML = '<option value="">补充国家：请选择</option>' + entries.map(item => {
    const name = item.name || item.code;
    return `<option value="${esc(item.code)}">${esc(name)}（${esc(item.code)}，官方 ${Number(item.candidateCount || 0)}）</option>`;
  }).join("");
  if (entries.some(item => item.code === selectedValue)) select.value = selectedValue;
}

function renderCountryRefreshStatus() {
  const label = $("country_refresh_status");
  const button = $("btn_supplement_country");
  const refreshState = countryRefresh.state || "idle";
  if (refreshState === "running") {
    const phaseMap = {fetching: "拉取官方目录", probing: "检测候选节点", merging: "合并有效节点"};
    label.textContent = `正在补充 ${countryRefresh.country || ""}：${phaseMap[countryRefresh.phase] || "处理中"}，已检测 ${Number(countryRefresh.testedCount || 0)} 个`;
    label.style.color = "var(--warning)";
    button.disabled = true;
    button.textContent = "正在补充...";
  } else if (refreshState === "completed") {
    label.textContent = `${countryRefresh.country || "所选国家"} 补充完成：当前 ${Number(countryRefresh.validCount || 0)} 个有效节点，检测 ${Number(countryRefresh.testedCount || 0)} 个候选`;
    label.style.color = "var(--success)";
    button.disabled = false;
    button.textContent = "补充所选国家";
  } else if (refreshState === "failed") {
    label.textContent = `${countryRefresh.country || "国家"} 补充失败：${countryRefresh.errorCode || "refresh_failed"}`;
    label.style.color = "var(--danger)";
    button.disabled = false;
    button.textContent = "补充所选国家";
  } else {
    label.textContent = "国家补充：空闲";
    label.style.color = "var(--text-secondary)";
    button.disabled = false;
    button.textContent = "补充所选国家";
  }
}

function getFilteredNodes() {
  const selectedCountry = $("country_filter").value;
  const selectedIpType = $("ip_type_filter").value;
  return nodes.filter(n => {
    if (!n) return false;
    if (selectedCountry && translateCountry(n.country) !== selectedCountry) {
      return false;
    }
    if (selectedIpType) {
      if (selectedIpType === "residential" && !["residential", "mobile"].includes(n.ip_type)) {
        return false;
      }
      if (selectedIpType === "hosting" && n.ip_type !== "hosting") {
        return false;
      }
    }
    const favoriteIds = Array.isArray(state.favorite_node_ids) ? state.favorite_node_ids : [];
    if (showFavoritesOnly && !favoriteIds.includes(n.id)) {
      return false;
    }
    return true;
  });
}

function stableSortNodes() {
  nodes.sort((a, b) => {
    if (!a || !b) return 0;
    const aScore = a.score || 0;
    const bScore = b.score || 0;
    if (bScore !== aScore) {
      return bScore - aScore;
    }
    const aId = a.id || "";
    const bId = b.id || "";
    return aId.localeCompare(bId);
  });
}

function render(){
  const activeNodeId = state.active_openvpn_node_id;
  const activeNode = nodes.find(n => n && (n.active || n.id === activeNodeId));

  $("official_node_count").textContent = Number(nodeStats.official_node_count || 0);
  $("official_country_count").textContent = Number(nodeStats.official_country_count || 0);
  $("current_node_count").textContent = Number(nodeStats.current_node_count || nodes.length);
  $("current_country_count").textContent = Number(nodeStats.current_country_count || 0);
  renderCountryRefreshStatus();

  // Render separated Active Node Card
  const activeCardContainer = $("active_node_card");
  if (state.is_connecting && !activeNode) {
    activeCardContainer.innerHTML = `
      <div class="active-card" style="background: var(--bg-surface); border-color: var(--warning); box-shadow: 0 0 15px rgba(245, 158, 11, 0.15);">
        <div class="active-card-info">
          <div class="stat-icon-wrapper" style="background: rgba(245, 158, 11, 0.15); border-color: rgba(245, 158, 11, 0.3); width: 48px; height: 48px; border-radius: 12px;">
            <svg xmlns="http://www.w3.org/2000/svg" class="stat-icon" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2.5" style="color: #f59e0b; width: 24px; height: 24px; animation: spin 2s linear infinite;"><path stroke-linecap="round" stroke-linejoin="round" d="M4 4v5h.582m15.356 2A8.001 8.001 0 1121.21 8H18" /></svg>
          </div>
          <div class="active-card-details">
            <div class="active-card-title" style="color: var(--text-primary);">
              <span class="badge" style="background: rgba(245, 158, 11, 0.15); color: #f59e0b; border-color: rgba(245, 158, 11, 0.3);"><span class="badge-pulse" style="background: #f59e0b;"></span>正在连接</span>
              <strong>${esc(state.active_node_latency || '正在连接...')}</strong>
            </div>
            <div class="active-card-meta" style="margin-top: 4px;">
              ${esc(state.last_check_message || '正在与 VPN 节点建立加密隧道，请稍候...')}
            </div>
          </div>
        </div>
      </div>
    `;
  } else if (activeNode) {
    const latencyClass = getLatencyClass(activeNode.latency_ms);
    const latencyText = activeNode.latency_ms ? `<span class="latency-val ${latencyClass}">${activeNode.latency_ms} ms</span>` : "-";
    const displayLocation = activeNode.location || translateCountry(activeNode.country) || "-";
    activeCardContainer.innerHTML = `
      <div class="active-card">
        <div class="active-card-info">
          <div class="stat-icon-wrapper" style="background: rgba(16, 185, 129, 0.15); border-color: rgba(16, 185, 129, 0.3); width: 48px; height: 48px; border-radius: 12px;">
            <svg xmlns="http://www.w3.org/2000/svg" class="stat-icon" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2.5" style="color: #34d399; width: 24px; height: 24px;"><path stroke-linecap="round" stroke-linejoin="round" d="M13 10V3L4 14h7v7l9-11h-7z" /></svg>
          </div>
          <div class="active-card-details">
            <div class="active-card-title">
              <span class="badge available"><span class="badge-pulse"></span>已连接</span>
              <strong>${esc(translateCountry(activeNode.country))} 节点</strong>
            </div>
            <div class="active-card-value mono" style="font-size: 20px; margin-top: 2px;">
              ${esc(activeNode.ip || activeNode.remote_host)}:${activeNode.remote_port || ""}
            </div>
            <div class="active-card-meta" style="margin-top: 4px;">
              <span>物理位置: <strong>${esc(displayLocation)}</strong></span>
              <span style="margin-left: 12px;">延时: <strong>${latencyText}</strong></span>
              <span style="margin-left: 12px;">运营主体: <strong>${esc(activeNode.owner || activeNode.as_name || "-")}</strong></span>
              <span style="margin-left: 12px;">IP 类型: <strong>${esc(translateIpType(activeNode.ip_type))}</strong></span>
            </div>
          </div>
        </div>
        <button class="btn-danger" style="height: 38px; padding: 0 16px; border-radius: 8px;" onclick="disconnectNode()">
          <svg xmlns="http://www.w3.org/2000/svg" style="width:16px; height:16px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M10 14l2-2m0 0l2-2m-2 2l-2-2m2 2l2 2m7-2a9 9 0 11-18 0 9 9 0 0118 0z" /></svg>
          断开连接
        </button>
      </div>
    `;
  } else {
    activeCardContainer.innerHTML = `
      <div class="active-card" style="background: var(--bg-surface); border-color: var(--border-color); box-shadow: none;">
        <div class="active-card-info">
          <div class="stat-icon-wrapper" style="background: rgba(244, 63, 94, 0.1); border-color: rgba(244, 63, 94, 0.2); width: 48px; height: 48px; border-radius: 12px;">
            <svg xmlns="http://www.w3.org/2000/svg" class="stat-icon" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2.5" style="color: var(--danger); width: 24px; height: 24px;"><path stroke-linecap="round" stroke-linejoin="round" d="M18.364 18.364A9 9 0 005.636 5.636m12.728 12.728A9 9 0 015.636 5.636m12.728 12.728L5.636 5.636" /></svg>
          </div>
          <div class="active-card-details">
            <div class="active-card-title" style="color: var(--text-secondary);">
              <span class="badge unavailable" style="padding: 2px 8px;">未连接</span> 当前未连接 VPN 节点
            </div>
            <div class="active-card-meta" style="margin-top: 4px;">
              在下方列表中选择一个可用备用节点并点击 “切换” 按钮开始连接。
            </div>
          </div>
        </div>
      </div>
    `;
  }

  const shown = getFilteredNodes();

  if ($("total")) $("total").textContent = nodes.length;
  if ($("target")) $("target").textContent = state.target_valid_nodes || 3;
  if ($("active")) $("active").textContent = activeNode ? 1 : 0;

  const statusMessage = state.last_check_message || "";
  const activeNodeInfo = activeNode ? `<span class="badge available" style="margin-left:8px; padding:2px 8px;">${esc(translateCountry(activeNode.country))} (${activeNode.id})</span>` : `<span class="badge unavailable" style="margin-left:8px; padding:2px 8px;">无</span>`;
  const localProxy = state.local_proxy || `http://127.0.0.1:${state.proxy_port || 7928}`;
  if ($("status")) { $("status").innerHTML=`<span class="status-dot"></span>HTTP 代理本地接口：${localProxy} | 活动节点：${activeNodeInfo} | 状态：${statusMessage}`; }

  // Update proxy test status card based on background checks
  const pBadge = $("proxy_status_badge");
  const pIpVal = $("proxy_ip_val");
  const pLatVal = $("proxy_latency_val");
  const pBtn = $("btn_test_proxy");

  if (state.is_connecting) {
    pBadge.className = "badge";
    pBadge.style.background = "rgba(245, 158, 11, 0.15)";
    pBadge.style.color = "#f59e0b";
    pBadge.style.borderColor = "rgba(245, 158, 11, 0.3)";
    pBadge.innerHTML = `<span class="badge-pulse" style="background: #f59e0b;"></span>正在连接`;
    pIpVal.textContent = state.active_node_latency || "正在连接...";
    pLatVal.innerHTML = `<span style="color: var(--text-secondary); font-size: 12px;">${esc(state.last_check_message || "正在与 VPN 节点建立加密隧道，请稍候...")}</span>`;
    pBtn.disabled = true;
    pBtn.style.opacity = "0.5";
    pBtn.style.cursor = "not-allowed";
  } else {
    pBtn.disabled = false;
    pBtn.style.opacity = "";
    pBtn.style.cursor = "";
    pBadge.style.background = "";
    pBadge.style.color = "";
    pBadge.style.borderColor = "";
    if (state.proxy_ok !== undefined) {
      if (state.proxy_ok) {
        pBadge.className = "badge available";
        pBadge.textContent = "可用";
        pIpVal.textContent = state.proxy_ip || "-";
        const latencyClass = getLatencyClass(state.proxy_latency_ms);
        pLatVal.innerHTML = `<span class="latency-val ${latencyClass}" style="margin-left:8px;">${state.proxy_latency_ms} ms</span>`;
      } else {
        pBadge.className = "badge unavailable";
        pBadge.textContent = "不可用";
        pIpVal.textContent = "-";
        pLatVal.innerHTML = `<span class="latency-val latency-poor" style="margin-left:8px; font-size:11px; max-width: 450px; display: inline-block; white-space: normal; line-height: 1.4; text-align: left;" title="${esc(state.proxy_error)}">${esc(state.proxy_error || "连接失败")}</span>`;
      }
    } else {
      pBadge.className = "badge not_checked";
      pBadge.textContent = "未检测";
      pIpVal.textContent = "-";
      if (state.last_check_message) {
        pLatVal.innerHTML = `<span style="color: var(--text-secondary); font-size: 12px;">${esc(state.last_check_message)}</span>`;
      } else {
        pLatVal.innerHTML = "";
      }
    }
  }

  updateFavPanelUI();

  // Pagination calculation
  const totalPages = Math.ceil(shown.length / pageSize) || 1;
  if (currentPage > totalPages) currentPage = totalPages;
  if (currentPage < 1) currentPage = 1;

  const startIndex = (currentPage - 1) * pageSize;
  const endIndex = Math.min(startIndex + pageSize, shown.length);
  currentPageNodes = shown.slice(startIndex, endIndex);

  // Render table rows
  if (currentPageNodes.length === 0) {
    $("rows").innerHTML = `<tr><td colspan="9" style="text-align: center; color: var(--text-secondary); padding: 40px 0;">未找到符合过滤条件的备选节点。</td></tr>`;
  } else {
    $("rows").innerHTML=currentPageNodes.map(n=>{
      if (!n) return '';
      const isCurrentlyActive = activeNode && n.id === activeNode.id;
      const rowClass = isCurrentlyActive ? 'class="active-row"' : '';

      const badgeClass = isCurrentlyActive ? 'available' : (n.probe_status || 'not_checked');
      const badgeText = isCurrentlyActive ? '<span class="badge-pulse"></span>已连接' : translateStatus(n.probe_status);
      const latencyClass = getLatencyClass(n.latency_ms);
      const latencyText = n.latency_ms ? `<span class="latency-val ${latencyClass}">${n.latency_ms} ms</span>` : "-";
      const displayLocation = n.location || translateCountry(n.country) || "-";

      const isTesting = testingNodeIds.has(n.id);
      const testSpinner = `<svg style="animation: spin 1s linear infinite; width: 12px; height: 12px; display: inline-block; margin-right: 4px; vertical-align: middle;" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3"><circle cx="12" cy="12" r="10" stroke="currentColor" stroke-opacity="0.2" fill="none"></circle><path d="M4 12a8 8 0 018-8" stroke="currentColor" fill="none"></path></svg>`;
      const testBtnText = isTesting ? `${testSpinner}检测中` : '检测';
      const testBtn = `<button class="test-btn" data-node-id="${esc(n.id)}" ${isTesting ? 'disabled' : ''} onclick="testNode(this, '${esc(n.id)}', event)">${testBtnText}</button>`;

      // Connect button is disabled if probe status is "unavailable" and not already active, or if we are already connecting
      // Connect button is disabled if probe status is "unavailable" and not already active, or if we are already connecting
      const isUnavailable = n.probe_status === "unavailable";
      const connectBtn = isCurrentlyActive
        ? `<button class="connect-btn" disabled style="background: var(--success-gradient); color: white; cursor: default; opacity: 1;">已连接</button>`
        : `<button class="connect-btn" ${(isUnavailable || state.is_connecting) ? 'disabled style="opacity:0.3; cursor:not-allowed;"' : ''} onclick="connectNode('${esc(n.id)}')">切换</button>`;

      const favoriteIds = Array.isArray(state.favorite_node_ids) ? state.favorite_node_ids : [];
      const isFav = favoriteIds.includes(n.id);
      const favBtn = isFav
        ? `<button class="test-btn" style="color: var(--warning); border-color: rgba(245, 158, 11, 0.4); padding: 0 8px; height: 30px;" onclick="toggleFavorite('${esc(n.id)}', event)">★ 已收藏</button>`
        : `<button class="test-btn" style="color: var(--text-secondary); border-color: var(--border-color); padding: 0 8px; height: 30px;" onclick="toggleFavorite('${esc(n.id)}', event)">☆ 收藏</button>`;

      // 多出口分配：显示该节点当前所属槽位，并提供「分配到槽位 / 新增槽位用此IP」下拉
      const assignedSlot = slotByNode[n.id];
      const slotBadge = (assignedSlot !== undefined)
        ? `<span class="badge available" style="margin-right:6px;" title="该节点正用于多出口槽位 #${assignedSlot}">出口#${assignedSlot}</span>`
        : '';
      let slotOpts = '';
      for (let si = 0; si < (slotMeta.count || 0); si++) {
        slotOpts += `<option value="assign:${si}">→ 切换到槽位 #${si}</option>`;
      }
      if ((slotMeta.count || 0) < (slotMeta.max || 16)) {
        slotOpts += `<option value="add">+ 新增槽位用此IP</option>`;
      }
      const canMulti = !isUnavailable && slotOpts !== '';
      const multiSelect = canMulti
        ? `<select onchange="onSlotAssign('${esc(n.id)}', this)" title="多出口分配" style="height:30px;font-size:12px;background:rgba(255,255,255,0.03);border:1px solid var(--border-color);color:var(--text-secondary);border-radius:6px;padding:0 6px;cursor:pointer;max-width:120px;"><option value="">多出口▾</option>${slotOpts}</select>`
        : '';

      return `<tr ${rowClass}>
        <td><span class="badge ${badgeClass}">${badgeText}</span></td>
        <td class="mono" style="white-space: nowrap; max-width: 220px; overflow: hidden; text-overflow: ellipsis;" title="${esc(n.ip||n.remote_host)}:${n.remote_port||""}">${slotBadge}${esc(n.ip||n.remote_host)}:${n.remote_port||""}</td>
        <td style="white-space: nowrap; overflow: hidden; text-overflow: ellipsis;" title="${esc(displayLocation)}">${esc(displayLocation)}</td>
        <td style="white-space: nowrap; overflow: hidden; text-overflow: ellipsis;" title="${esc(n.owner||n.as_name||"-")}">${esc(n.owner||n.as_name||"-")}</td>
        <td style="white-space: nowrap; max-width: 110px; overflow: hidden; text-overflow: ellipsis;" title="${esc(translateIpType(n.ip_type))}">${esc(translateIpType(n.ip_type))}</td>
        <td>
          <div class="table-actions">
            ${favBtn}
            ${connectBtn}
            ${multiSelect}
          </div>
        </td>
      </tr>`;
    }).join("");
  }

  // Render pagination controls
  $("page_start").textContent = shown.length > 0 ? startIndex + 1 : 0;
  $("page_end").textContent = endIndex;
  $("filtered_count").textContent = shown.length;
  $("current_page_val").textContent = currentPage;
  $("total_pages_val").textContent = totalPages;

  $("btn_first_page").disabled = currentPage === 1;
  $("btn_prev_page").disabled = currentPage === 1;
  $("btn_next_page").disabled = currentPage === totalPages;
  $("btn_last_page").disabled = currentPage === totalPages;
}

// Hook up page buttons events
$("btn_first_page").onclick = () => { currentPage = 1; render(); };
$("btn_prev_page").onclick = () => { if (currentPage > 1) { currentPage--; render(); } };
$("btn_next_page").onclick = () => {
  const shown = getFilteredNodes();
  const totalPages = Math.ceil(shown.length / pageSize) || 1;
  if (currentPage < totalPages) { currentPage++; render(); }
};
$("btn_last_page").onclick = () => {
  const shown = getFilteredNodes();
  const totalPages = Math.ceil(shown.length / pageSize) || 1;
  currentPage = totalPages;
  render();
};

async function testNode(btn, id, event){
  if (event) event.stopPropagation();
  testingNodeIds.add(id);
  render();

  try {
    const response = await fetch("./api/test_node", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id })
    });
    const result = await response.json();
    if (result.ok && result.removed) {
      nodes = nodes.filter(n => n && n.id !== id);
      await load();
    } else if (result.ok && result.node) {
      const idx = nodes.findIndex(n => n && n.id === id);
      if (idx !== -1) {
        nodes[idx] = result.node;
      }
    }
  } catch (e) {
  } finally {
    testingNodeIds.delete(id);
    render();
  }
}

async function toggleFavorite(id, event) {
  if (event) event.stopPropagation();
  try {
    const response = await fetch("./api/toggle_favorite", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id })
    });
    const result = await response.json();
    if (result.ok) {
      state.favorite_node_ids = Array.isArray(result.favorite_node_ids) ? result.favorite_node_ids : [];
      render();
    }
  } catch (e) {
    console.error("切换收藏失败", e);
  }
}

let pollInterval = null;

function applyNodePayload(data) {
  nodes = Array.isArray(data.nodes) ? data.nodes : [];
  state = data.state || {};
  countryCatalog = Array.isArray(data.country_catalog) ? data.country_catalog : [];
  countryRefresh = data.country_refresh || {};
  nodeStats = data.node_stats || {};
  stableSortNodes();
  updateCountryFilter();
  updateSupplementCountryOptions();
  render();
}

function startConnectionPolling() {
  if (pollInterval) clearInterval(pollInterval);
  pollInterval = setInterval(async () => {
    try {
      const resp = await fetch("./api/nodes");
      const data = await resp.json();
      applyNodePayload(data);

      if (!state.is_connecting) {
        clearInterval(pollInterval);
        pollInterval = null;
        try {
          await fetch("./api/test_proxy", { method: "POST" });
        } catch(pe){}
        load();
      }
    } catch(pe) {
      clearInterval(pollInterval);
      pollInterval = null;
      load();
    }
  }, 1000);
}

async function connectNode(id){
  state.is_connecting = true;
  state.active_openvpn_node_id = id;
  state.active_node_latency = "正在连接";
  state.last_check_message = "正在发送连接请求...";
  render();

  startConnectionPolling();

  try {
    const r = await fetch("./api/connect",{
      method:"POST",
      headers:{"Content-Type":"application/json"},
      body:JSON.stringify({id})
    });
    const result = await r.json();
    if (!result.ok) {
      alert("连接失败: " + (result.error || "未知错误"));
      if (pollInterval) {
        clearInterval(pollInterval);
        pollInterval = null;
      }
      state.is_connecting = false;
      render();
      return;
    }
  } catch(e) {
    alert("连接请求错误");
    if (pollInterval) {
      clearInterval(pollInterval);
      pollInterval = null;
    }
    state.is_connecting = false;
    render();
  }
}

async function disconnectNode(){
  if (!confirm("确定要断开当前的 VPN 连接吗？")) return;
  try {
    const response = await fetch("./api/disconnect", { method: "POST" });
    const result = await response.json();
    if (result.ok) {
      try {
        await fetch("./api/test_proxy", { method: "POST" });
      } catch(pe){}
      load();
    } else {
      alert("断开连接失败: " + (result.error || "未知错误"));
    }
  } catch (e) {
    alert("请求断开连接失败");
  }
}





async function load(){
  const r=await fetch("./api/nodes");
  const d=await r.json();
  applyNodePayload(d);

  if (state.is_connecting) {
    startConnectionPolling();
  }
  if ((countryRefresh.state || "idle") === "running" && !countryRefreshTimer) {
    countryRefreshTimer = setTimeout(pollCountryRefresh, 1500);
  }
}

async function refreshSlotMap(){
  try {
    const r = await fetch("./api/exit_slots");
    const d = await r.json();
    const map = {};
    (d.slots || []).forEach(s => { if (s.node_id) map[s.node_id] = s.slot; });
    slotByNode = map;
    slotMeta = { count: (d.config && d.config.count) || 0, max: d.max_slots || 16 };
    render();
  } catch(e) {}
}

async function onSlotAssign(nodeId, sel){
  const val = sel.value;
  sel.value = "";
  if (!val) return;
  try {
    let res;
    if (val === "add") {
      res = await fetch("./api/add_slot_with_node", { method:"POST", headers:{"Content-Type":"application/json"}, body: JSON.stringify({ node_id: nodeId }) });
    } else if (val.indexOf("assign:") === 0) {
      const slot = parseInt(val.split(":")[1], 10);
      res = await fetch("./api/assign_slot_node", { method:"POST", headers:{"Content-Type":"application/json"}, body: JSON.stringify({ slot: slot, node_id: nodeId }) });
    } else { return; }
    const data = await res.json();
    if (data.ok) {
      alert(data.message || ('已分配到槽位 #' + (data.slot !== undefined ? data.slot : '')));
    } else {
      alert(data.error || '操作失败');
    }
  } catch(e) {
    alert('请求失败: ' + e);
  } finally {
    refreshSlotMap();
  }
}

async function pollCountryRefresh() {
  try {
    await load();
  } catch (e) {
    console.error("读取国家补充状态失败", e);
  }
  if ((countryRefresh.state || "idle") === "running") {
    countryRefreshTimer = setTimeout(pollCountryRefresh, 1500);
  } else {
    countryRefreshTimer = null;
  }
}

async function supplementSelectedCountry() {
  const country = $("supplement_country").value;
  if (!country) {
    alert("请先选择要补充的国家");
    return;
  }
  const button = $("btn_supplement_country");
  button.disabled = true;
  button.textContent = "正在启动...";
  try {
    const response = await fetch("./api/country_refresh", {
      method: "POST",
      headers: {"Content-Type": "application/json"},
      body: JSON.stringify({country})
    });
    const result = await response.json();
    if (!response.ok || !result.ok) {
      alert(result.error || "启动国家节点补充失败");
      await load();
      return;
    }
    countryRefresh = result.refresh || {state: "running", country};
    renderCountryRefreshStatus();
    if (countryRefreshTimer) clearTimeout(countryRefreshTimer);
    countryRefreshTimer = setTimeout(pollCountryRefresh, 500);
  } catch (e) {
    alert("国家节点补充请求失败");
    button.disabled = false;
    button.textContent = "补充所选国家";
  }
}

setInterval(refreshSlotMap, 6000);
refreshSlotMap();
$("country_filter").onchange=()=>{ currentPage = 1; render(); };
$("ip_type_filter").onchange=()=>{ currentPage = 1; render(); };
$("btn_supplement_country").onclick=supplementSelectedCountry;

$("refresh").onclick=async()=>{
  $("refresh").disabled=true;
  $("refresh").textContent="正在后台更新...";
  try{await fetch("./api/refresh_nodes",{method:"POST"}); await load();}
  catch(e){}
  setTimeout(()=>{
    $("refresh").disabled=false;
    $("refresh").textContent="更新节点";
  }, 3000);
};
$("btn_test_proxy").onclick = async () => {
  const btn = $("btn_test_proxy");
  const badge = $("proxy_status_badge");
  const ipVal = $("proxy_ip_val");
  const latVal = $("proxy_latency_val");

  btn.disabled = true;
  btn.innerHTML = `<span class="badge-pulse"></span>测试中...`;
  badge.className = "badge not_checked";
  badge.textContent = "检测中...";
  ipVal.textContent = "-";
  latVal.textContent = "";

  try {
    const response = await fetch("./api/test_proxy", { method: "POST" });
    const result = await response.json();
    if (result.ok) {
      badge.className = "badge available";
      badge.textContent = "可用";
      ipVal.textContent = result.ip || "-";

      const latencyClass = getLatencyClass(result.latency_ms);
      latVal.innerHTML = `<span class="latency-val ${latencyClass}" style="margin-left:8px;">${result.latency_ms} ms</span>`;
    } else {
      badge.className = "badge unavailable";
      badge.textContent = "不可用";
      ipVal.textContent = "-";
      latVal.innerHTML = `<span class="latency-val latency-poor" style="margin-left:8px; font-size:11px;" title="${esc(result.error)}">连接失败</span>`;
    }
  } catch (e) {
    badge.className = "badge unavailable";
    badge.textContent = "网络错误";
    ipVal.textContent = "-";
    latVal.innerHTML = `<span class="latency-val latency-poor" style="margin-left:8px; font-size:11px;">请求出错</span>`;
  } finally {
    btn.disabled = false;
    btn.innerHTML = `<svg xmlns="http://www.w3.org/2000/svg" style="width:16px; height:16px;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z" /></svg> 测试代理`;
  }
};

// Admin dropdown toggle & GitHub dropdown toggle
const adminBtn = $("admin_btn");
const adminDropdown = $("admin_dropdown");
const githubBtn = $("github_btn");
const githubDropdown = $("github_dropdown");

if (adminBtn && adminDropdown) {
  adminBtn.onclick = (e) => {
    e.stopPropagation();
    const isShow = adminDropdown.style.display === "block";
    adminDropdown.style.display = isShow ? "none" : "block";
    if (githubDropdown) githubDropdown.style.display = "none";
  };
}

if (githubBtn && githubDropdown) {
  githubBtn.onclick = (e) => {
    e.stopPropagation();
    const isShow = githubDropdown.style.display === "block";
    githubDropdown.style.display = isShow ? "none" : "block";
    if (adminDropdown) adminDropdown.style.display = "none";
  };
}

document.addEventListener("click", () => {
  if (adminDropdown) adminDropdown.style.display = "none";
  if (githubDropdown) githubDropdown.style.display = "none";
});

let showFavoritesOnly = false;

function toggleFavoritesView() {
  showFavoritesOnly = !showFavoritesOnly;
  currentPage = 1;
  render();
}

function updateFavPanelUI() {
  const panel = $("favorites_panel");
  if (!panel) return;
  panel.style.display = showFavoritesOnly ? "block" : "none";

  const btn = $("btn_favorites");
  if (btn) {
    if (showFavoritesOnly) {
      btn.classList.add("active");
    } else {
      btn.classList.remove("active");
    }
  }

  if (showFavoritesOnly && state) {
    const fallbackCheckbox = $("fav_fail_fallback_checkbox");
    if (fallbackCheckbox) {
      fallbackCheckbox.checked = !!state.fav_fail_fallback;
    }

    const warningDiv = $("fav_fallback_warning");
    if (warningDiv) {
      warningDiv.style.display = state.fav_fail_fallback ? "none" : "block";
    }

    const favRoutingBtn = $("btn_toggle_fav_routing");
    if (favRoutingBtn) {
      if (state.routing_mode === "favorites") {
        favRoutingBtn.textContent = "禁用仅用收藏出站";
        favRoutingBtn.style.background = "var(--danger-gradient)";
        favRoutingBtn.style.borderColor = "transparent";
        favRoutingBtn.style.color = "#ffffff";
        favRoutingBtn.style.boxShadow = "0 0 12px rgba(244, 63, 94, 0.3)";
      } else {
        favRoutingBtn.textContent = "启用仅用收藏出站";
        favRoutingBtn.style.background = "rgba(255,255,255,0.03)";
        favRoutingBtn.style.borderColor = "var(--border-color)";
        favRoutingBtn.style.color = "var(--text-primary)";
        favRoutingBtn.style.boxShadow = "none";
      }
    }
  }
}

async function toggleFavRouting() {
  if (!state) return;
  const newMode = state.routing_mode === "favorites" ? "auto" : "favorites";

  state.routing_mode = newMode;
  updateFavPanelUI();

  try {
    const res = await fetch("./api/update_routing", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        routing_mode: newMode,
        force_country: state.force_country || "",
        routing_ip_type: state.routing_ip_type || "all",
        fav_fail_fallback: state.fav_fail_fallback !== false
      })
    });
    const data = await res.json();
    if (res.ok && data.ok) {
      load();
    } else {
      alert("更新出站路由设置失败: " + (data.error || "未知错误"));
      load();
    }
  } catch (err) {
    alert("连接服务器失败，请稍后重试");
    load();
  }
}

async function handleFavFallbackChange(checked) {
  if (!state) return;

  if (!checked) {
    alert("⚠️ 警告：不勾选此项可能在所有收藏节点失效时造成网络彻底断开连接，无法自动切换到其他非收藏的可用节点！");
  }

  state.fav_fail_fallback = checked;
  updateFavPanelUI();

  try {
    const res = await fetch("./api/update_routing", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        routing_mode: state.routing_mode || "auto",
        force_country: state.force_country || "",
        routing_ip_type: state.routing_ip_type || "all",
        fav_fail_fallback: checked
      })
    });
    const data = await res.json();
    if (res.ok && data.ok) {
      load();
    } else {
      alert("更新失败: " + (data.error || "未知错误"));
      load();
    }
  } catch (err) {
    alert("连接服务器失败，请稍后重试");
    load();
  }
}

function selectOptionCard(groupName, value) {
  if (groupName === 'routing_mode') {
    const input = $("net_routing_mode");
    if (input) input.value = value;

    const cards = document.querySelectorAll("#routing_mode_group .option-card");
    cards.forEach(card => {
      if (card.getAttribute("data-value") === value) {
        card.classList.add("active");
      } else {
        card.classList.remove("active");
      }
    });

    handleRoutingModeChange(value);
  } else if (groupName === 'routing_ip_type') {
    const input = $("net_routing_ip_type");
    if (input) input.value = value;

    const cards = document.querySelectorAll("#routing_ip_type_group .option-card");
    cards.forEach(card => {
      if (card.getAttribute("data-value") === value) {
        card.classList.add("active");
      } else {
        card.classList.remove("active");
      }
    });
  }
}

function setRoutingMode(value) {
  selectOptionCard('routing_mode', value);
}

function setRoutingIpType(value) {
  selectOptionCard('routing_ip_type', value);
}

function handleRoutingModeChange(mode) {
  const countryGroup = $("net_force_country_group");
  const warningDiv = $("net_routing_warning");

  if (mode === "fixed_region") {
    countryGroup.style.display = "block";
    warningDiv.style.color = "var(--warning)";
    warningDiv.style.background = "rgba(245, 158, 11, 0.1)";
    warningDiv.style.border = "1px solid rgba(245, 158, 11, 0.2)";
    warningDiv.innerHTML = `⚠️ <strong>固定地区</strong>：限制仅连接选定国家的节点，且后台仅并发测速该国家的节点。如果该国的所有可用节点都失效，会造成代理中断且<strong>绝不自动切换到其他国家</strong>的节点。`;
  } else if (mode === "favorites") {
    countryGroup.style.display = "none";
    warningDiv.style.color = "var(--warning)";
    warningDiv.style.background = "rgba(245, 158, 11, 0.1)";
    warningDiv.style.border = "1px solid rgba(245, 158, 11, 0.2)";
    warningDiv.innerHTML = `⚠️ <strong>仅用收藏</strong>：只连接和切换您收藏的节点。如果所有收藏的节点均失效，系统不会自动切换到未收藏的节点。请确保收藏列表中有足够多且可用的节点。`;
  } else if (mode === "fixed_ip") {
    countryGroup.style.display = "none";
    warningDiv.style.color = "var(--warning)";
    warningDiv.style.background = "rgba(245, 158, 11, 0.1)";
    warningDiv.style.border = "1px solid rgba(245, 158, 11, 0.2)";
    warningDiv.innerHTML = `⚠️ <strong>固定IP</strong>：锁定当前连接的节点。不管该节点是否失效，系统都绝不自动切换至其他IP；如果节点由于网络故障失效，会造成代理中断（但如果OpenVPN连接意外退出，脚本将尝试为您在后台重新拉起连接同一IP）。<br><strong>提示</strong>：您可以在主页 of 节点列表中直接点击“连接”按钮来选择并锁定不同的IP节点。`;
  } else {
    countryGroup.style.display = "none";
    warningDiv.style.color = "var(--text-secondary)";
    warningDiv.style.background = "rgba(255, 255, 255, 0.02)";
    warningDiv.style.border = "1px solid rgba(255, 255, 255, 0.05)";
    warningDiv.innerHTML = `ℹ️ <strong>自动配置</strong>：全自动测试并选择最佳IP。在使用过程中，如果当前连接节点没有失效，将不再更换IP；如果当前节点失效，系统将立刻秒级自动漂移到其他最快的可用节点。`;
  }
}

function populateRoutingCountries() {
  const select = $("net_force_country");
  if (!select) return;
  const countMap = {};
  nodes.forEach(n => {
    const c = translateCountry(n.country);
    if (c) {
      countMap[c] = (countMap[c] || 0) + 1;
    }
  });

  const countries = Object.keys(countMap).sort();
  let html = '<option value="">请选择要锁定的国家...</option>';
  countries.forEach(c => {
    html += `<option value="${esc(c)}">${esc(c)} (${countMap[c]}个节点)</option>`;
  });
  select.innerHTML = html;

  if (state) {
    select.value = state.force_country ? translateCountry(state.force_country) : "";
  }
}

function openCredentialsModal() {
  $("credentials_error").style.display = "none";
  $("credentials_success").style.display = "none";
  $("credentials_form").reset();
  if (state) {
    $("cred_username").value = state.username || "";
    $("cred_password").value = "";
    $("cred_port").value = state.port || 8787;
    $("cred_suffix").value = state.secret_path || "";
  }
  $("credentials_modal").style.display = "flex";
  $("admin_dropdown").style.display = "none";
}

function closeCredentialsModal() {
  $("credentials_modal").style.display = "none";
}

async function saveCredentials(e) {
  e.preventDefault();
  const errorDivEl = $("credentials_error");
  const successDiv = $("credentials_success");
  const submitBtn = $("credentials_submit_btn");

  errorDivEl.style.display = "none";
  successDiv.style.display = "none";

  const username = $("cred_username").value.trim();
  const password = $("cred_password").value.trim();
  const port = parseInt($("cred_port").value);
  const suffix = $("cred_suffix").value.trim();

  if (!username || (!password && !(state && state.password_set))) {
    errorDivEl.textContent = "用户名不能为空；首次设置时密码不能为空";
    errorDivEl.style.display = "block";
    return;
  }

  if (isNaN(port) || port < 1 || port > 65535) {
    errorDivEl.textContent = "网页管理端口范围必须在 1 至 65535 之间";
    errorDivEl.style.display = "block";
    return;
  }

  if (!/^[A-Za-z0-9]+$/.test(suffix)) {
    errorDivEl.textContent = "登录安全后缀仅能由英文字母和数字组成";
    errorDivEl.style.display = "block";
    return;
  }

  if (state && port === state.proxy_port) {
    errorDivEl.textContent = "网页管理端口不能与代理出站端口相同";
    errorDivEl.style.display = "block";
    return;
  }

  submitBtn.disabled = true;
  submitBtn.textContent = "正在保存...";

  try {
    const res = await fetch("./api/update_credentials", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        username: username,
        password: password,
        port: port,
        secret_path: suffix
      })
    });

    const data = await res.json();
    if (res.ok && data.ok) {
      if (data.restart_needed) {
        successDiv.textContent = "保存成功！网页管理端口或路径已变更，页面将在 4 秒内自动跳转...";
        successDiv.style.display = "block";

        const inputs = $("credentials_form").querySelectorAll("input, button");
        inputs.forEach(el => el.disabled = true);

        setTimeout(() => {
          const protocol = window.location.protocol;
          const host = window.location.hostname;
          window.location.href = `${protocol}//${host}:${port}/${suffix}/`;
        }, 4000);
      } else {
        successDiv.textContent = data.reauth_required ? "账号密码保存成功，请重新登录..." : "账号密码保存成功，已即时生效！";
        successDiv.style.display = "block";
        setTimeout(() => {
          if (data.reauth_required) {
            window.location.reload();
          } else {
            closeCredentialsModal();
            load();
          }
        }, 1500);
      }
    } else {
      errorDivEl.textContent = data.error || "保存失败，请检查输入";
      errorDivEl.style.display = "block";
      submitBtn.disabled = false;
      submitBtn.textContent = "保存修改";
    }
  } catch (err) {
    errorDivEl.textContent = "连接服务器失败，请稍后重试";
    errorDivEl.style.display = "block";
    submitBtn.disabled = false;
    submitBtn.textContent = "保存修改";
  }
}

function openNetworkModal() {
  $("network_error").style.display = "none";
  $("network_success").style.display = "none";
  $("network_form").reset();

  if (state) {
    $("net_proxy_port").value = state.proxy_port || 7928;
    const mode = state.routing_mode || "auto";
    const ipType = state.routing_ip_type || "all";

    selectOptionCard('routing_mode', mode);
    selectOptionCard('routing_ip_type', ipType);
    if ($("net_routing_isp")) $("net_routing_isp").value = state.routing_isp || "";
  }

  populateRoutingCountries();
  $("network_modal").style.display = "flex";
  $("admin_dropdown").style.display = "none";
}

function closeNetworkModal() {
  $("network_modal").style.display = "none";
}

async function saveNetwork(e) {
  e.preventDefault();
  const errorDivEl = $("network_error");
  const successDiv = $("network_success");
  const submitBtn = $("network_submit_btn");

  errorDivEl.style.display = "none";
  successDiv.style.display = "none";

  const proxyPort = parseInt($("net_proxy_port").value);
  const routingMode = $("net_routing_mode").value;
  const forceCountry = $("net_force_country").value;
  const routingIpType = $("net_routing_ip_type").value;
  const routingIsp = ($("net_routing_isp") ? $("net_routing_isp").value : "").trim();

  if (isNaN(proxyPort) || proxyPort < 1024 || proxyPort > 65535) {
    errorDivEl.textContent = "代理出站端口范围必须在 1024 至 65535 之间";
    errorDivEl.style.display = "block";
    return;
  }

  if (state && proxyPort === state.port) {
    errorDivEl.textContent = "代理出站端口不能与网页管理端口相同";
    errorDivEl.style.display = "block";
    return;
  }

  if (routingMode === "fixed_region" && !forceCountry) {
    errorDivEl.textContent = "请选择一个要锁定的目标国家";
    errorDivEl.style.display = "block";
    return;
  }

  submitBtn.disabled = true;
  submitBtn.textContent = "正在保存...";

  try {
    const res = await fetch("./api/update_settings", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        proxy_port: proxyPort,
        routing_mode: routingMode,
        force_country: forceCountry,
        routing_ip_type: routingIpType,
        routing_isp: routingIsp
      })
    });

    const data = await res.json();
    if (res.ok && data.ok) {
      if (data.restart_needed) {
        successDiv.textContent = "保存成功！代理出站端口已变更，页面将在 4 秒内自动刷新...";
        successDiv.style.display = "block";

        const inputs = $("network_form").querySelectorAll("input, button");
        inputs.forEach(el => el.disabled = true);

        setTimeout(() => {
          window.location.reload();
        }, 4000);
      } else {
        successDiv.textContent = "配置保存成功，已即时生效！";
        successDiv.style.display = "block";
        setTimeout(() => {
          closeNetworkModal();
          load();
        }, 1500);
      }
    } else {
      errorDivEl.textContent = data.error || "保存失败，请检查输入";
      errorDivEl.style.display = "block";
      submitBtn.disabled = false;
      submitBtn.textContent = "保存修改";
    }
  } catch (err) {
    errorDivEl.textContent = "连接服务器失败，请稍后重试";
    errorDivEl.style.display = "block";
    submitBtn.disabled = false;
    submitBtn.textContent = "保存修改";
  }
}



function openVpsModal() {
  $("vps_recommend_modal").style.display = "flex";
}

function closeVpsModal() {
  $("vps_recommend_modal").style.display = "none";
}

async function logoutAdmin() {
  try {
    const res = await fetch("./api/logout", { method: "POST" });
    if (res.ok) {
      window.location.reload();
    }
  } catch (err) {
    console.error("退出登录失败", err);
    window.location.reload();
  }
}

// 页面加载时自动初始化数据
load();

// 每 10 秒在前台空闲时自动更新节点与状态，无需手动刷新页面
setInterval(async () => {
  if (typeof state !== "undefined" && !state.is_connecting && (!testingNodeIds || !testingNodeIds.size) && document.visibilityState === "visible") {
    try {
      const r = await fetch("./api/nodes");
      const d = await r.json();
      nodes = d.nodes || [];
      state = d.state || {};
      stableSortNodes();
      updateCountryFilter();
      render();
    } catch(e) {}
  }
}, 10000);
let gatewayPollInterval = null;

function openGatewayModal() {
  $("admin_dropdown").style.display = "none";
  $("gateway_modal").style.display = "flex";
  loadGatewayStatus();
  if (gatewayPollInterval) clearInterval(gatewayPollInterval);
  gatewayPollInterval = setInterval(loadGatewayStatus, 3000);
}

function closeGatewayModal() {
  $("gateway_modal").style.display = "none";
  if (gatewayPollInterval) {
    clearInterval(gatewayPollInterval);
    gatewayPollInterval = null;
  }
}

let exitSlotsPollInterval = null;
function openExitSlotsPanel() {
  const panel = $("exit_slots_panel");
  if (!panel) return;
  panel.style.display = "block";
  $("exit_slots_error").style.display = "none";
  $("exit_slots_success").style.display = "none";
  $("exit_slots_3xui_wrap").style.display = "none";
  loadExitSlots(true);
  if (exitSlotsPollInterval) clearInterval(exitSlotsPollInterval);
  exitSlotsPollInterval = setInterval(function(){ loadExitSlots(false); }, 4000);
  panel.scrollIntoView({ behavior: "smooth", block: "start" });
}

function closeExitSlotsPanel() {
  const panel = $("exit_slots_panel");
  if (panel) panel.style.display = "none";
  if (exitSlotsPollInterval) {
    clearInterval(exitSlotsPollInterval);
    exitSlotsPollInterval = null;
  }
}

function toggleExitSlotsPanel() {
  const panel = $("exit_slots_panel");
  if (panel && panel.style.display === "block") { closeExitSlotsPanel(); }
  else { openExitSlotsPanel(); }
}

// 兼容旧入口（管理员菜单）：打开内联面板
function openExitSlotsModal() {
  if ($("admin_dropdown")) $("admin_dropdown").style.display = "none";
  openExitSlotsPanel();
}

async function loadExitSlots(fillForm) {
  try {
    const res = await fetch("./api/exit_slots");
    const data = await res.json();
    if (fillForm && data.config) {
      $("slot_count").value = data.config.count;
      $("slot_count").max = data.max_slots || 16;
      $("slot_country").value = data.config.country || "";
      if ($("slot_isp")) $("slot_isp").value = data.config.isp || "";
      $("slot_residential").checked = data.config.residential_only !== false;
    }
    renderExitSlots(data);
  } catch (e) {
    console.error("加载多出口状态失败", e);
  }
}

function renderExitSlots(data) {
  const wrap = $("exit_slots_list");
  const active = document.activeElement;
  if (active && active.id && (active.id.indexOf('slot_cf_') === 0 || active.id.indexOf('slot_isp_') === 0)) return;
  const slots = (data && data.slots) || [];
  const desired = (data && data.config) ? data.config.count : 0;
  const countryMap = (data && data.country_map) || {};
  const ispMap = (data && data.isp_map) || {};
  const globalCountry = (data && data.config) ? (data.config.country || '') : '';
  const globalIsp = (data && data.config) ? (data.config.isp || '') : '';
  if (desired === 0 && slots.length === 0) {
    wrap.innerHTML = '<div style="color: var(--text-secondary); font-size: 13px; text-align: center; padding: 16px;">多出口未启用。把「出口数量」设为大于 0 并点击应用即可开启。</div>';
    return;
  }
  if (slots.length === 0) {
    wrap.innerHTML = '<div style="color: var(--text-secondary); font-size: 13px; text-align: center; padding: 16px;">正在建立出口隧道，请稍候（首次拨号约需数秒）...</div>';
    return;
  }
  const ph = globalCountry ? ('跟随全局 ' + globalCountry) : '不限地区';
  const iph = globalIsp ? ('跟随全局 ' + globalIsp) : '不限运营商';
  let html = '';
  slots.forEach(function(s) {
    const paused = s.status === 'paused';
    const up = s.status === 'up';
    const dot = up ? 'var(--success)' : (paused ? 'var(--text-secondary)' : (s.status === 'pending' ? 'var(--warning)' : 'var(--danger)'));
    const statusText = up ? '运行中' : (paused ? '已停止' : (s.status === 'pending' ? '等待节点' : '已断开'));
    const loc = s.location || s.country || '—';
    const ip = s.ip || '—';
    const ipType = s.ip_type === 'residential' ? '住宅' : (s.ip_type === 'mobile' ? '移动' : (s.ip_type === 'hosting' ? '机房' : (s.ip_type || '—')));
    const msg = (!up && s.message) ? ('<div style="font-size:11px;color:var(--text-secondary);margin-top:4px;">' + s.message + '</div>') : '';
    const cf = (s.country_filter !== undefined ? s.country_filter : (countryMap[String(s.slot)] || ''));
    const sf = (s.isp_filter !== undefined ? s.isp_filter : (ispMap[String(s.slot)] || ''));
    const bs = 'flex-shrink:0;height:28px;padding:0 10px;font-size:12px;font-weight:600;border-radius:6px;border:1px solid var(--border-color);background:transparent;cursor:pointer;';
    // 运行/停止切换按钮
    const startStopBtn = paused
      ? '<button type="button" onclick="slotAction(\'start_slot\',' + s.slot + ',this)" style="' + bs + 'color:var(--success);">启动</button>'
      : '<button type="button" onclick="slotAction(\'stop_slot\',' + s.slot + ',this)" style="' + bs + 'color:var(--warning);">停止</button>';
    const switchBtn = paused ? ''
      : '<button type="button" onclick="switchExitSlot(' + s.slot + ',this)" title="换一个住宅 IP" style="' + bs + 'color:var(--text-primary);">换 IP</button>';
    const delBtn = '<button type="button" onclick="slotAction(\'delete_slot\',' + s.slot + ',this)" title="删除该槽位" style="' + bs + 'color:var(--danger);">删除</button>';
    html += '<div style="padding:10px 12px;border:1px solid var(--border-color);border-radius:10px;margin-bottom:8px;background:rgba(255,255,255,0.02);' + (paused ? 'opacity:0.7;' : '') + '">'
      + '<div style="display:flex;align-items:center;gap:12px;flex-wrap:wrap;">'
        + '<span style="width:9px;height:9px;border-radius:50%;background:' + dot + ';flex-shrink:0;box-shadow:0 0 8px ' + dot + ';"></span>'
        + '<div style="flex:1;min-width:140px;">'
          + '<div style="font-size:13px;color:var(--text-primary);font-weight:600;">槽位 #' + s.slot + ' · 代理端口 <span style="color:var(--primary);">' + s.port + '</span> <span style="font-size:11px;color:var(--text-secondary);font-weight:400;">(' + statusText + ')</span></div>'
          + '<div style="font-size:12px;color:var(--text-secondary);margin-top:2px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;">' + loc + ' · ' + ip + ' · ' + ipType + '</div>'
          + msg
        + '</div>'
        + switchBtn + startStopBtn + delBtn
      + '</div>'
      + '<div style="display:flex;align-items:center;gap:8px;margin-top:8px;">'
        + '<span style="font-size:11px;color:var(--text-secondary);flex-shrink:0;width:52px;">本槽地区</span>'
        + '<input type="text" id="slot_cf_' + s.slot + '" value="' + cf + '" placeholder="' + ph + '" style="flex:1;min-width:0;height:28px;font-size:12px;background:rgba(255,255,255,0.03);border:1px solid var(--border-color);color:var(--text-primary);border-radius:6px;padding:0 8px;outline:none;">'
        + '<button type="button" onclick="saveSlotCountry(' + s.slot + ',this)" style="flex-shrink:0;height:28px;padding:0 10px;font-size:12px;font-weight:600;border-radius:6px;border:1px solid var(--border-color);background:transparent;color:var(--text-secondary);cursor:pointer;">设定</button>'
      + '</div>'
      + '<div style="display:flex;align-items:center;gap:8px;margin-top:6px;">'
        + '<span style="font-size:11px;color:var(--text-secondary);flex-shrink:0;width:52px;">本槽运营商</span>'
        + '<input type="text" id="slot_isp_' + s.slot + '" value="' + (sf || '') + '" placeholder="' + iph + '" style="flex:1;min-width:0;height:28px;font-size:12px;background:rgba(255,255,255,0.03);border:1px solid var(--border-color);color:var(--text-primary);border-radius:6px;padding:0 8px;outline:none;">'
        + '<button type="button" onclick="saveSlotIsp(' + s.slot + ',this)" style="flex-shrink:0;height:28px;padding:0 10px;font-size:12px;font-weight:600;border-radius:6px;border:1px solid var(--border-color);background:transparent;color:var(--text-secondary);cursor:pointer;">设定</button>'
      + '</div>'
    + '</div>';
  });
  html += '<button type="button" onclick="addEmptySlot(this)" style="width:100%;height:34px;margin-top:4px;font-size:13px;font-weight:600;border-radius:8px;border:1px dashed var(--border-color);background:transparent;color:var(--text-secondary);cursor:pointer;">+ 新增空槽位</button>';
  wrap.innerHTML = html;
}

async function slotAction(api, slot, btn) {
  const old = btn.textContent; btn.disabled = true; btn.textContent = '...';
  $("exit_slots_error").style.display = "none"; $("exit_slots_success").style.display = "none";
  if (api === 'delete_slot' && !confirm('确定删除槽位 #' + slot + '？其代理端口将停止监听。')) { btn.disabled = false; btn.textContent = old; return; }
  try {
    const res = await fetch("./api/" + api, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ slot: slot }) });
    const data = await res.json();
    if (data.ok) { $("exit_slots_success").textContent = data.message || '操作成功'; $("exit_slots_success").style.display = "block"; }
    else { $("exit_slots_error").textContent = data.error || '操作失败'; $("exit_slots_error").style.display = "block"; }
  } catch (e) { $("exit_slots_error").textContent = "请求失败: " + e; $("exit_slots_error").style.display = "block"; }
  finally { btn.disabled = false; btn.textContent = old; loadExitSlots(false); }
}

async function addEmptySlot(btn) {
  const old = btn.textContent; btn.disabled = true; btn.textContent = '新增中...';
  $("exit_slots_error").style.display = "none"; $("exit_slots_success").style.display = "none";
  try {
    const res = await fetch("./api/add_slot", { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
    const data = await res.json();
    if (data.ok) { $("exit_slots_success").textContent = data.message || '已新增槽位'; $("exit_slots_success").style.display = "block"; }
    else { $("exit_slots_error").textContent = data.error || '新增失败'; $("exit_slots_error").style.display = "block"; }
  } catch (e) { $("exit_slots_error").textContent = "请求失败: " + e; $("exit_slots_error").style.display = "block"; }
  finally { btn.disabled = false; btn.textContent = old; loadExitSlots(false); }
}

async function switchExitSlot(slot, btn) {
  const old = btn.textContent; btn.disabled = true; btn.textContent = '切换中...';
  $("exit_slots_error").style.display = "none"; $("exit_slots_success").style.display = "none";
  try {
    const res = await fetch("./api/switch_exit_slot", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ slot: slot })
    });
    const data = await res.json();
    if (data.ok) {
      $("exit_slots_success").textContent = '槽位 #' + slot + ' 已切换至 ' + (data.country || '') + ' ' + (data.ip || '');
      $("exit_slots_success").style.display = "block";
    } else {
      $("exit_slots_error").textContent = data.error || "切换失败";
      $("exit_slots_error").style.display = "block";
    }
  } catch (e) {
    $("exit_slots_error").textContent = "请求失败: " + e; $("exit_slots_error").style.display = "block";
  } finally {
    btn.disabled = false; btn.textContent = old; loadExitSlots(false);
  }
}

async function saveSlotCountry(slot, btn) {
  const old = btn.textContent; btn.disabled = true; btn.textContent = '...';
  $("exit_slots_error").style.display = "none"; $("exit_slots_success").style.display = "none";
  try {
    const val = ($("slot_cf_" + slot) || {}).value || "";
    const res = await fetch("./api/set_slot_country", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ slot: slot, country: val })
    });
    const data = await res.json();
    if (data.ok) {
      $("exit_slots_success").textContent = '槽位 #' + slot + ' 地区已设为 ' + (val || '跟随全局') + '，正在切换...';
      $("exit_slots_success").style.display = "block";
    } else {
      $("exit_slots_error").textContent = data.error || "设定失败";
      $("exit_slots_error").style.display = "block";
    }
  } catch (e) {
    $("exit_slots_error").textContent = "请求失败: " + e; $("exit_slots_error").style.display = "block";
  } finally {
    btn.disabled = false; btn.textContent = old; loadExitSlots(false);
  }
}

async function saveSlotIsp(slot, btn) {
  const old = btn.textContent; btn.disabled = true; btn.textContent = '...';
  $("exit_slots_error").style.display = "none"; $("exit_slots_success").style.display = "none";
  try {
    const val = ($("slot_isp_" + slot) || {}).value || "";
    const res = await fetch("./api/set_slot_isp", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ slot: slot, isp: val })
    });
    const data = await res.json();
    if (data.ok) {
      $("exit_slots_success").textContent = '槽位 #' + slot + ' 运营商已设为 ' + (val || '跟随全局') + '，正在切换...';
      $("exit_slots_success").style.display = "block";
    } else {
      $("exit_slots_error").textContent = data.error || "设定失败";
      $("exit_slots_error").style.display = "block";
    }
  } catch (e) {
    $("exit_slots_error").textContent = "请求失败: " + e; $("exit_slots_error").style.display = "block";
  } finally {
    btn.disabled = false; btn.textContent = old; loadExitSlots(false);
  }
}

async function saveExitSlots(event) {
  event.preventDefault();
  const btn = $("exit_slots_submit_btn");
  $("exit_slots_error").style.display = "none";
  $("exit_slots_success").style.display = "none";
  btn.disabled = true;
  const oldText = btn.textContent;
  btn.textContent = "应用中...";
  try {
    const payload = {
      count: parseInt($("slot_count").value || "0", 10),
      country: $("slot_country").value.trim(),
      isp: ($("slot_isp") ? $("slot_isp").value : "").trim(),
      residential_only: $("slot_residential").checked
    };
    const res = await fetch("./api/update_exit_slots", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
    });
    const data = await res.json();
    if (data.ok) {
      $("exit_slots_success").textContent = data.message || "已应用";
      $("exit_slots_success").style.display = "block";
      loadExitSlots(false);
    } else {
      $("exit_slots_error").textContent = data.error || "应用失败";
      $("exit_slots_error").style.display = "block";
    }
  } catch (e) {
    $("exit_slots_error").textContent = "请求失败: " + e;
    $("exit_slots_error").style.display = "block";
  } finally {
    btn.disabled = false;
    btn.textContent = oldText;
  }
}

async function exportThreeXui() {
  try {
    const res = await fetch("./api/exit_slots/3xui");
    const data = await res.json();
    $("exit_slots_3xui").value = JSON.stringify(data, null, 2);
    $("exit_slots_3xui_wrap").style.display = "block";
  } catch (e) {
    $("exit_slots_error").textContent = "导出失败: " + e;
    $("exit_slots_error").style.display = "block";
  }
}

function copyThreeXui() {
  const ta = $("exit_slots_3xui");
  ta.select();
  try { document.execCommand("copy"); } catch (e) {}
  if (navigator.clipboard) { navigator.clipboard.writeText(ta.value).catch(function(){}); }
  const ok = $("exit_slots_success");
  ok.textContent = "已复制到剪贴板";
  ok.style.display = "block";
  setTimeout(function(){ ok.style.display = "none"; }, 1500);
}

async function loadGatewayStatus() {
  try {
    const res = await fetch("./api/gateway_status");
    const data = await res.json();
    if (data.ok && data.services) {
      renderGatewayServices(data.services);
    }
  } catch (e) {
    console.error("加载网关状态失败", e);
  }
}

function renderGatewayServices(services) {
  const container = $("gateway_services_list");
  if (!container) return;

  let html = "";
  services.forEach(s => {
    const statusText = s.status === "running" ? "正在运行" : "已停止";
    const badgeClass = s.status === "running" ? "available" : "unavailable";
    const statusPulse = s.status === "running" ? '<span class="badge-pulse"></span>' : '';

    html += `
      <div style="background: rgba(255, 255, 255, 0.02); border: 1px solid var(--border-color); border-radius: 10px; padding: 12px 16px; display: flex; flex-direction: column; gap: 6px;">
        <div style="display: flex; justify-content: space-between; align-items: center;">
          <strong style="font-size: 14px; color: var(--text-primary);">${esc(s.name)}</strong>
          <span class="badge ${badgeClass}">${statusPulse}${statusText}</span>
        </div>
        <div style="font-size: 12px; color: var(--text-secondary);">${esc(s.details || "-")}</div>
        ${s.error ? `
          <div style="font-size: 12px; color: var(--danger); background: rgba(244,63,94,0.08); border: 1px solid rgba(244,63,94,0.15); border-radius: 6px; padding: 6px 10px; margin-top: 4px; line-height: 1.4;">
            ⚠️ 诊断原因: ${esc(s.error)}
          </div>
        ` : ''}
      </div>
    `;
  });
  container.innerHTML = html;
}

let logsPollInterval = null;
let rawLogsCache = [];

function openLogsModal() {
  $("admin_dropdown").style.display = "none";
  $("logs_modal").style.display = "flex";
  loadLogs();
  if (logsPollInterval) clearInterval(logsPollInterval);
  logsPollInterval = setInterval(loadLogs, 2500);
}

function closeLogsModal() {
  $("logs_modal").style.display = "none";
  if (logsPollInterval) {
    clearInterval(logsPollInterval);
    logsPollInterval = null;
  }
}

async function loadLogs() {
  try {
    const res = await fetch("./api/logs");
    const data = await res.json();
    if (data.logs) {
      rawLogsCache = data.logs;
      filterAndRenderLogs();
    }
  } catch (e) {
    console.error("加载日志失败", e);
  }
}

function filterAndRenderLogs() {
  const filterVal = $("log_filter_select").value;
  const term = $("log_terminal_container");
  if (!term) return;

  let filtered = rawLogsCache;
  if (filterVal === "proxy") {
    filtered = rawLogsCache.filter(l => l.module === "Proxy");
  } else if (filterVal === "vpn") {
    filtered = rawLogsCache.filter(l => l.module === "VPN");
  } else if (filterVal === "system") {
    filtered = rawLogsCache.filter(l => !["Proxy", "VPN"].includes(l.module));
  }

  if (filtered.length === 0) {
    term.innerHTML = `<div style="color: var(--text-secondary); text-align: center; margin-top: 150px;">暂无该类型日志。</div>`;
    return;
  }

  const linesHtml = filtered.map(l => {
    let color = "#a5b4fc";
    if (l.module === "Proxy") color = "#38bdf8";
    if (l.module === "VPN") color = "#34d399";
    if (l.level === "WARNING") color = "#fbbf24";
    if (l.level === "ERROR") color = "#f43f5e";

    return `<div style="color: ${color}; margin-bottom: 4px;">[${esc(l.timestamp)}] [${esc(l.level)}] [${esc(l.module)}] ${esc(l.message)}</div>`;
  }).join("");

  const isAtBottom = term.scrollHeight - term.clientHeight <= term.scrollTop + 50;

  term.innerHTML = linesHtml;

  if (isAtBottom) {
    term.scrollTop = term.scrollHeight;
  }
}

function copyLogContent() {
  const term = $("log_terminal_container");
  if (!term) return;

  const text = term.innerText || term.textContent;
  if (!text || text.includes("暂无今日") || text.includes("暂无该类型")) {
    alert("当前没有可供复制的日志。");
    return;
  }

  navigator.clipboard.writeText(text).then(() => {
    alert("日志内容已成功复制到剪贴板！");
  }).catch(err => {
    console.error("复制失败", err);
    const ta = document.createElement("textarea");
    ta.value = text;
    document.body.appendChild(ta);
    ta.select();
    document.execCommand("copy");
    document.body.removeChild(ta);
    alert("日志内容已复制到剪贴板！");
  });
}

function exportLogContent() {
  const term = $("log_terminal_container");
  if (!term) return;

  const text = term.innerText || term.textContent;
  if (!text || text.includes("暂无今日") || text.includes("暂无该类型")) {
    alert("当前没有可供导出的日志。");
    return;
  }

  const blob = new Blob([text], { type: "text/plain;charset=utf-8" });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  const dateStr = new Date().toISOString().slice(0, 10);
  const filterVal = $("log_filter_select").value;
  a.download = `vpngate_log_${filterVal}_${dateStr}.txt`;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  URL.revokeObjectURL(url);
}
</script>
</body></html>"""

def check_proxy_health() -> dict[str, Any]:
    # 1. 检测代理服务端口是否在监听
    is_ipv6 = ":" in LOCAL_PROXY_HOST
    af = socket.AF_INET6 if is_ipv6 else socket.AF_INET
    s = None
    try:
        s = socket.socket(af, socket.SOCK_STREAM)
        s.settimeout(1.5)
        connect_host = LOCAL_PROXY_HOST
        if connect_host in ("::", "0.0.0.0", ""):
            connect_host = "::1" if is_ipv6 else "127.0.0.1"
        try:
            s.connect((connect_host, LOCAL_PROXY_PORT))
        except Exception as e:
            if connect_host == "::1":
                s.close()
                s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                s.settimeout(1.5)
                s.connect(("127.0.0.1", LOCAL_PROXY_PORT))
            else:
                raise e
    except Exception as e:
        diag = vpn_utils.diagnose_local_obstructions(LOCAL_PROXY_PORT, host=LOCAL_PROXY_HOST)
        diag_msg = diag[1] if diag else f"端口 {LOCAL_PROXY_PORT} 连接失败，原因: {e}"
        return {
            "ok": False,
            "error": f"代理服务未运行 ({diag_msg})"
        }
    finally:
        if s is not None:
            try:
                s.close()
            except Exception:
                pass

    # 2. 检测当前主连接实际使用的虚拟网卡。热备用提升后它可能不是 tun0。
    main_device = current_main_device()
    main_table = current_main_table()
    tun_path = Path("/sys/class/net") / main_device
    if sys.platform.startswith("linux") and not tun_path.exists():
        return {
            "ok": False,
            "error": f"[错误代码 3004] [ERR_ROUTE_DEV_NOT_FOUND] VPN 虚拟网卡 ({main_device}) 未启用，请确保当前已成功连接 VPN 节点"
        }
    if not ensure_policy_routing(main_device, main_table):
        return {
            "ok": False,
            "error": "[错误代码 3003] [ERR_ROUTE_TABLE_ADD_FAILED] VPN 策略路由缺失且自动恢复失败"
        }

    if LOCAL_PROXY_HOST == "::":
        proxy_hosts = ["[::1]", "127.0.0.1"]
    elif LOCAL_PROXY_HOST == "0.0.0.0":
        proxy_hosts = ["127.0.0.1"]
    elif ":" in LOCAL_PROXY_HOST:
        proxy_hosts = [f"[{LOCAL_PROXY_HOST}]", "127.0.0.1"]
    else:
        proxy_hosts = [LOCAL_PROXY_HOST]

    # 3. 使用 curl 通过本地 SOCKS5 代理接口测试 IP 与实际延迟
    def _curl_check_ip(url: str) -> dict[str, Any] | None:
        for p_host in proxy_hosts:
            proxy_url = f"socks5h://{p_host}:{LOCAL_PROXY_PORT}"
            proxy_user, proxy_pass = proxy_server.get_proxy_credentials()
            cmd = [
                "curl", "-s",
                "-w", "\n%{time_total} %{http_code}",
                "-x", proxy_url,
                url,
                "--max-time", "5"
            ]
            if proxy_user is not None and proxy_pass is not None:
                cmd.extend(["--proxy-user", f"{proxy_user}:{proxy_pass}"])
            try:
                res = subprocess.run(cmd, capture_output=True, text=True, timeout=6)
                if res.returncode == 0:
                    lines = res.stdout.strip().splitlines()
                    if len(lines) >= 2:
                        ip = lines[0].strip()
                        time_info = lines[1].strip().split()
                        if len(time_info) == 2:
                            total_time_str, http_code = time_info
                            if http_code == "200" and ip:
                                latency_ms = int(float(total_time_str) * 1000)
                                return {"ok": True, "ip": ip, "latency_ms": latency_ms}
            except Exception:
                pass
        return None

    def _curl_check_required_url(url: str) -> bool:
        for p_host in proxy_hosts:
            proxy_url = f"socks5h://{p_host}:{LOCAL_PROXY_PORT}"
            proxy_user, proxy_pass = proxy_server.get_proxy_credentials()
            cmd = [
                "curl", "-sS", "-o", os.devnull,
                "-w", "%{http_code}",
                "-x", proxy_url,
                url,
                "--max-time", "8",
            ]
            if proxy_user is not None and proxy_pass is not None:
                cmd.extend(["--proxy-user", f"{proxy_user}:{proxy_pass}"])
            try:
                res = subprocess.run(cmd, capture_output=True, text=True, timeout=9)
                if res.returncode == 0:
                    status = int(res.stdout.strip())
                    if 200 <= status < 400:
                        return True
            except Exception:
                pass
        return False

    try:
        result = None
        for url in ("https://api.ipify.org", "https://icanhazip.com", "https://ifconfig.me/ip"):
            result = _curl_check_ip(url)
            if result:
                break
        if result and LOCAL_PROXY_REQUIRED_URL:
            if not _curl_check_required_url(LOCAL_PROXY_REQUIRED_URL):
                return {
                    "ok": False,
                    "error_code": "client_probe_unreachable",
                    "error": "[ERR_CLIENT_PROBE_UNREACHABLE] 客户端延迟检测目标无法通过当前 VPN 出口访问",
                }
        if result:
            return result

        connectivity_ok = False
        if LOCAL_PROXY_REQUIRED_URL:
            connectivity_ok = _curl_check_required_url(LOCAL_PROXY_REQUIRED_URL)
            if not connectivity_ok:
                return {
                    "ok": False,
                    "error_code": "client_probe_unreachable",
                    "error": "[ERR_CLIENT_PROBE_UNREACHABLE] 客户端延迟检测目标无法通过当前 VPN 出口访问",
                }
        else:
            connectivity_ok = any(
                _curl_check_required_url(url)
                for url in (
                    "https://www.gstatic.com/generate_204",
                    "https://cp.cloudflare.com/generate_204",
                )
            )
        if connectivity_ok:
            previous = get_state()
            return {
                "ok": True,
                "ip": str(previous.get("proxy_ip") or "-"),
                "latency_ms": int(previous.get("proxy_latency_ms") or 0),
                "probe_degraded": True,
            }

        # 此时外网测试失败，检测本地代理端口是否依然能连通。若仍能连通，直接抛出出口测试失败，不调用占用诊断
        port_still_listening = False
        test_sock = None
        try:
            test_sock = socket.socket(af, socket.SOCK_STREAM)
            test_sock.settimeout(1.0)
            connect_host = LOCAL_PROXY_HOST
            if connect_host in ("::", "0.0.0.0", ""):
                connect_host = "::1" if is_ipv6 else "127.0.0.1"
            try:
                test_sock.connect((connect_host, LOCAL_PROXY_PORT))
                port_still_listening = True
            except Exception:
                if connect_host == "::1":
                    test_sock.close()
                    test_sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                    test_sock.settimeout(1.0)
                    test_sock.connect(("127.0.0.1", LOCAL_PROXY_PORT))
                    port_still_listening = True
        except Exception:
            pass
        finally:
            if test_sock is not None:
                try:
                    test_sock.close()
                except Exception:
                    pass

        if not port_still_listening:
            diag = vpn_utils.diagnose_local_obstructions(LOCAL_PROXY_PORT, host=LOCAL_PROXY_HOST)
            if diag:
                return {"ok": False, "error": f"出口连接测试失败 | 本机诊断结果: {diag[1]}"}

        return {"ok": False, "error": "出口连接测试失败（3 个 IP 查询站和 2 个普通 HTTPS 目标均无法连通）"}
    except Exception as e:
        return {"ok": False, "error": f"出口连接测试异常: {e}"}

def main_health_check_deferred() -> bool:
    return (not main_connection_enabled()
            or main_connection_in_progress.is_set()
            or not main_assignment_coordinator.background_mutation_allowed()
            or (is_connecting and not maintenance_scan_active.is_set()))


_main_jitter_lock = threading.Lock()
_main_jitter_timestamps: list[float] = []
_last_main_jitter_alert_at = 0.0
MAIN_JITTER_WINDOW_SECONDS = 900.0
MAIN_JITTER_THRESHOLD = 3


def _record_main_jitter(now: float | None = None) -> bool:
    """记录主连接瞬时探测失败并在 15 分钟窗口内累计达到阈值时触发可观测抖动事件。"""
    global _last_main_jitter_alert_at
    ts = time.time() if now is None else float(now)
    with _main_jitter_lock:
        cutoff = ts - MAIN_JITTER_WINDOW_SECONDS
        _main_jitter_timestamps[:] = [t for t in _main_jitter_timestamps if t >= cutoff][-19:]
        _main_jitter_timestamps.append(ts)
        recent_count = len(_main_jitter_timestamps)
        if recent_count >= MAIN_JITTER_THRESHOLD and ts - _last_main_jitter_alert_at >= MAIN_JITTER_WINDOW_SECONDS:
            _last_main_jitter_alert_at = ts
            should_alert = True
        else:
            should_alert = False
    if should_alert:
        recovery_event(
            "main",
            "egress_jitter",
            recent_failures=recent_count,
            window_seconds=int(MAIN_JITTER_WINDOW_SECONDS),
        )
        log_to_json(
            "WARNING",
            "Proxy",
            f"主连接在最近 {int(MAIN_JITTER_WINDOW_SECONDS // 60)} 分钟内已发生 {recent_count} 次瞬时全探测超时，建议关注节点稳定性或提前切换至高分热备",
        )
    return should_alert


def background_proxy_checker() -> None:
    global last_checker_heartbeat, is_connecting, main_egress_fail_count
    time.sleep(30)
    while True:
        last_checker_heartbeat = time.time()
        try:
            if main_health_check_deferred():
                time.sleep(5)
                continue

            checked_identity = (active_openvpn_node_id, active_openvpn_process, current_main_device())
            res = check_proxy_health()
            if checked_identity != (active_openvpn_node_id, active_openvpn_process, current_main_device()):
                continue
            if res["ok"]:
                set_state(
                    proxy_ok=True,
                    proxy_ip=res["ip"],
                    proxy_latency_ms=res["latency_ms"],
                    proxy_error="",
                    last_check_at=time.time(),
                )
                main_egress_fail_count = 0
                if active_openvpn_node_id:
                    egress_repair_store.mark_healthy("main", active_openvpn_node_id)
                log_to_json("INFO", "Proxy", f"代理可用，IP: {res['ip']}, 延迟: {res['latency_ms']} ms")
            else:
                error_msg = res.get("error", "未知错误")
                if active_openvpn_node_id:
                    print(f"[警告] {LOCAL_PROXY_PORT} 端口本地代理当前不可用！原因: {error_msg}", flush=True)
                    log_to_json("WARNING", "Proxy", f"代理不可用: {error_msg}")
                    _record_main_jitter()
                # If we intended to have an active VPN node but proxy failed, trigger auto-switch
                if active_openvpn_node_id:
                    ui_cfg = load_ui_config()
                    routing_mode = ui_cfg.get("routing_mode", "auto")
                    # 连续失败阈值：单次出口抖动不立即切换/重连，避免无谓漂移与下游频繁断连。
                    main_egress_fail_count += 1
                    if main_egress_fail_count < _recovery_settings()["failureThreshold"]:
                        previous = get_state()
                        previous_ok = bool(previous.get("proxy_ok"))
                        set_state(
                            # 保留上一次已确认的运行身份，避免一次探测抖动
                            # 让 Gateway 立即把出口显示成最终故障。
                            proxy_ok=previous_ok,
                            proxy_ip=str(previous.get("proxy_ip") or "-") if previous_ok else "-",
                            proxy_latency_ms=int(previous.get("proxy_latency_ms") or 0) if previous_ok else 0,
                            proxy_error=error_msg,
                            last_check_message=(
                                f"主连接瞬时探测失败，正在进行第 {main_egress_fail_count} "
                                f"/{_recovery_settings()['failureThreshold']} 次确认"
                            ),
                        )
                        recovery_event("main", "failure_observed", attempt=main_egress_fail_count)
                    else:
                        main_egress_fail_count = 0
                        set_state(
                            proxy_ok=False,
                            proxy_ip="-",
                            proxy_latency_ms=0,
                            proxy_error=error_msg,
                        )
                        with lock:
                            nodes = read_nodes()
                            active_node = next((n for n in nodes if n.get("id") == active_openvpn_node_id), None)
                        if routing_mode != "fixed_ip":
                            with lock:
                                if active_node:
                                    mark_blacklisted(active_node, f"代理连通性检测失败: {error_msg}")
                                    active_node["probe_status"] = "unavailable"
                                    write_json(NODES_FILE, sort_all_nodes(nodes))
                            failed_snapshot = {
                                "candidate_id": str(active_openvpn_node_id or ""),
                                "country": str((active_node or {}).get("country_short") or ""),
                            }
                            repair_main_once(failed_snapshot)
                            schedule_valid_pool_replenishment("主出口健康检查淘汰失效节点")
                        else:
                            failed_id = str(active_openvpn_node_id or "")
                            country = str((active_node or {}).get("country_short") or "")
                            if egress_repair_store.claim("main", failed_id, country):
                                stop_active_openvpn()
                                egress_repair_store.require_manual("main", "fixed_ip_failed")
                            print(f"[代理守护线程] 固定 IP 节点不可用，已停止自动重试，等待人工更换: {failed_id}", flush=True)
                else:
                    set_state(
                        proxy_ok=False,
                        proxy_ip="-",
                        proxy_latency_ms=0,
                        proxy_error=error_msg,
                    )
        except Exception as e:
            print(f"[错误] 代理后台检测发生异常: {e}", flush=True)
            log_to_json("ERROR", "Proxy", f"检测守护线程发生异常: {e}")
        time.sleep(_recovery_settings()["healthIntervalSeconds"])

def active_node_pinger() -> None:
    global last_pinger_heartbeat
    last_written_latency = ""
    while True:
        last_pinger_heartbeat = time.time()
        try:
            next_latency = ""
            if active_openvpn_running() and active_openvpn_node_id:
                nodes = read_nodes()
                node = next((n for n in nodes if n.get("id") == active_openvpn_node_id), None)
                if node:
                    ip = node.get("ip") or node.get("remote_host")
                    port = parse_int(node.get("remote_port"))
                    fallback = parse_int(node.get("ping"))
                    if ip:
                        latency = vpn_utils.ping_latency_ms(ip, port, fallback)
                        next_latency = f"{latency} ms" if latency > 0 else "检测超时"
                    else:
                        next_latency = "检测超时"
                else:
                    next_latency = "检测超时"
            elif is_connecting:
                next_latency = "测试中..."
            else:
                next_latency = "无活动连接"
            if next_latency and next_latency != last_written_latency:
                set_state(active_node_latency=next_latency)
                last_written_latency = next_latency
        except Exception as e:
            print(f"[ERROR] active_node_pinger error: {e}", flush=True)
        time.sleep(30)


class Handler(BaseHTTPRequestHandler):
    def get_secret_path(self) -> str:
        ui_cfg = load_ui_config()
        return ui_cfg.get("secret_path", "EJsW2EeBo9lY")

    def is_authorized(self) -> bool:
        ui_cfg = load_ui_config()
        pwd = ui_cfg.get("password")
        if not pwd:
            print("[Auth] 管理后台密码为空，已拒绝访问。请检查 ui_auth.json。", flush=True)
            return False

        cookie_header = self.headers.get("Cookie", "")
        cookies = {}
        if cookie_header:
            for item in cookie_header.split(";"):
                item = item.strip()
                if "=" in item:
                    k, v = item.split("=", 1)
                    cookies[k.strip()] = v.strip()

        session_token = cookies.get("session")
        if not session_token:
            return False

        with lock:
            exp_time = active_sessions.get(session_token)
            if exp_time is not None and exp_time > time.time():
                return True
        return False

    def validate_path(self) -> str:
        secret_path = self.get_secret_path()
        request_path = urllib.parse.urlsplit(self.path).path
        if not secret_path:
            return request_path
        if request_path == f"/{secret_path}":
            self.send_response(HTTPStatus.FOUND)
            self.send_header("Location", f"/{secret_path}/")
            self.end_headers()
            return ""
        prefix = f"/{secret_path}/"
        if request_path.startswith(prefix):
            return "/" + request_path[len(prefix):]
        self.send_response(HTTPStatus.NOT_FOUND)
        self.end_headers()
        return ""

    def log_message(self, format: str, *args: Any) -> None:
        print(f"[{self.log_date_time_string()}] {format % args}", flush=True)

    def send_bytes(self, body: bytes, content_type: str, status: HTTPStatus = HTTPStatus.OK) -> None:
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body)

    def send_json(self, data: Any, status: HTTPStatus = HTTPStatus.OK) -> None:
        self.send_bytes(json.dumps(data, ensure_ascii=False).encode("utf-8"), "application/json; charset=utf-8", status)

    def read_request_body(self, max_bytes: int = 65536) -> bytes:
        length = parse_int(self.headers.get("Content-Length"))
        if length < 0:
            raise ValueError("Content-Length 无效")
        if length > max_bytes:
            raise ValueError(f"请求体过大，最大允许 {max_bytes} 字节")
        return self.rfile.read(length) if length > 0 else b""

    def read_json_body(self, max_bytes: int = 65536) -> dict[str, Any]:
        body = self.read_request_body(max_bytes)
        if not body:
            return {}
        data = json.loads(body.decode("utf-8"))
        if not isinstance(data, dict):
            raise ValueError("请求 JSON 必须是对象")
        return data

    def do_GET(self) -> None:
        effective_path = self.validate_path()
        if effective_path == "": return

        if not self.is_authorized():
            if effective_path in ("/", "/index.html"):
                self.send_bytes(LOGIN_HTML.encode("utf-8"), "text/html; charset=utf-8")
                return
            else:
                self.send_json({"error": "Unauthorized"}, HTTPStatus.UNAUTHORIZED)
                return

        if effective_path in ("/", "/index.html"):
            self.send_bytes(INDEX_HTML.encode("utf-8"), "text/html; charset=utf-8")
        elif effective_path == "/api/nodes":
            global last_active_ping_time, last_active_latency, active_openvpn_node_id
            nodes = read_nodes()
            active_node = next((n for n in nodes if active_openvpn_node_id and n.get("id") == active_openvpn_node_id), None)
            for n in nodes:
                n["active"] = (active_openvpn_node_id and n.get("id") == active_openvpn_node_id)
            if active_node:
                ip = active_node.get("ip") or active_node.get("remote_host")
                if ip:
                    now = time.time()
                    if now - last_active_ping_time > 15.0:
                        last_active_ping_time = now
                        def bg_ping(ip_addr: str, port: int, fallback: int) -> None:
                            global last_active_latency
                            try:
                                latency = vpn_utils.ping_latency_ms(ip_addr, port, fallback)
                                if latency > 0:
                                    last_active_latency = latency
                            except Exception:
                                pass
                        threading.Thread(
                            target=bg_ping,
                            args=(ip, parse_int(active_node.get("remote_port")), parse_int(active_node.get("ping"))),
                            daemon=True
                        ).start()
                    if last_active_latency > 0:
                        active_node["latency_ms"] = last_active_latency
            self.send_json(
                build_web_node_snapshot(
                    nodes,
                    get_state(),
                    country_catalog_snapshot(),
                    country_refresh_snapshot(),
                )
            )
        elif effective_path.startswith("/configs/"):
            filename = urllib.parse.unquote(effective_path.removeprefix("/configs/"))
            with lock:
                nodes = read_nodes()
                node = next((n for n in nodes if Path(n.get("config_file", "")).name == filename), None)
            if node and node.get("config_text"):
                self.send_bytes(node["config_text"].encode("utf-8"), "application/x-openvpn-profile")
            else:
                self.send_json({"error": "not found"}, HTTPStatus.NOT_FOUND)
        elif effective_path == "/api/gateway_status":
            web_ui_status = {
                "name": "Web 管理服务",
                "status": "running",
                "details": f"监听地址: {load_ui_config().get('host', UI_HOST)}:{load_ui_config().get('port', UI_PORT)}",
                "error": ""
            }
            proxy_ok = False
            proxy_err = ""
            is_ipv6 = ":" in LOCAL_PROXY_HOST
            af = socket.AF_INET6 if is_ipv6 else socket.AF_INET
            s = None
            try:
                s = socket.socket(af, socket.SOCK_STREAM)
                s.settimeout(0.5)
                connect_host = LOCAL_PROXY_HOST
                if connect_host in ("::", "0.0.0.0", ""):
                    connect_host = "::1" if is_ipv6 else "127.0.0.1"
                try:
                    s.connect((connect_host, LOCAL_PROXY_PORT))
                    proxy_ok = True
                except Exception:
                    if connect_host == "::1":
                        s.close()
                        s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                        s.settimeout(0.5)
                        s.connect(("127.0.0.1", LOCAL_PROXY_PORT))
                        proxy_ok = True
                    else:
                        raise
            except Exception as e:
                diag = vpn_utils.diagnose_local_obstructions(LOCAL_PROXY_PORT, host=LOCAL_PROXY_HOST)
                proxy_err = diag[1] if diag else f"本地代理网关无法连通: {e}"
            finally:
                if s is not None:
                    try:
                        s.close()
                    except Exception:
                        pass
            proxy_gateway_status = {
                "name": "本地代理网关",
                "status": "running" if proxy_ok else "stopped",
                "details": f"监听地址: {LOCAL_PROXY_HOST}:{LOCAL_PROXY_PORT}",
                "error": proxy_err
            }
            ovpn_ok = active_openvpn_running()
            ovpn_err = ""
            ovpn_details = "未连接"
            if ovpn_ok:
                ovpn_details = f"已连接节点: {active_openvpn_node_id}"
                if sys.platform.startswith("linux"):
                    if not (Path("/sys/class/net") / current_main_device()).exists():
                        ovpn_err = f"[警告] 虚拟网卡 ({current_main_device()}) 未启用，可能存在策略路由配置问题。"
            else:
                if active_openvpn_node_id:
                    ovpn_err = "连接已中断或 OpenVPN 核心程序异常退出。"
                    ovpn_details = f"尝试连接节点 {active_openvpn_node_id} 失败"
            openvpn_status = {
                "name": "OpenVPN 核心连接",
                "status": "running" if ovpn_ok else "stopped",
                "details": ovpn_details,
                "error": ovpn_err
            }
            now = time.time()
            server_uptime = now - server_start_time
            collector_ok = (last_collector_heartbeat > 0.0 and now - last_collector_heartbeat < (CHECK_INTERVAL_SECONDS * 1.5)) or (server_uptime < 15.0)
            collector_status = {
                "name": "节点同步守护线程",
                "status": "running" if collector_ok else "stopped",
                "details": f"上次心跳: {time.strftime('%Y-%m-%d %H:%M:%S', time.localtime(last_collector_heartbeat)) if last_collector_heartbeat > 0 else '等待启动'}",
                "error": "" if collector_ok else "线程可能已异常终止，导致无法在后台拉取和测速新节点。"
            }
            checker_ok = (last_checker_heartbeat > 0.0 and now - last_checker_heartbeat < 90.0) or (server_uptime < 35.0)
            checker_status = {
                "name": "出口检测守护线程",
                "status": "running" if checker_ok else "stopped",
                "details": f"上次心跳: {time.strftime('%Y-%m-%d %H:%M:%S', time.localtime(last_checker_heartbeat)) if last_checker_heartbeat > 0 else '等待启动'}",
                "error": "" if checker_ok else "线程可能已挂起或终止，导致无法实时获取代理出口状态。"
            }
            pinger_ok = (last_pinger_heartbeat > 0.0 and now - last_pinger_heartbeat < 30.0) or (server_uptime < 15.0)
            pinger_status = {
                "name": "延迟测速守护线程",
                "status": "running" if pinger_ok else "stopped",
                "details": f"上次心跳: {time.strftime('%Y-%m-%d %H:%M:%S', time.localtime(last_pinger_heartbeat)) if last_pinger_heartbeat > 0 else '等待启动'}",
                "error": "" if pinger_ok else "线程可能已中止，无法实时刷新活动节点的 Ping 延迟。"
            }
            self.send_json({
                "ok": True,
                "services": [
                    web_ui_status,
                    proxy_gateway_status,
                    openvpn_status,
                    collector_status,
                    checker_status,
                    pinger_status
                ]
            })
        elif effective_path == "/api/logs":
            logs_dir = DATA_DIR / "logs"
            date_str = time.strftime("%Y-%m-%d", time.localtime())
            log_file = logs_dir / f"{date_str}.json"
            entries = []
            if log_file.exists():
                try:
                    with lock:
                        with open(log_file, "r", encoding="utf-8") as f:
                            for line in f:
                                line = line.strip()
                                if line:
                                    try:
                                        entries.append(json.loads(line))
                                    except Exception:
                                        pass
                except Exception as e:
                    print(f"[API Logs] Error reading log file: {e}", flush=True)
            self.send_json({"logs": entries})
        elif effective_path == "/api/exit_slots":
            cfg = get_exit_slot_config()
            state = read_json(SLOTS_FILE, {"slots": []})
            self.send_json({
                "config": cfg,
                "max_slots": min(MAX_EXIT_SLOTS, _capacity_limits().regular_exit_slots_max),
                "proxy_host": "127.0.0.1",
                "port_base": SLOT_PORT_BASE,
                "country_map": get_slot_country_map(),
                "isp_map": get_slot_isp_map(),
                "pin_map": get_slot_pin_map(),
                "slots": state.get("slots", []),
                "updated_at": state.get("updated_at", 0),
            })
        elif effective_path == "/api/exit_slots/3xui":
            self.send_json(build_3xui_outbounds())
        else:
            self.send_json({"error": "not found"}, HTTPStatus.NOT_FOUND)

    def do_POST(self) -> None:
        effective_path = self.validate_path()
        if effective_path == "": return

        if effective_path == "/api/login":
            try:
                payload = self.read_json_body()
                input_pwd = str(payload.get("password") or "")
                input_uname = str(payload.get("username") or "")

                ui_cfg = load_ui_config()
                expected_pwd = ui_cfg.get("password", "")
                expected_uname = ui_cfg.get("username", "admin")

                if expected_pwd and input_pwd == expected_pwd and input_uname == expected_uname:
                    token = uuid.uuid4().hex
                    with lock:
                        active_sessions[token] = time.time() + 30 * 24 * 3600
                    body = json.dumps({"ok": True}).encode("utf-8")
                    self.send_response(HTTPStatus.OK)
                    self.send_header("Content-Type", "application/json; charset=utf-8")
                    self.send_header("Content-Length", str(len(body)))
                    self.send_header("Cache-Control", "no-store")
                    secret_path = self.get_secret_path()
                    cookie_path = f"/{secret_path}/" if secret_path else "/"
                    self.send_header("Set-Cookie", f"session={token}; Path={cookie_path}; HttpOnly; SameSite=Lax; Max-Age=2592000")
                    self.end_headers()
                    self.wfile.write(body)
                else:
                    self.send_json({"ok": False, "error": "用户名或密码不正确，请重新输入"}, HTTPStatus.FORBIDDEN)
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        if effective_path == "/api/logout":
            try:
                cookie_header = self.headers.get("Cookie", "")
                cookies = {}
                if cookie_header:
                    for item in cookie_header.split(";"):
                        item = item.strip()
                        if "=" in item:
                            k, v = item.split("=", 1)
                            cookies[k.strip()] = v.strip()
                session_token = cookies.get("session")
                if session_token:
                    with lock:
                        active_sessions.pop(session_token, None)
                secret_path = self.get_secret_path()
                cookie_path = f"/{secret_path}/" if secret_path else "/"
                body = json.dumps({"ok": True}).encode("utf-8")
                self.send_response(HTTPStatus.OK)
                self.send_header("Content-Type", "application/json; charset=utf-8")
                self.send_header("Content-Length", str(len(body)))
                self.send_header("Cache-Control", "no-store")
                self.send_header("Set-Cookie", f"session=; Path={cookie_path}; HttpOnly; SameSite=Lax; Max-Age=0; Expires=Thu, 01 Jan 1970 00:00:00 GMT")
                self.end_headers()
                self.wfile.write(body)
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        if not self.is_authorized():
            self.send_json({"error": "Unauthorized"}, HTTPStatus.UNAUTHORIZED)
            return

        if effective_path == "/api/update_credentials":
            try:
                payload = self.read_json_body()
                new_username = str(payload.get("username") or "").strip()
                new_password = str(payload.get("password") or "").strip()
                new_port = payload.get("port")
                new_suffix = str(payload.get("secret_path") or "").strip()

                ui_cfg = load_ui_config()
                if not new_username or (not new_password and not ui_cfg.get("password")):
                    self.send_json({"ok": False, "error": "用户名不能为空；首次设置时密码不能为空"}, HTTPStatus.BAD_REQUEST)
                    return

                try:
                    new_port_int = int(new_port)
                    if not (1 <= new_port_int <= 65535):
                        raise ValueError()
                except (TypeError, ValueError):
                    self.send_json({"ok": False, "error": "网页管理端口范围必须是 1 至 65535"}, HTTPStatus.BAD_REQUEST)
                    return

                if not new_suffix or not re.match(r"^[A-Za-z0-9]+$", new_suffix):
                    self.send_json({"ok": False, "error": "安全后缀仅能由英文字母和数字组成"}, HTTPStatus.BAD_REQUEST)
                    return

                expected_username = ui_cfg.get("username", "")
                expected_password = ui_cfg.get("password", "")
                expected_port = ui_cfg.get("port", 8787)
                expected_suffix = ui_cfg.get("secret_path", "EJsW2EeBo9lY")

                ui_cfg["username"] = new_username
                if new_password:
                    ui_cfg["password"] = new_password
                ui_cfg["port"] = new_port_int
                ui_cfg["secret_path"] = new_suffix

                auth_file = DATA_DIR / "ui_auth.json"
                reauth_required = new_username != expected_username or (new_password and new_password != expected_password)
                with lock:
                    DATA_DIR.mkdir(exist_ok=True, parents=True)
                    auth_file.write_text(json.dumps(ui_cfg, ensure_ascii=False, indent=2), encoding="utf-8")
                    if reauth_required:
                        active_sessions.clear()

                restart_needed = (new_port_int != expected_port or new_suffix != expected_suffix)
                if restart_needed:
                    self.send_json({"ok": True, "restart_needed": True, "reauth_required": reauth_required, "message": "配置更新成功，网页管理端口或路径已变更，将在 2 秒内重启..."})

                    def restart_server():
                        time.sleep(2)
                        print("[系统] 管理后台安全配置更新，进程即将退出以触发自动重启...", flush=True)
                        os._exit(0)

                    threading.Thread(target=restart_server, daemon=True).start()
                else:
                    self.send_json({"ok": True, "restart_needed": False, "reauth_required": reauth_required, "message": "账号密码配置更新成功，已即时生效！"})
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        elif effective_path == "/api/update_settings":
            try:
                payload = self.read_json_body()

                new_proxy_port = payload.get("proxy_port")
                routing_mode = str(payload.get("routing_mode") or "auto").strip()
                force_country = str(payload.get("force_country") or "").strip()
                routing_ip_type = str(payload.get("routing_ip_type") or "all").strip()
                routing_isp = str(payload.get("routing_isp") or "").strip()

                try:
                    new_proxy_port_int = int(new_proxy_port)
                    if not (1024 <= new_proxy_port_int <= 65535):
                        raise ValueError()
                except (TypeError, ValueError):
                    self.send_json({"ok": False, "error": "代理出站端口范围必须是 1024 至 65535"}, HTTPStatus.BAD_REQUEST)
                    return

                if routing_mode not in ("auto", "fixed_ip", "fixed_region", "favorites"):
                    self.send_json({"ok": False, "error": "无效的路由配置模式"}, HTTPStatus.BAD_REQUEST)
                    return
                if routing_ip_type not in ("all", "residential", "hosting"):
                    self.send_json({"ok": False, "error": "无效的IP出站类型过滤"}, HTTPStatus.BAD_REQUEST)
                    return

                ui_cfg = load_ui_config()
                expected_proxy_port = ui_cfg.get("proxy_port", 7928)

                if new_proxy_port_int == ui_cfg.get("port", 8787):
                    self.send_json({"ok": False, "error": "代理出站端口不能与网页管理端口相同"}, HTTPStatus.BAD_REQUEST)
                    return

                ui_cfg["proxy_port"] = new_proxy_port_int
                ui_cfg["routing_mode"] = routing_mode
                ui_cfg["force_country"] = force_country
                ui_cfg["routing_ip_type"] = routing_ip_type
                ui_cfg["routing_isp"] = routing_isp

                auth_file = DATA_DIR / "ui_auth.json"
                with lock:
                    DATA_DIR.mkdir(exist_ok=True, parents=True)
                    auth_file.write_text(json.dumps(ui_cfg, ensure_ascii=False, indent=2), encoding="utf-8")

                restart_needed = (new_proxy_port_int != expected_proxy_port)
                if restart_needed:
                    self.send_json({"ok": True, "restart_needed": True, "message": "配置更新成功，代理出站端口变更，将在 2 秒内重启..."})

                    def restart_server():
                        time.sleep(2)
                        print("[系统] 代理出站端口变更，进程即将退出以触发自动重启...", flush=True)
                        os._exit(0)

                    threading.Thread(target=restart_server, daemon=True).start()
                else:
                    self.send_json({"ok": True, "restart_needed": False, "message": "配置更新成功，已即时生效！"})
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        elif effective_path == "/api/update_routing":
            try:
                payload = self.read_json_body()
                routing_mode = str(payload.get("routing_mode") or "auto").strip()
                force_country = str(payload.get("force_country") or "").strip()
                routing_ip_type = str(payload.get("routing_ip_type") or "all").strip()
                routing_isp = str(payload.get("routing_isp") or "").strip()
                fav_fail_fallback = bool(payload.get("fav_fail_fallback", True))

                if routing_mode not in ("auto", "fixed_ip", "fixed_region", "favorites"):
                    self.send_json({"ok": False, "error": "无效的路由配置模式"}, HTTPStatus.BAD_REQUEST)
                    return
                if routing_ip_type not in ("all", "residential", "hosting"):
                    self.send_json({"ok": False, "error": "无效的IP出站类型过滤"}, HTTPStatus.BAD_REQUEST)
                    return

                ui_cfg = load_ui_config()
                ui_cfg["routing_mode"] = routing_mode
                ui_cfg["force_country"] = force_country
                ui_cfg["routing_ip_type"] = routing_ip_type
                ui_cfg["routing_isp"] = routing_isp
                ui_cfg["fav_fail_fallback"] = fav_fail_fallback
                ui_cfg.pop("enable_force_country", None)

                auth_file = DATA_DIR / "ui_auth.json"
                with lock:
                    DATA_DIR.mkdir(exist_ok=True, parents=True)
                    auth_file.write_text(json.dumps(ui_cfg, ensure_ascii=False, indent=2), encoding="utf-8")

                self.send_json({"ok": True, "message": "出站路由配置更新成功，已即时生效！"})
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        elif effective_path == "/api/toggle_favorite":
            try:
                payload = self.read_json_body()
                node_id = str(payload.get("id") or "").strip()

                ui_cfg = load_ui_config()
                fav_ids = ui_cfg.get("favorite_node_ids", [])
                if not isinstance(fav_ids, list):
                    fav_ids = []

                if node_id in fav_ids:
                    fav_ids.remove(node_id)
                else:
                    fav_ids.append(node_id)

                ui_cfg["favorite_node_ids"] = fav_ids
                auth_file = DATA_DIR / "ui_auth.json"
                with lock:
                    DATA_DIR.mkdir(exist_ok=True, parents=True)
                    auth_file.write_text(json.dumps(ui_cfg, ensure_ascii=False, indent=2), encoding="utf-8")

                self.send_json({"ok": True, "favorite_node_ids": fav_ids})
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        elif effective_path == "/api/update_exit_slots":
            try:
                payload = self.read_json_body()
                count = payload.get("count")
                country = payload.get("country")
                isp = payload.get("isp")
                residential_only = payload.get("residential_only")
                if count is not None and not str(count).strip().lstrip("-").isdigit():
                    self.send_json({"ok": False, "error": "槽位数量必须为整数"}, HTTPStatus.BAD_REQUEST)
                    return
                new_cfg = set_exit_slot_config(
                    count=int(count) if count is not None else None,
                    country=country,
                    residential_only=residential_only,
                    isp=isp,
                )
                if new_cfg.get("ok") is False:
                    self.send_json(new_cfg, HTTPStatus.CONFLICT)
                    return
                # 立即触发一次供给，避免等待下个周期
                threading.Thread(target=supervise_exit_slots_once, daemon=True).start()
                self.send_json({"ok": True, "config": new_cfg, "message": "多出口配置已更新，正在后台调整槽位..."})
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        elif effective_path == "/api/set_slot_country":
            try:
                payload = self.read_json_body()
                slot = payload.get("slot")
                if slot is None or not str(slot).strip().lstrip("-").isdigit():
                    self.send_json({"ok": False, "error": "缺少有效的槽位号"}, HTTPStatus.BAD_REQUEST)
                    return
                country_map = set_slot_country(int(slot), payload.get("country"))
                # 该槽位地区变了，重摇一次让它落到新地区
                threading.Thread(target=switch_slot_node, args=(int(slot),), daemon=True).start()
                self.send_json({"ok": True, "country_map": country_map, "message": "该槽位地区已更新，正在切换节点..."})
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        elif effective_path == "/api/set_slot_isp":
            try:
                payload = self.read_json_body()
                slot = payload.get("slot")
                if slot is None or not str(slot).strip().lstrip("-").isdigit():
                    self.send_json({"ok": False, "error": "缺少有效的槽位号"}, HTTPStatus.BAD_REQUEST)
                    return
                isp_map = set_slot_isp(int(slot), payload.get("isp"))
                threading.Thread(target=switch_slot_node, args=(int(slot),), daemon=True).start()
                self.send_json({"ok": True, "isp_map": isp_map, "message": "该槽位运营商已更新，正在切换节点..."})
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        elif effective_path == "/api/switch_exit_slot":
            try:
                payload = self.read_json_body()
                slot = payload.get("slot")
                if slot is None or not str(slot).strip().lstrip("-").isdigit():
                    self.send_json({"ok": False, "error": "缺少有效的槽位号"}, HTTPStatus.BAD_REQUEST)
                    return
                result = switch_slot_node(int(slot))
                status = HTTPStatus.OK if result.get("ok") else HTTPStatus.CONFLICT
                self.send_json(result, status)
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        elif effective_path == "/api/assign_slot_node":
            try:
                payload = self.read_json_body()
                slot = payload.get("slot")
                node_id = str(payload.get("node_id") or "").strip()
                if slot is None or not str(slot).strip().lstrip("-").isdigit() or not node_id:
                    self.send_json({"ok": False, "error": "缺少槽位号或节点 ID"}, HTTPStatus.BAD_REQUEST)
                    return
                result = assign_node_to_slot(int(slot), node_id)
                self.send_json(result, HTTPStatus.OK if result.get("ok") else HTTPStatus.CONFLICT)
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        elif effective_path == "/api/add_slot_with_node":
            try:
                payload = self.read_json_body()
                node_id = str(payload.get("node_id") or "").strip()
                if not node_id:
                    self.send_json({"ok": False, "error": "缺少节点 ID"}, HTTPStatus.BAD_REQUEST)
                    return
                result = add_slot_with_node(node_id)
                self.send_json(result, HTTPStatus.OK if result.get("ok") else HTTPStatus.CONFLICT)
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        elif effective_path in ("/api/stop_slot", "/api/start_slot", "/api/delete_slot"):
            try:
                payload = self.read_json_body()
                slot = payload.get("slot")
                if slot is None or not str(slot).strip().lstrip("-").isdigit():
                    self.send_json({"ok": False, "error": "缺少有效的槽位号"}, HTTPStatus.BAD_REQUEST)
                    return
                slot = int(slot)
                if effective_path == "/api/stop_slot":
                    result = stop_slot(slot)
                elif effective_path == "/api/start_slot":
                    result = start_slot(slot)
                else:
                    result = delete_slot(slot)
                self.send_json(result, HTTPStatus.OK if result.get("ok") else HTTPStatus.CONFLICT)
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        elif effective_path == "/api/add_slot":
            try:
                result = add_one_slot()
                self.send_json(result, HTTPStatus.OK if result.get("ok") else HTTPStatus.CONFLICT)
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
            return

        if effective_path == "/api/check":
            try:
                self.send_json({"ok": True, "message": maintain_valid_nodes(force=True)})
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
        elif effective_path == "/api/refresh_nodes":
            try:
                started = schedule_valid_pool_replenishment(
                    "用户手动更新全部节点",
                    revalidate_existing=True,
                )
                if not started:
                    self.send_json({"ok": True, "message": "节点维护任务正在运行，请稍后再试", "running": True})
                else:
                    self.send_json({"ok": True, "message": "已在后台启动节点更新流程", "running": False})
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
        elif effective_path == "/api/country_refresh":
            try:
                payload = self.read_json_body()
                country = str(payload.get("country") or "").strip().upper()
                if not re.fullmatch(r"[A-Z]{2}", country):
                    self.send_json(
                        {"ok": False, "error": "请选择有效的补充国家", "error_code": "invalid_country"},
                        HTTPStatus.BAD_REQUEST,
                    )
                    return
                result = start_country_refresh(country)
                if result.get("state") == "failed":
                    error_code = str(result.get("errorCode") or "refresh_failed")
                    message = (
                        "节点维护任务正在运行，请稍后再试"
                        if error_code == "maintenance_busy"
                        else "启动国家节点补充失败"
                    )
                    status = (
                        HTTPStatus.CONFLICT
                        if error_code == "maintenance_busy"
                        else HTTPStatus.INTERNAL_SERVER_ERROR
                    )
                    self.send_json(
                        {"ok": False, "error": message, "error_code": error_code},
                        status,
                    )
                    return
                self.send_json({"ok": True, "refresh": result}, HTTPStatus.ACCEPTED)
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
        elif effective_path == "/api/test_nodes":
            try:
                payload = self.read_json_body(max_bytes=262144)
                node_ids = payload.get("ids", [])
                tested_nodes = test_multiple_nodes(node_ids)
                removed = [
                    item.get("id")
                    for item in tested_nodes
                    if item.get("probe_status") != "available"
                ]
                replenishment_started = bool(removed) and schedule_valid_pool_replenishment(
                    "批量复测发现失效节点"
                )
                self.send_json(
                    {
                        "ok": True,
                        "nodes": [
                            item for item in tested_nodes
                            if item.get("probe_status") == "available"
                        ],
                        "removed_node_ids": removed,
                        "replenishment_started": replenishment_started,
                    }
                )
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
        elif effective_path == "/api/disconnect":
            try:
                result = disconnect_main_connection()
                self.send_json(result)
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
        elif effective_path == "/api/connect":
            node_id = ""
            try:
                payload = self.read_json_body()
                node_id = str(payload.get("id") or "")
                self.send_json({"ok": True, "message": connect_node(node_id)})
            except Exception as exc:
                if node_id and not any(
                    str(item.get("id") or "") == node_id for item in read_nodes()
                ):
                    schedule_valid_pool_replenishment("手动连接发现失效节点")
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
        elif effective_path == "/api/test_node":
            try:
                payload = self.read_json_body()
                node_id = str(payload.get("id") or "")
                updated_node = test_node_by_id(node_id)
                removed = updated_node.get("probe_status") != "available"
                replenishment_started = removed and schedule_valid_pool_replenishment(
                    "单节点复测发现失效节点"
                )
                safe_node = dict(updated_node) if not removed else None
                if safe_node:
                    safe_node.pop("config_text", None)
                self.send_json(
                    {
                        "ok": True,
                        "node": safe_node,
                        "removed": removed,
                        "replenishment_started": replenishment_started,
                    }
                )
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
        elif effective_path == "/api/test_proxy":
            try:
                self.read_request_body()
                result = check_proxy_health()
                if result["ok"]:
                    set_state(
                        proxy_ok=True,
                        proxy_ip=result["ip"],
                        proxy_latency_ms=result["latency_ms"],
                        proxy_error=""
                    )
                else:
                    set_state(
                        proxy_ok=False,
                        proxy_ip="-",
                        proxy_latency_ms=0,
                        proxy_error=result.get("error", "未知错误")
                    )
                self.send_json(result)
            except Exception as exc:
                self.send_json({"ok": False, "error": str(exc)}, HTTPStatus.INTERNAL_SERVER_ERROR)
        else:
            self.send_json({"error": "not found"}, HTTPStatus.NOT_FOUND)

MAX_VPNGATE_LOG_BYTES = bounded_int(
    os.environ.get("VPNGATE_LOG_MAX_BYTES"),
    5 * 1024 * 1024,
    64 * 1024,
    256 * 1024 * 1024,
)


class Tee:
    def __init__(self, file_path: str, max_bytes: int = MAX_VPNGATE_LOG_BYTES):
        self.file_path = Path(file_path)
        self.file_path.parent.mkdir(exist_ok=True, parents=True)
        self.max_bytes = max(64 * 1024, int(max_bytes or MAX_VPNGATE_LOG_BYTES))
        self._lock = threading.Lock()
        self.stdout = sys.stdout
        self.file = open(self.file_path, "a", encoding="utf-8")
        try:
            self._written = self.file_path.stat().st_size
        except OSError:
            self._written = 0
        self._maybe_rotate_locked()

    def _maybe_rotate_locked(self) -> None:
        if self._written < self.max_bytes:
            return
        try:
            self.file.flush()
            self.file.close()
        except OSError:
            pass
        rotated = self.file_path.with_name(self.file_path.name + ".1")
        try:
            if self.file_path.exists():
                os.replace(self.file_path, rotated)
        except OSError:
            pass
        self.file = open(self.file_path, "a", encoding="utf-8")
        self._written = 0

    def write(self, data: str) -> None:
        encoded_len = len(data.encode("utf-8", errors="replace"))
        with self._lock:
            self.stdout.write(data)
            self.file.write(data)
            self.file.flush()
            self._written += encoded_len
            if self._written >= self.max_bytes:
                self._maybe_rotate_locked()

    def flush(self) -> None:
        with self._lock:
            self.stdout.flush()
            self.file.flush()

    def isatty(self) -> bool:
        return self.stdout.isatty()

    def __getattr__(self, attr: str) -> Any:
        return getattr(self.stdout, attr)

def start_control_plane() -> control_api.ControlHTTPServer:
    address = os.environ.get("AIMILI_CONTROL_ADDRESS", "127.0.0.1:8790")
    token_file = Path(
        os.environ.get("AIMILI_CONTROL_TOKEN_FILE", "/etc/aimilivpn/control.token")
    )
    server = control_api.start_control_server(sys.modules[__name__], address, token_file)
    print(f"Control API: http://{address}/control/v1/", flush=True)
    return server


def main() -> None:
    ensure_dirs()
    interrupted_repairs = egress_repair_store.recover_interrupted()
    slot_reconnect_hints.clear()
    slot_reconnect_hints.update(load_slot_reconnect_hints())
    kill_existing_openvpn_processes()
    kill_slot_openvpn_processes()
    cleanup_orphaned_test_policy_routes()

    log_file = DATA_DIR / "vpngate.log"
    tee = Tee(str(log_file))
    sys.stdout = tee
    sys.stderr = tee

    if interrupted_repairs:
        print(
            f"[自动修复] {len(interrupted_repairs)} 个中断任务已转为等待人工处理",
            flush=True,
        )

    removed_nodes = prune_stored_unavailable_nodes()
    if removed_nodes:
        print(f"[节点池] 启动时已移除 {removed_nodes} 个失效或未验证节点", flush=True)

    write_json(
        STATE_FILE,
        {
            "api_url": API_URL,
            "target_valid_nodes": TARGET_VALID_NODES,
            "fetch_interval_seconds": FETCH_INTERVAL_SECONDS,
            "check_interval_seconds": CHECK_INTERVAL_SECONDS,
            "local_proxy": f"http://{'[' + LOCAL_PROXY_HOST + ']' if ':' in LOCAL_PROXY_HOST else LOCAL_PROXY_HOST}:{LOCAL_PROXY_PORT}",
            "active_openvpn_node_id": "",
            "last_fetch_status": "starting",
            "last_check_message": "服务已启动，正在初始化网络并获取候选 VPN 节点...",
            "is_connecting": True,
            "active_node_latency": "正在准备",
            "blacklisted_nodes": 0,
        },
    )
    threading.Thread(target=proxy_server.start_proxy_server, args=(LOCAL_PROXY_HOST, LOCAL_PROXY_PORT, current_main_device, None, main_proxy_registry), daemon=True).start()

    # Wait for the gateway to officially start
    print("[网关] 正在启动代理网关...", flush=True)
    gateway_ready = False
    is_ipv6 = ":" in LOCAL_PROXY_HOST
    af = socket.AF_INET6 if is_ipv6 else socket.AF_INET
    for _ in range(30):
        s = None
        try:
            s = socket.socket(af, socket.SOCK_STREAM)
            s.settimeout(0.5)
            connect_host = LOCAL_PROXY_HOST
            if connect_host in ("::", "0.0.0.0", ""):
                connect_host = "::1" if is_ipv6 else "127.0.0.1"
            try:
                s.connect((connect_host, LOCAL_PROXY_PORT))
                gateway_ready = True
                break
            except Exception:
                if connect_host == "::1":
                    try:
                        s.close()
                        s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                        s.settimeout(0.5)
                        s.connect(("127.0.0.1", LOCAL_PROXY_PORT))
                        gateway_ready = True
                        break
                    except Exception:
                        pass
                raise
        except Exception:
            time.sleep(0.5)
        finally:
            if s is not None:
                try:
                    s.close()
                except Exception:
                    pass

    if gateway_ready:
        print("[网关] 代理网关已成功启动监听，启动同步与检测脚本...", flush=True)
    else:
        print("[警告] 代理网关启动超时，继续执行脚本...", flush=True)

    # 主事务恢复和旧健康主连接复用必须先于其他会改变节点/槽位的后台任务启动。
    bootstrap_main_connection()
    threading.Thread(target=main_assignment_recovery_loop, daemon=True).start()
    threading.Thread(target=collector_loop, daemon=True).start()
    threading.Thread(target=background_proxy_checker, daemon=True).start()
    threading.Thread(target=active_node_pinger, daemon=True).start()
    threading.Thread(target=exit_slots_loop, daemon=True).start()
    threading.Thread(target=slot_egress_checker_loop, daemon=True).start()
    threading.Thread(target=dedicated_standby_loop, daemon=True).start()

    start_control_plane()

    ui_cfg = load_ui_config()
    ui_host = ui_cfg.get("host", UI_HOST)
    ui_port = bounded_int(ui_cfg.get("port"), UI_PORT, 1, 65535)

    print(f"UI: http://{ui_host}:{ui_port}/", flush=True)
    print(f"Proxy: http://{LOCAL_PROXY_HOST}:{LOCAL_PROXY_PORT}", flush=True)
    DualStackHTTPServer((ui_host, ui_port), Handler).serve_forever()

if __name__ == "__main__":
    main()
