export interface HostTelemetry {
  available: boolean
  mem_total_mib: number
  mem_available_mib: number
  mem_used_mib: number
  swap_total_mib: number
  swap_used_mib: number
  process_rss_mib: number
  process_swap_mib: number
  heap_inuse_mib: number
  goroutines: number
  load1: number
  uptime_seconds: number
}

export interface TunnelSnapshot {
  generation: number
  node_id: string
  host_name: string
  ip: string
  country: string
  protocol: 'softether' | 'openvpn' | string
  remote_port: number
  exit_ip: string
  ttfb_ms: number
  active_conns: number
  established_at: string
  last_checked_at: string
  age_seconds: number
}

export interface SlotSnapshot {
  slot_id: string
  desired_country?: string
  health: 'healthy' | 'degraded' | 'offline'
  consec_failures: number
  last_error?: string
  active?: TunnelSnapshot | null
  dedicated_standby?: TunnelSnapshot | null
}

export interface RouterSnapshot {
  standby_mode: 'shared' | 'dedicated'
  shared_standby_size: number
  active_slot_count: number
  slots: SlotSnapshot[]
  shared_standbys: TunnelSnapshot[]
  draining_count: number
  updated_at: string
}

export interface InboundPublic {
  slot_id: string
  protocol: 'vless_reality' | 'hysteria2' | 'socks5' | string
  public_port: number
  socks_port?: number
  enabled: boolean
}

export interface CandidateStats {
  total: number
  residential: number
  favorites: number
  verified_l2: number
}

export interface OverviewPayload {
  host: HostTelemetry
  router: RouterSnapshot
  inbound_by_slot: Record<string, InboundPublic>
  candidate_stats: CandidateStats
  has_acme: boolean
  domain?: string
  timestamp: string
}

export interface CandidateEntry {
  node_id: string
  host_name: string
  ip: string
  country: string
  isp?: string
  ip_class: 'residential' | 'datacenter' | 'public_shared' | 'unknown'
  ovpn_proto?: string
  ovpn_port?: number
  se_port?: number
  l1_rtt_ms?: number
  l2_ttfb_ms?: number
  l2_verified: boolean
  recalled_home?: boolean
  favorite: boolean
  quality_score: number
  recent_checks: number
  recent_ok: number
  last_two_ok: boolean
  in_cooldown: boolean
  last_seen_at: string
}

export interface SpeedtestResult {
  exit_ip: string
  ttfb: number
  download_mbps: number
  bytes_read: number
  duration: number
  checked_at: string
}

export interface SubscriptionInfo {
  public_host: string
  domain: string
  has_acme: boolean
  urls: {
    v2ray: string
    clash: string
    shadowrocket: string
  }
  node_count: number
}

export class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    credentials: 'same-origin',
    headers: {
      'Content-Type': 'application/json',
      ...(init?.headers ?? {}),
    },
    ...init,
  })
  const text = await res.text()
  let data: unknown = null
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = text
    }
  }
  if (!res.ok) {
    const msg =
      typeof data === 'object' && data !== null && 'error' in data && typeof (data as { error: unknown }).error === 'string'
        ? (data as { error: string }).error
        : `请求失败（HTTP ${res.status}）`
    throw new ApiError(res.status, msg)
  }
  return data as T
}

export const v2Api = {
  me: () => request<{ username: string }>('/api/v2/auth/me'),
  login: (username: string, password: string) =>
    request<{ username: string; csrf_token: string }>('/api/v2/auth/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  logout: () => request<{ status: string }>('/api/v2/auth/logout', { method: 'POST' }),

  overview: () => request<OverviewPayload>('/api/v2/overview'),

  replaceSlot: (slotId: string, payload: { node_id?: string; country?: string }) =>
    request<TunnelSnapshot>(`/api/v2/slots/${encodeURIComponent(slotId)}/replace`, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  swapSlot: (slotId: string) =>
    request<TunnelSnapshot>(`/api/v2/slots/${encodeURIComponent(slotId)}/swap`, {
      method: 'POST',
    }),

  setSlotProtocol: (slotId: string, protocol: 'vless_reality' | 'hysteria2' | 'socks5') =>
    request<InboundPublic>(`/api/v2/slots/${encodeURIComponent(slotId)}/protocol`, {
      method: 'POST',
      body: JSON.stringify({ protocol }),
    }),

  speedtestSlot: (slotId: string) =>
    request<SpeedtestResult>(`/api/v2/slots/${encodeURIComponent(slotId)}/speedtest`, {
      method: 'POST',
    }),

  updateStandbyAndCapacity: (payload: {
    standby_mode?: 'shared' | 'dedicated'
    shared_standby_size?: number
    slot_count?: number
    pool_capacity?: number
  }) =>
    request<{
      slot_count: number
      standby_mode: 'shared' | 'dedicated'
      shared_standby_size: number
      pool_capacity: number
    }>('/api/v2/standby/mode', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  candidates: () => request<CandidateEntry[]>('/api/v2/candidates'),
  refreshCandidates: () =>
    request<{ count: number; candidates: CandidateEntry[] }>('/api/v2/candidates/refresh', {
      method: 'POST',
    }),

  toggleFavorite: (node: CandidateEntry, enabled: boolean) =>
    request<{ node_id: string; favorite: boolean }>(
      `/api/v2/candidates/${encodeURIComponent(node.node_id)}/favorite`,
      {
        method: 'POST',
        body: JSON.stringify({
          enabled,
          ip: node.ip,
          host_name: node.host_name,
          country: node.country,
        }),
      },
    ),

  speedtestCandidate: (nodeId: string) =>
    request<SpeedtestResult>(`/api/v2/candidates/${encodeURIComponent(nodeId)}/speedtest`, {
      method: 'POST',
    }),

  subscriptionInfo: () => request<SubscriptionInfo>('/api/v2/subscriptions/info'),
  updateSubscriptionSettings: (payload: {
    public_host?: string
    domain?: string
    rotate_token?: boolean
  }) =>
    request<{ public_host: string; domain: string }>('/api/v2/subscriptions/settings', {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
}

export function formatMs(ms: number | null | undefined): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms) || ms <= 0) return '—'
  return `${Math.round(ms)} ms`
}

export function formatMiB(val: number | null | undefined): string {
  if (typeof val !== 'number' || !Number.isFinite(val) || val < 0) return '—'
  return `${val.toFixed(1)} MiB`
}

export function formatMbps(val: number | null | undefined): string {
  if (typeof val !== 'number' || !Number.isFinite(val) || val < 0) return '—'
  return `${val.toFixed(2)} Mbps`
}

export function formatDurationCN(seconds: number | null | undefined): string {
  if (typeof seconds !== 'number' || !Number.isFinite(seconds) || seconds < 0) return '—'
  const s = Math.floor(seconds)
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  const m = Math.floor((s % 3600) / 60)
  if (d > 0) return `${d}天 ${h}小时`
  if (h > 0) return `${h}小时 ${m}分`
  if (m > 0) return `${m}分 ${s % 60}秒`
  return `${s}秒`
}

const COUNTRY_NAMES: Record<string, string> = {
  JP: '日本',
  KR: '韩国',
  HK: '中国香港',
  TW: '中国台湾',
  SG: '新加坡',
  US: '美国',
  GB: '英国',
  UK: '英国',
  DE: '德国',
  NL: '荷兰',
  CA: '加拿大',
  AU: '澳大利亚',
  FR: '法国',
  VN: '越南',
  TH: '泰国',
  ID: '印度尼西亚',
}

export function countryLabel(code: string | null | undefined): string {
  const c = (code ?? '').trim().toUpperCase()
  if (!c) return '未知区域'
  return COUNTRY_NAMES[c] ? `${COUNTRY_NAMES[c]} (${c})` : c
}

export function protocolLabel(proto: string | null | undefined): string {
  switch ((proto ?? '').toLowerCase()) {
    case 'softether':
      return 'SoftEther TLS'
    case 'openvpn':
      return 'OpenVPN'
    case 'vless_reality':
      return 'VLESS REALITY'
    case 'hysteria2':
      return 'Hysteria2'
    case 'socks5':
      return 'SOCKS5H'
    default:
      return proto || '未知'
  }
}

export function ipClassLabel(cls: CandidateEntry['ip_class']): string {
  switch (cls) {
    case 'residential':
      return '住宅家宽'
    case 'datacenter':
      return '机房线路'
    case 'public_shared':
      return '高校共享'
    default:
      return '待识别'
  }
}
