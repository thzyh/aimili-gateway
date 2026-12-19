"""专属备用的纯策略：参数、国家统计、质量评分、优先级和有界退避。"""
from __future__ import annotations
import math

DEFAULTS = {
    'failureThreshold': 3, 'healthIntervalSeconds': 30,
    'standbyIntervalSeconds': 30, 'standbyFailureThreshold': 2,
    'dialTimeoutSeconds': 25, 'candidatesPerRound': 8,
    'maxConcurrentDials': 1, 'retryInitialSeconds': 10,
    'retryMaxSeconds': 120, 'candidateCooldownSeconds': 600,
    'recoveryBudgetSeconds': 1800, 'freshnessSeconds': 120,
    'allowCrossCountry': True, 'allowDatacenter': True,
    'autoPromoteFavoriteStandby': True,
    'preferResidentialRefresh': True,
}
OPTIONAL_DEFAULT_KEYS = frozenset({'autoPromoteFavoriteStandby', 'preferResidentialRefresh'})
BOUNDS = {
    'failureThreshold': (1, 10), 'healthIntervalSeconds': (10, 300),
    'standbyIntervalSeconds': (10, 300), 'standbyFailureThreshold': (1, 10),
    'dialTimeoutSeconds': (10, 120), 'candidatesPerRound': (1, 32),
    'maxConcurrentDials': (1, 4), 'retryInitialSeconds': (5, 300),
    'retryMaxSeconds': (10, 1800), 'candidateCooldownSeconds': (30, 86400),
    'recoveryBudgetSeconds': (60, 86400), 'freshnessSeconds': (30, 3600),
}


def validate(values: dict) -> dict:
    if not isinstance(values, dict):
        raise ValueError('invalid_recovery_settings')
    unknown = set(values) - set(DEFAULTS)
    required = set(DEFAULTS) - OPTIONAL_DEFAULT_KEYS
    if unknown or not required.issubset(values):
        raise ValueError('invalid_recovery_settings')
    normalized = {}
    for key, default in DEFAULTS.items():
        value = values.get(key, default) if key in OPTIONAL_DEFAULT_KEYS else values[key]
        if type(value) is not type(default):
            raise ValueError('invalid_recovery_settings')
        if key in BOUNDS and not BOUNDS[key][0] <= value <= BOUNDS[key][1]:
            raise ValueError('invalid_recovery_settings')
        normalized[key] = value
    if normalized['retryMaxSeconds'] < normalized['retryInitialSeconds']:
        raise ValueError('invalid_recovery_settings')
    if normalized['recoveryBudgetSeconds'] < normalized['dialTimeoutSeconds']:
        raise ValueError('invalid_recovery_settings')
    return normalized


def targets(slots: list[int], include_main: bool = True) -> list[dict]:
    # 稳定编号：删除中间出口不会把后面的备用移绑到别的目标。
    items = [dict(index=0, target='main', countries=[])] if include_main else []
    items.extend(dict(index=i + 1, target=f'slot:{i}', countries=[]) for i in sorted(set(slots)))
    return items


def residential(node: dict) -> bool:
    return str(node.get('ip_type') or '').lower() in ('residential', 'mobile')


def number(value, default=0):
    try:
        result = float(value)
        return result if math.isfinite(result) and result >= 0 else default
    except (TypeError, ValueError):
        return default


def positive_latency(value, default: float = 999999.0) -> float:
    """只接受严格大于 0 的有效延迟；0、缺失或非法值视为未知而非 0ms。"""
    try:
        result = float(value)
        return result if math.isfinite(result) and result > 0 else default
    except (TypeError, ValueError):
        return default


def node_latency_ms(node: dict, default: float = 999999.0) -> float:
    egress = positive_latency(node.get('egress_latency_ms'), -1.0)
    if egress > 0:
        return egress
    return positive_latency(node.get('latency_ms'), default)


def node_proto(node: dict) -> str:
    raw = str(node.get('proto') or '').strip().lower()
    if raw in ('udp', 'tcp'):
        return raw
    node_id = str(node.get('id') or '').strip().lower()
    if node_id.endswith('_udp'):
        return 'udp'
    if node_id.endswith('_tcp'):
        return 'tcp'
    return ''


def node_speed_mbps(node: dict) -> float:
    mbps = number(node.get('speed_mbps'), 0.0)
    if mbps > 0:
        return mbps
    bps = number(node.get('speed'), 0.0)
    return bps / 1_000_000.0 if bps > 0 else 0.0


def node_quality_score(node: dict, now: float = 0.0, freshness: int = 120) -> dict:
    """轻量可解释节点质量评分（0-100），稳定性与已知有效延迟权重高于单次噪声，并优先 UDP 与低拥堵高带宽节点。"""
    reasons: list[str] = []
    successes = int(number(node.get('success_count'), 0))
    failures = int(number(node.get('failure_count'), 0))
    drops = int(number(node.get('drop_count'), 0))
    # 贝叶斯平滑：无历史样本时给出中性基线，样本越多越接近真实成功率
    smooth_rate = (successes + 2.0) / (successes + failures + 3.0)
    reliability_pts = max(0.0, smooth_rate * 45.0 - min(15.0, drops * 4.0))
    if failures > 0 or drops > 0:
        reasons.append(f'history:{successes}ok/{failures}fail/{drops}drop')
    elif successes > 0:
        reasons.append(f'verified:{successes}ok')

    latency = node_latency_ms(node, -1.0)
    if latency <= 0:
        latency_pts = 2.0
        reasons.append('latency:unknown')
    elif latency < 150:
        latency_pts = 25.0
        reasons.append('latency:fast')
    elif latency < 400:
        latency_pts = 21.0
        reasons.append('latency:good')
    elif latency < 800:
        latency_pts = 16.0
        reasons.append('latency:fair')
    elif latency < 1500:
        latency_pts = 10.0
        reasons.append('latency:slow')
    else:
        latency_pts = 5.0
        reasons.append('latency:high')

    ip_type = str(node.get('ip_type') or '').lower()
    if ip_type in ('residential', 'mobile'):
        ip_pts = 15.0
        reasons.append(f'ip:{ip_type}')
    elif ip_type in ('hosting', 'datacenter', 'proxy'):
        ip_pts = 7.0
        reasons.append('ip:datacenter')
    else:
        ip_pts = 0.0
        reasons.append('ip:unknown')

    checked = number(node.get('probed_at'), 0.0)
    if now > 0 and checked > 0 and 0 <= now - checked <= freshness:
        fresh_pts = 10.0
        reasons.append('fresh:recent')
    elif now > 0 and checked > 0 and 0 <= now - checked <= max(freshness * 5, 600):
        fresh_pts = 6.0
    else:
        fresh_pts = 2.0

    # 传输与拥堵质量加权：跨洋高延迟链路下 UDP 避免 TCP-over-TCP 熔断；高带宽/低在线人数节点更稳
    transport_pts = 0.0
    proto = node_proto(node)
    if proto == 'udp':
        transport_pts += 6.0
        reasons.append('proto:udp')
    speed_mbps = node_speed_mbps(node)
    if speed_mbps >= 100.0:
        transport_pts += 4.0
        reasons.append('speed:high')
    elif speed_mbps >= 30.0:
        transport_pts += 2.0
        reasons.append('speed:good')
    elif 0.0 < speed_mbps < 5.0:
        transport_pts -= 4.0
        reasons.append('speed:low')
    sessions = int(number(node.get('sessions'), 0))
    if 0 < sessions <= 15:
        transport_pts += 2.0
        reasons.append('load:light')
    elif sessions >= 80:
        transport_pts -= 4.0
        reasons.append('load:heavy')

    uptime_pts = min(5.0, number(node.get('uptime_seconds'), 0.0) / 3600.0)
    total = round(max(0.0, min(100.0, reliability_pts + latency_pts + ip_pts + fresh_pts + uptime_pts + transport_pts)), 1)
    return {
        'score': total,
        'latency_ms': round(latency, 1) if latency > 0 else None,
        'reasons': reasons,
    }


def country_statistics(nodes: list[dict], now: float, freshness: int) -> list[dict]:
    countries = {}
    seen = set()
    for node in sorted(nodes, key=lambda n: -number(n.get('probed_at'))):
        code = str(node.get('country_short') or '').upper()
        identity = str(node.get('exit_ip') or node.get('ip') or node.get('id') or '')
        if len(code) != 2 or not code.isalpha() or not identity or identity in seen:
            continue
        row = countries.setdefault(code, dict(
            code=code, dialableCount=0, freshEgressCount=0,
            residentialCount=0, datacenterCount=0, checkedAt=0,
            ipQualityPassCount=None, ipQualityStatus='not_implemented',
        ))
        if node.get('probe_status') != 'available' or not node.get('config_text'):
            continue
        seen.add(identity)
        row['dialableCount'] += 1
        row['residentialCount' if residential(node) else 'datacenterCount'] += 1
        checked = number(node.get('probed_at'))
        row['checkedAt'] = max(row['checkedAt'], checked)
        if node.get('exit_ip') and 0 <= now - checked <= freshness:
            row['freshEgressCount'] += 1
    return sorted(countries.values(), key=lambda r: (
        -r['freshEgressCount'], -r['dialableCount'], -r['residentialCount'], r['code']))


def rank_candidates(
    nodes: list[dict],
    country: str,
    settings: dict,
    now: float,
    favorite_matcher=None,
) -> list[dict]:
    eligible = [n for n in nodes if n.get('probe_status') == 'available' and n.get('config_text')
                and (settings['allowDatacenter'] or residential(n))
                and (settings['allowCrossCountry'] or n.get('country_short') == country)]
    stats = country_statistics(eligible, now, settings['freshnessSeconds'])
    country_rank = {row['code']: i + 1 for i, row in enumerate(stats)}
    country_rank[country] = 0
    freshness = settings['freshnessSeconds']

    def sort_key(n: dict):
        quality = node_quality_score(n, now, freshness)
        # 以 5 分为分桶，确保稳定性与有效延迟显著压过 0ms 未知或高失败率节点，同时保留同档延迟/ID 稳定性
        quality_bucket = int(quality['score'] // 5)
        is_fav = bool(favorite_matcher(n)) if callable(favorite_matcher) else False
        return (
            country_rank.get(n.get('country_short'), len(stats) + 1),
            0 if residential(n) else 1,
            0 if is_fav else 1,
            -quality_bucket,
            node_latency_ms(n, 999999.0),
            str(n.get('id') or ''),
        )

    return sorted(eligible, key=sort_key)


def failed_round(state: dict, now: float, settings: dict, reason: str) -> dict:
    started = number(state.get('startedAt'), now)
    if started <= 0 or started > now:
        started = now
    attempt = int(number(state.get('attempt'), 0)) + 1
    delay = min(settings['retryMaxSeconds'], settings['retryInitialSeconds'] * 2 ** min(attempt - 1, 16))
    manual = now - started >= settings['recoveryBudgetSeconds']
    return dict(startedAt=started, attempt=attempt,
                status='manual_required' if manual else 'retry_wait',
                nextAttemptAt=0 if manual else now + delay, lastErrorCode=reason)
