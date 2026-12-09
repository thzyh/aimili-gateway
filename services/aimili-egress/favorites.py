"""收藏节点持久化存储与多级指纹匹配（线程安全、原子写入、有界容量）。"""

from __future__ import annotations

import hashlib
import json
import os
import re
import threading
import time
from pathlib import Path
from typing import Any, Callable


MAX_FAVORITES = 100
MAX_NOTE_LENGTH = 120
_CONTROL_CHARS = re.compile(r"[\x00-\x1f\x7f]+")


def sanitize_note(value: Any) -> str:
    text = _CONTROL_CHARS.sub(" ", str(value or "")).strip()
    if len(text) > MAX_NOTE_LENGTH:
        text = text[:MAX_NOTE_LENGTH].rstrip()
    return text


def _clean_str(value: Any, limit: int = 128) -> str:
    return _CONTROL_CHARS.sub("", str(value or "")).strip()[:limit]


def _make_favorite_id(node_id: str, ip: str, exit_ip: str) -> str:
    seed = f"{node_id}|{ip}|{exit_ip}".encode("utf-8")
    return "fav_" + hashlib.sha256(seed).hexdigest()[:12]


class FavoriteStore:
    """线程安全的收藏节点存储，支持 node_id / ip / exit_ip 多级匹配。"""

    def __init__(self, path: Path, *, now: Callable[[], float] = time.time) -> None:
        self.path = Path(path)
        self._now = now
        self._lock = threading.RLock()
        self._items: list[dict[str, Any]] = []
        self._by_id: dict[str, dict[str, Any]] = {}
        self._by_node_id: dict[str, dict[str, Any]] = {}
        self._by_ip: dict[str, dict[str, Any]] = {}
        self._by_exit_ip: dict[str, dict[str, Any]] = {}
        self._load()

    def _rebuild_indexes(self) -> None:
        self._by_id = {}
        self._by_node_id = {}
        self._by_ip = {}
        self._by_exit_ip = {}
        for item in self._items:
            fid = str(item.get("id") or "").strip()
            if fid:
                self._by_id[fid] = item
            nid = str(item.get("node_id") or "").strip()
            if nid:
                self._by_node_id[nid] = item
            ip = str(item.get("ip") or "").strip()
            if ip and ip not in self._by_ip:
                self._by_ip[ip] = item
            exit_ip = str(item.get("exit_ip") or "").strip()
            if exit_ip and exit_ip not in self._by_exit_ip:
                self._by_exit_ip[exit_ip] = item

    def _load(self) -> None:
        with self._lock:
            self._items = []
            try:
                if self.path.exists():
                    raw = json.loads(self.path.read_text(encoding="utf-8"))
                    entries = raw.get("items") if isinstance(raw, dict) else raw
                    if isinstance(entries, list):
                        for entry in entries[:MAX_FAVORITES]:
                            if not isinstance(entry, dict):
                                continue
                            fid = _clean_str(entry.get("id"), 40)
                            nid = _clean_str(entry.get("node_id"), 256)
                            ip = _clean_str(entry.get("ip"), 64)
                            exit_ip = _clean_str(entry.get("exit_ip"), 64)
                            if not (nid or ip or exit_ip):
                                continue
                            if not fid:
                                fid = _make_favorite_id(nid, ip, exit_ip)
                            self._items.append({
                                "id": fid,
                                "node_id": nid,
                                "ip": ip,
                                "exit_ip": exit_ip,
                                "country_short": _clean_str(entry.get("country_short"), 8).upper(),
                                "country": _clean_str(entry.get("country"), 64),
                                "proxy_type": _clean_str(entry.get("proxy_type"), 24).lower(),
                                "ip_quality": _clean_str(entry.get("ip_quality"), 24).lower(),
                                "owner": _clean_str(entry.get("owner"), 128),
                                "note": sanitize_note(entry.get("note")),
                                "created_at": float(entry.get("created_at") or 0),
                                "updated_at": float(entry.get("updated_at") or 0),
                                "last_seen_at": float(entry.get("last_seen_at") or 0),
                            })
            except Exception:
                self._items = []
            self._rebuild_indexes()

    def _save(self) -> None:
        self.path.parent.mkdir(parents=True, exist_ok=True)
        payload = {"version": 1, "items": self._items}
        tmp = self.path.with_name(f".{self.path.name}.{os.getpid()}.tmp")
        try:
            with open(tmp, "w", encoding="utf-8") as stream:
                json.dump(payload, stream, ensure_ascii=False, indent=2)
                stream.flush()
                os.fsync(stream.fileno())
            os.replace(tmp, self.path)
        finally:
            try:
                if tmp.exists():
                    tmp.unlink()
            except OSError:
                pass

    def count(self) -> int:
        with self._lock:
            return len(self._items)

    def list_items(self) -> list[dict[str, Any]]:
        with self._lock:
            return [dict(item) for item in self._items]

    def get(self, fav_id: str) -> dict[str, Any] | None:
        with self._lock:
            found = self._by_id.get(str(fav_id or "").strip())
            return dict(found) if found else None

    def match_node(self, node: dict[str, Any] | None) -> dict[str, Any] | None:
        """按 node_id -> ip/remote_host/candidate_ip -> exit_ip 三级指纹 O(1) 匹配收藏。"""
        if not isinstance(node, dict):
            return None
        with self._lock:
            if not self._items:
                return None
            nid = str(node.get("id") or node.get("node_id") or node.get("candidate_id") or "").strip()
            if nid and nid in self._by_node_id:
                return dict(self._by_node_id[nid])
            for key in ("ip", "remote_host", "candidate_ip"):
                ip = str(node.get(key) or "").strip()
                if ip and ip in self._by_ip:
                    return dict(self._by_ip[ip])
            exit_ip = str(node.get("exit_ip") or "").strip()
            if exit_ip:
                if exit_ip in self._by_exit_ip:
                    return dict(self._by_exit_ip[exit_ip])
                if exit_ip in self._by_ip:
                    return dict(self._by_ip[exit_ip])
            return None

    def is_favorite(self, node: dict[str, Any] | None) -> bool:
        return self.match_node(node) is not None

    def upsert(
        self,
        *,
        node_id: str = "",
        ip: str = "",
        exit_ip: str = "",
        country_short: str = "",
        country: str = "",
        proxy_type: str = "",
        ip_quality: str = "",
        owner: str = "",
        note: str | None = None,
    ) -> dict[str, Any]:
        nid = _clean_str(node_id, 256)
        clean_ip = _clean_str(ip, 64)
        clean_exit = _clean_str(exit_ip, 64)
        if not (nid or clean_ip or clean_exit):
            raise ValueError("invalid_request")
        now = float(self._now())
        with self._lock:
            existing = None
            if nid and nid in self._by_node_id:
                existing = self._by_node_id[nid]
            elif clean_ip and clean_ip in self._by_ip:
                existing = self._by_ip[clean_ip]
            elif clean_exit and clean_exit in self._by_exit_ip:
                existing = self._by_exit_ip[clean_exit]

            if existing is not None:
                if nid:
                    existing["node_id"] = nid
                if clean_ip:
                    existing["ip"] = clean_ip
                if clean_exit:
                    existing["exit_ip"] = clean_exit
                if country_short:
                    existing["country_short"] = _clean_str(country_short, 8).upper()
                if country:
                    existing["country"] = _clean_str(country, 64)
                if proxy_type:
                    existing["proxy_type"] = _clean_str(proxy_type, 24).lower()
                if ip_quality:
                    existing["ip_quality"] = _clean_str(ip_quality, 24).lower()
                if owner:
                    existing["owner"] = _clean_str(owner, 128)
                if note is not None:
                    existing["note"] = sanitize_note(note)
                existing["updated_at"] = now
                existing["last_seen_at"] = max(float(existing.get("last_seen_at") or 0), now)
                self._rebuild_indexes()
                self._save()
                return dict(existing)

            if len(self._items) >= MAX_FAVORITES:
                raise OverflowError("favorites_limit_exceeded")

            fid = _make_favorite_id(nid, clean_ip, clean_exit)
            if fid in self._by_id:
                fid = _make_favorite_id(f"{nid}:{now}", clean_ip, clean_exit)
            record = {
                "id": fid,
                "node_id": nid,
                "ip": clean_ip,
                "exit_ip": clean_exit,
                "country_short": _clean_str(country_short, 8).upper(),
                "country": _clean_str(country, 64),
                "proxy_type": _clean_str(proxy_type, 24).lower(),
                "ip_quality": _clean_str(ip_quality, 24).lower(),
                "owner": _clean_str(owner, 128),
                "note": sanitize_note(note) if note is not None else "",
                "created_at": now,
                "updated_at": now,
                "last_seen_at": now,
            }
            self._items.insert(0, record)
            self._rebuild_indexes()
            self._save()
            return dict(record)

    def update_note(self, fav_id: str, note: str) -> dict[str, Any] | None:
        fid = str(fav_id or "").strip()
        with self._lock:
            existing = self._by_id.get(fid)
            if existing is None:
                return None
            existing["note"] = sanitize_note(note)
            existing["updated_at"] = float(self._now())
            self._save()
            return dict(existing)

    def delete(self, fav_id: str) -> bool:
        fid = str(fav_id or "").strip()
        with self._lock:
            before = len(self._items)
            self._items = [item for item in self._items if item.get("id") != fid]
            if len(self._items) == before:
                return False
            self._rebuild_indexes()
            self._save()
            return True

    def touch_seen_nodes(self, nodes: list[dict[str, Any]]) -> bool:
        """刷新发现已收藏节点在线时更新其最近在线时间（每节点至少间隔 5 分钟才落盘，避免写放大）。"""
        if not nodes:
            return False
        now = float(self._now())
        dirty = False
        with self._lock:
            if not self._items:
                return False
            for node in nodes:
                if not isinstance(node, dict) or node.get("probe_status") != "available":
                    continue
                nid = str(node.get("id") or "").strip()
                ip = str(node.get("ip") or node.get("remote_host") or "").strip()
                exit_ip = str(node.get("exit_ip") or "").strip()
                target = (
                    self._by_node_id.get(nid)
                    or (self._by_ip.get(ip) if ip else None)
                    or (self._by_exit_ip.get(exit_ip) if exit_ip else None)
                )
                if target is None:
                    continue
                if now - float(target.get("last_seen_at") or 0) >= 300.0:
                    target["last_seen_at"] = now
                    if nid and not target.get("node_id"):
                        target["node_id"] = nid
                    if exit_ip:
                        target["exit_ip"] = exit_ip
                    dirty = True
            if dirty:
                self._rebuild_indexes()
                self._save()
        return dirty
