"""AimiliVPN 有效节点池的纯数据处理函数。"""

from __future__ import annotations

from typing import Any


Node = dict[str, Any]


def _node_id(node: Node) -> str:
    return str(node.get("id") or "").strip()


def is_residential_node(node: Node) -> bool:
    """判断节点（含拨号前预判入口 IP 类型）是否属于住宅/移动类型。"""
    kind = str(node.get("ip_type") or node.get("entry_ip_type") or "").strip().lower()
    return kind in ("residential", "mobile")


def ip_type_probe_rank(node: Node) -> int:
    """探测优先级：0=住宅/移动，1=未分类/未知，2=机房/代理。"""
    kind = str(node.get("ip_type") or node.get("entry_ip_type") or "").strip().lower()
    if kind in ("residential", "mobile"):
        return 0
    if kind in ("hosting", "datacenter", "proxy"):
        return 2
    return 1


def _proto_rank(node: Node) -> int:
    proto = str(node.get("proto") or "").strip().lower()
    if proto == "udp":
        return 0
    if proto == "tcp":
        return 1
    node_id = _node_id(node).lower()
    if node_id.endswith("_udp"):
        return 0
    if node_id.endswith("_tcp"):
        return 1
    return 1


def _positive_latency(node: Node) -> float:
    for field in ("egress_latency_ms", "latency_ms", "ping"):
        try:
            value = float(node.get(field) or 0)
        except (TypeError, ValueError):
            value = 0.0
        if value > 0:
            return value
    return 999999.0


def pool_quality_key(item: Node) -> tuple[int, int, float, float, float, str]:
    """统一保池质量排序：住宅优先 -> UDP 优先 -> 质量分降序 -> 有效延迟升序 -> 官方分降序。"""
    kind_rank = 0 if is_residential_node(item) else 1
    try:
        quality_score = -float(item.get("quality_score") or 0)
    except (TypeError, ValueError):
        quality_score = 0.0
    try:
        score = -float(item.get("score") or 0)
    except (TypeError, ValueError):
        score = 0.0
    return (
        kind_rank,
        _proto_rank(item),
        quality_score,
        _positive_latency(item),
        score,
        _node_id(item),
    )


def filter_country_rows(rows: list[Node], country: str) -> list[Node]:
    """从原始 VPNGate 行中稳定筛出指定国家。"""
    wanted = str(country or "").strip().upper()
    return [
        row
        for row in rows
        if str(row.get("CountryShort") or "").strip().upper() == wanted
    ]


def protected_node_ids(active_node_id: str, slot_node_ids: list[str]) -> set[str]:
    """返回目录刷新时不能删除的主连接和受管槽位节点 ID。"""
    result = {
        str(node_id or "").strip()
        for node_id in [active_node_id, *slot_node_ids]
    }
    result.discard("")
    return result


def merge_country_pool(
    existing_nodes: list[Node],
    refreshed_nodes: list[Node],
    country: str,
    protected_ids: set[str],
    target_size: int,
    *,
    prefer_residential: bool = True,
) -> list[Node]:
    """只替换一个国家的有效节点，同时保留其他国家和活动节点。"""
    wanted = str(country or "").strip().upper()
    protected = {str(node_id or "").strip() for node_id in protected_ids}
    merged: list[Node] = []
    seen: set[str] = set()

    def append(node: Node) -> bool:
        node_id = _node_id(node)
        if not node_id or node_id in seen:
            return False
        merged.append(node)
        seen.add(node_id)
        return True

    for node in existing_nodes:
        node_country = str(node.get("country_short") or "").strip().upper()
        if node_country != wanted:
            append(node)

    selected_count = 0
    for node in existing_nodes:
        node_id = _node_id(node)
        node_country = str(node.get("country_short") or "").strip().upper()
        if node_country == wanted and node_id in protected and append(node):
            selected_count += 1

    ordered_refreshed = (
        sorted(refreshed_nodes, key=pool_quality_key)
        if prefer_residential
        else list(refreshed_nodes)
    )
    for node in ordered_refreshed:
        if selected_count >= target_size:
            break
        node_country = str(node.get("country_short") or "").strip().upper()
        if node_country != wanted or node.get("probe_status") != "available":
            continue
        if append(node):
            selected_count += 1

    return merged


def protected_active_nodes(existing_nodes: list[Node], active_node_id: str) -> list[Node]:
    """返回补池期间必须保护的当前活动节点，最多一个。"""
    active_node_id = str(active_node_id or "").strip()
    if not active_node_id:
        return []
    for node in existing_nodes:
        node_id = _node_id(node)
        if node_id == active_node_id:
            return [node]
    return []


def candidate_queue(
    candidates: list[Node],
    retained: list[Node],
    blacklist: dict[str, dict[str, Any]],
    tested_ids: set[str],
    now: float,
    preferred_ids: set[str],
    favorite_matcher: Any = None,
    prefer_residential: bool = True,
) -> list[Node]:
    """构建未测试候选队列：收藏优先，住宅/移动优先于未知与机房。"""
    excluded = {_node_id(node) for node in retained} | set(tested_ids)
    queue: list[Node] = []
    seen: set[str] = set()
    for node in candidates:
        node_id = _node_id(node)
        cooling = float((blacklist.get(node_id) or {}).get("until", 0) or 0) > now
        if node_id and node_id not in seen and node_id not in excluded and not cooling:
            queue.append(node)
            seen.add(node_id)
    preferred = set(preferred_ids)
    has_fav = callable(favorite_matcher)
    if prefer_residential:
        return sorted(
            queue,
            key=lambda node: (
                0 if (has_fav and favorite_matcher(node)) else 1,
                ip_type_probe_rank(node),
                0 if _node_id(node) in preferred else 1,
                _proto_rank(node),
                _positive_latency(node),
            ),
        )
    if has_fav:
        return sorted(
            queue,
            key=lambda node: (
                0 if favorite_matcher(node) else 1,
                0 if _node_id(node) in preferred else 1,
            ),
        )
    return sorted(queue, key=lambda node: 0 if _node_id(node) in preferred else 1)


def merge_probe_results(
    pool: list[Node],
    results: list[Node],
    target_size: int,
) -> tuple[list[Node], list[Node]]:
    """把本批成功节点加入有效池，并单独返回失败节点。"""
    merged = list(pool)
    seen = {_node_id(node) for node in merged}
    failed: list[Node] = []
    for node in results:
        node_id = _node_id(node)
        if node.get("probe_status") == "available":
            if node_id and node_id not in seen and len(merged) < target_size:
                merged.append(node)
                seen.add(node_id)
        else:
            failed.append(node)
    return merged[:target_size], failed


def rebalance_valid_pool(
    existing_nodes: list[Node],
    refreshed_nodes: list[Node],
    protected_ids: set[str],
    manual_ids: set[str],
    limit: int = 30,
    *,
    prefer_residential: bool = True,
) -> list[Node]:
    """Select a stable bounded pool while preserving runtime, residential priority, and country coverage."""
    capacity = max(0, min(512, int(limit)))
    existing_ids = {_node_id(node) for node in existing_nodes}
    by_id: dict[str, Node] = {}
    # 同一身份复检后的出口、类型与时间戳必须覆盖历史缓存。
    for item in [*existing_nodes, *refreshed_nodes]:
        node_id = _node_id(item)
        if node_id:
            by_id[node_id] = item

    def country(item: Node) -> str:
        return str(item.get("country_short") or "").strip().upper()

    def quality(item: Node) -> tuple[int, int, float, float, float, str]:
        return pool_quality_key(item)

    selected: list[Node] = []
    seen: set[str] = set()

    def add(item: Node, allow_unavailable: bool = False) -> None:
        node_id = _node_id(item)
        if len(selected) >= capacity or not node_id or node_id in seen:
            return
        if not allow_unavailable and item.get("probe_status") != "available":
            return
        selected.append(item)
        seen.add(node_id)

    for node_id in sorted(protected_ids):
        if node_id in by_id:
            add(by_id[node_id], allow_unavailable=True)
    manual_nodes = [by_id[node_id] for node_id in sorted(manual_ids) if node_id in by_id]
    if prefer_residential:
        manual_nodes.sort(key=quality)
    for item in manual_nodes:
        add(item)

    available = [item for item in by_id.values() if item.get("probe_status") == "available"]
    existing_countries = sorted({country(item) for item in available if _node_id(item) in existing_ids and country(item)})
    new_countries = sorted({country(item) for item in available if country(item)} - set(existing_countries))
    for code in [*existing_countries, *new_countries]:
        if any(country(item) == code for item in selected):
            continue
        candidates = [item for item in available if country(item) == code]
        if prefer_residential:
            residential_candidates = [item for item in candidates if is_residential_node(item)]
            if residential_candidates:
                add(min(residential_candidates, key=quality))
                continue
        old = [item for item in candidates if _node_id(item) in existing_ids]
        add(min(old or candidates, key=quality))

    if prefer_residential:
        # 住宅永远优先于机房：新扫到的住宅可直接顶掉旧机房；剩余空位仍允许高分机房补齐。
        all_residential = sorted(
            (item for item in available if is_residential_node(item)),
            key=quality,
        )
        all_datacenter = sorted(
            (item for item in available if not is_residential_node(item)),
            key=quality,
        )
        for item in [*all_residential, *all_datacenter]:
            add(item)
        return selected

    old_healthy = sorted(
        (item for item in available if _node_id(item) in existing_ids), key=quality
    )
    new_residential = sorted(
        (item for item in available if _node_id(item) not in existing_ids and is_residential_node(item)),
        key=quality,
    )
    new_datacenter = sorted(
        (item for item in available if _node_id(item) not in existing_ids and item not in new_residential),
        key=quality,
    )
    for item in [*old_healthy, *new_residential, *new_datacenter]:
        add(item)
    return selected
