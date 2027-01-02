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

export interface TrafficWindow {
  rx_bytes: number
  tx_bytes: number
  total_bytes: number
  ratio: number
  days_counted: number
}

export interface TrafficCycleSummary {
  billing_mode: 'bidirectional' | 'outbound' | string
  quota_gb: number
  reset_day: number
  cycle_start: string
  rx_bytes: number
  tx_bytes: number
  used_bytes: number
  remaining_bytes: number
  used_percent: number
  est_monthly_bytes: number
}

export interface OfficialTrafficSummary {
  configured: boolean
  available: boolean
  provider: string
  provider_label: string
  server_name?: string
  quota_gb: number
  used_gb: number
  remaining_gb: number
  used_percent: number
  next_reset_date?: string
  fetched_at?: string
  error?: string
}

export interface HostTrafficSummary {
  available: boolean
  iface?: string
  rx_kbps: number
  tx_kbps: number
  day1: TrafficWindow
  day7: TrafficWindow
  cycle: TrafficCycleSummary
  official?: OfficialTrafficSummary | null
}

export interface TunnelSnapshot {
  generation: number
  node_id: string
  host_name: string
  ip: string
  country: string
  region?: string
  city?: string
  protocol: 'softether' | 'openvpn' | string
  remote_port: number
  exit_ip: string
  ttfb_ms: number
  active_conns: number
  official_sessions?: number
  wire_rx_bytes?: number
  wire_tx_bytes?: number
  noise_kbps?: number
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
  tx_bytes?: number
  rx_bytes?: number
  active?: TunnelSnapshot | null
  dedicated_standby?: TunnelSnapshot | null
}

export interface RouterSnapshot {
  standby_mode: 'shared' | 'dedicated'
  shared_standby_size: number
  active_slot_count: number
  max_session_age_min?: number
  max_idle_noise_kbps?: number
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
  capacity?: number
  residential: number
  favorites: number
  verified_l2: number
  cooldown?: number
  revision?: number
}

export interface SpeedtestResult {
  exit_ip: string
  ttfb?: number
  ttfb_ms?: number
  download_mbps: number
  upload_mbps?: number
  bytes_read: number
  bytes_uploaded?: number
  duration?: number
  measured_at?: string
  checked_at?: string
  diagnosis?: string
  client_mode?: 'gateway_rule' | 'gateway_global' | 'direct' | 'other_proxy'
  client_matched_slot?: string
  client_down_mbps?: number
  client_up_mbps?: number
  client_vps_down_mbps?: number
  client_vps_rtt_ms?: number
  est_real_down_mbps?: number
  bottleneck_hint?: string
}

export interface OverviewPayload {
  host: HostTelemetry
  host_traffic?: HostTrafficSummary
  router: RouterSnapshot
  inbound_by_slot: Record<string, InboundPublic>
  candidate_stats: CandidateStats
  slot_speedtests?: Record<string, SpeedtestResult>
  standby_speedtests?: Record<string, SpeedtestResult>
  shared_standby_speedtests?: Record<string, SpeedtestResult>
  candidate_speedtests?: Record<string, SpeedtestResult>
  has_acme: boolean
  domain?: string
  version?: string
  timestamp: string
}

export interface CandidateEntry {
  node_id: string
  host_name: string
  ip: string
  exit_ip?: string
  country: string
  region?: string
  city?: string
  isp?: string
  ip_class: 'residential' | 'datacenter' | 'public_shared' | 'unknown'
  ovpn_proto?: string
  ovpn_port?: number
  se_port?: number
  official_sessions?: number
  official_speed_bps?: number
  official_uptime_ms?: number
  official_total_traffic?: number
  avg_life_seconds?: number
  life_samples?: number
  measured_download_mbps?: number
  measured_speed_at?: string
  l1_rtt_ms?: number
  l2_ttfb_ms?: number
  l2_verified: boolean
  recalled_home?: boolean
  favorite: boolean
  favorite_note?: string
  quality_score: number
  recent_checks: number
  recent_ok: number
  last_two_ok: boolean
  in_cooldown: boolean
  cooldown_until?: string | null
  cooldown_reason?: string
  fail_count?: number
  last_seen_at: string
}

export interface CountryAvailability {
  code: string
  official_count: number
  dialable_count: number
  residential_count: number
  datacenter_count: number
  verified_count: number
}

export interface FavoriteView {
  node_id: string
  ip: string
  host_name: string
  country: string
  note: string
  online: boolean
  quality_score: number
  created_at: string
}

export interface SubscriptionInfo {
  public_host: string
  domain: string
  has_acme: boolean
  cf_enabled?: boolean
  cf_domain?: string
  cf_clean_ip?: string
  hy2_up_mbps?: number
  hy2_down_mbps?: number
  urls: {
    v2ray: string
    clash: string
    shadowrocket: string
  }
  node_count: number
}

export interface CFPreferredItem {
  address: string
  kind: 'ip' | 'domain' | string
  isp: 'ct' | 'cu' | 'cmcc' | 'speed' | 'domain' | string
  isp_label: string
  source: string
  metric?: string
  note?: string
  official_verified: boolean
  precheck_ok?: boolean
  precheck_rtt_ms?: number
}

export interface CFPreferredResponse {
  items: CFPreferredItem[]
  domains: CFPreferredItem[]
  total_returned: number
  filtered_non_cf: number
  filtered_1034?: number
  precheck_domain?: string
  precheck_performed?: boolean
  sources_ok: string[]
  sources_failed?: string[]
  cidr_count: number
  cached: boolean
  fetched_at: string
}

export interface IPSourceReport {
  source: string
  ok: boolean
  latency_ms: number
  country?: string
  country_code?: string
  region?: string
  city?: string
  isp?: string
  asn?: string
  hostname?: string
  risk_score?: number | null
  is_proxy?: boolean | null
  is_vpn?: boolean | null
  is_tor?: boolean | null
  is_datacenter?: boolean | null
  is_mobile?: boolean | null
  proxy_type?: string
  error?: string
  used_api_key?: boolean
  key_label?: string
  quota_remaining?: number | null
  quota_limit?: number
  quota_period?: 'daily' | 'monthly' | string
  quota_exact?: boolean
  rotated_from_exhausted?: boolean
}

export interface IPInspectReport {
  ip: string
  consensus_country: string
  consensus_country_code: string
  consensus_region?: string
  consensus_city?: string
  geo_consistent: boolean
  geo_divergence_note?: string
  isp?: string
  asn?: string
  hostname?: string
  network_type: 'residential' | 'mobile' | 'datacenter' | 'unknown' | string
  network_type_label: string
  composite_risk_score: number
  risk_level: 'low' | 'medium' | 'high' | string
  risk_level_label: string
  proxy_hits: number
  datacenter_hits: number
  sources_total: number
  sources_ok: number
  sources: IPSourceReport[]
  ping0_url: string
  scamalytics_url: string
  cached: boolean
  checked_at: string
}

export interface IPIntelKeyView {
  id: string
  provider: string
  label: string
  username?: string
  masked_key: string
  quota_limit: number
  quota_period: 'daily' | 'monthly' | string
  used_count: number
  remaining: number
  quota_exact: boolean
  last_status: 'untested' | 'valid' | 'exhausted' | 'invalid' | string
  last_error?: string
  exhausted_until?: string
  last_used_at?: string
  created_at: string
}

export interface IPProviderPoolView {
  provider: string
  name: string
  quota_limit: number
  quota_period: 'daily' | 'monthly' | string
  free_note: string
  requires_username: boolean
  register_url: string
  total_keys: number
  active_keys: number
  exhausted_keys: number
  invalid_keys: number
  total_remaining: number
  total_quota: number
  keys: IPIntelKeyView[]
}

export interface IPKeysPoolResponse {
  providers: IPProviderPoolView[]
  configured_count: number
  total_keys: number
  added?: number
  skipped?: number
}

export interface IPKeyTestResult {
  ok: boolean
  status: 'valid' | 'exhausted' | 'invalid' | 'error' | string
  message: string
  latency_ms: number
  remaining?: number | null
  quota_limit: number
  quota_period: 'daily' | 'monthly' | string
  quota_exact: boolean
  sample_summary?: string
}

export interface SlotShareInfo {
  slot_id: string
  protocol: string
  public_port: number
  country: string
  uri: string
  shadowrocket_uri: string
}

export interface SocksPoolItem {
  slot_id: string
  port: number
  country: string
  exit_ip: string
  health: string
  ttfb_ms: number
  uri: string
}

export interface SocksPoolPayload {
  public_enabled: boolean
  allowlist: string
  host: string
  username: string
  password: string
  client_ip: string
  blocked_count: number
  items: SocksPoolItem[]
}

export interface ActiveSessionItem {
  id: number
  is_current: boolean
  device_label: string
  client_ip: string
  user_agent?: string
  created_at: string
  last_active_at: string
  expires_at: string
}

export interface ActiveSessionsResponse {
  current_session_id: number
  sessions: ActiveSessionItem[]
}

export interface RecoveryPolicyPayload {
  max_session_age_min: number
  healthy_interval_sec: number
  degraded_interval_sec: number
  fail_threshold: number
  cooldown_base_min: number
  max_idle_noise_kbps?: number
  traffic_quota_gb?: number
  traffic_billing_mode?: 'bidirectional' | 'outbound'
  traffic_reset_day?: number
  vps_api_provider?: '' | 'evoxt' | string
  vps_api_username?: string
  vps_api_public_key?: string
  vps_api_private_key?: string
  vps_api_private_key_configured?: boolean
  vps_api_private_key_masked?: string
  vps_api_clear_private_key?: boolean
  vps_api_server_id?: string
}

export interface UpdateStatusPayload {
  current_version: string
  current_commit: string
  build_time: string
  repo: string
  has_token: boolean
  binary_path: string
  writable: boolean
  writable_note?: string
  checking: boolean
  updating: boolean
  last_checked_at?: string | null
  last_error?: string
  has_update: boolean
  latest_version?: string
  release_name?: string
  release_notes?: string
  published_at?: string
  release_url?: string
  asset_name?: string
  asset_size?: number
  has_checksum: boolean
  can_rollback: boolean
  prev_version?: string
}

export class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

export function humanizeErrorMessage(raw: string | null | undefined, fallback = '操作失败，请稍后重试'): string {
  const msg = (raw ?? '').trim()
  if (!msg) return fallback
  const lower = msg.toLowerCase()
  if (
    lower.includes('failed to fetch') ||
    lower.includes('networkerror') ||
    lower.includes('load failed') ||
    lower.includes('fetch failed') ||
    lower.includes('err_network') ||
    lower.includes('err_connection') ||
    lower.includes('connection reset') ||
    lower.includes('econnreset') ||
    lower.includes('broken pipe')
  ) {
    return '无法连接网关服务（当前代理链路切换、网络波动或网关正在重启，请稍后重试）'
  }
  if (
    lower.includes('aborterror') ||
    lower.includes('aborted') ||
    lower.includes('context deadline exceeded') ||
    lower.includes('i/o timeout') ||
    lower.includes('timed out') ||
    lower === 'timeout'
  ) {
    return '请求超时，网关响应较慢或当前网络波动，请稍后重试'
  }
  if (lower.includes('unexpected token') || lower.includes('unexpected end of json') || lower.includes('json.parse')) {
    return '网关返回数据格式异常，请刷新页面后重试'
  }
  if (lower.includes('qr_payload_too_large')) {
    return '二维码内容过长，无法生成'
  }
  if (lower.includes('notallowederror') || lower.includes('clipboard')) {
    return '浏览器剪贴板权限受限，请手动选中复制'
  }
  if (lower.includes('connection refused')) {
    return '目标端口拒绝连接，请确认服务已启动'
  }
  if (lower.includes('no such host')) {
    return '域名 DNS 解析失败，请检查域名配置'
  }
  // Already contains Chinese characters — keep original contextual message.
  if (/[\u4e00-\u9fa5]/.test(msg)) {
    return msg
  }
  return `${fallback}（${msg}）`
}

export function humanizeError(err: unknown, fallback = '操作失败，请稍后重试'): string {
  if (err instanceof Error) {
    return humanizeErrorMessage(err.message, fallback)
  }
  if (typeof err === 'string') {
    return humanizeErrorMessage(err, fallback)
  }
  return fallback
}

function httpStatusHint(status: number): string {
  switch (status) {
    case 401:
      return '未登录或会话已失效，请重新登录'
    case 403:
      return '无权限执行此操作'
    case 404:
      return '请求的接口不存在，请刷新页面后重试'
    case 429:
      return '请求过于频繁，请稍后再试'
    case 502:
    case 503:
    case 504:
      return '网关服务暂不可用或正在重载，请稍后重试'
    default:
      return `请求失败（状态码 ${status}）`
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  let res: Response
  try {
    res = await fetch(path, {
      credentials: 'same-origin',
      headers: {
        'Content-Type': 'application/json',
        ...(init?.headers ?? {}),
      },
      ...init,
    })
  } catch (err) {
    throw new ApiError(0, humanizeError(err, '无法连接网关服务，请稍后重试'))
  }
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
    const rawMsg =
      typeof data === 'object' && data !== null && 'error' in data && typeof (data as { error: unknown }).error === 'string'
        ? (data as { error: string }).error
        : ''
    const msg = rawMsg ? humanizeErrorMessage(rawMsg, httpStatusHint(res.status)) : httpStatusHint(res.status)
    throw new ApiError(res.status, msg)
  }
  return data as T
}

async function requestText(path: string): Promise<string> {
  let res: Response
  try {
    res = await fetch(path, { credentials: 'same-origin' })
  } catch (err) {
    throw new ApiError(0, humanizeError(err, '无法连接网关服务，导出失败'))
  }
  if (!res.ok) {
    throw new ApiError(res.status, `导出失败（状态码 ${res.status}）`)
  }
  return res.text()
}

export const v2Api = {
  me: () => request<{ username: string; using_initial_password?: boolean }>('/api/v2/auth/me'),
  login: (username: string, password: string) =>
    request<{ username: string; csrf_token: string }>('/api/v2/auth/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  logout: () => request<{ status: string }>('/api/v2/auth/logout', { method: 'POST' }),
  changePassword: (currentPassword: string, newPassword: string) =>
    request<{ status: string }>('/api/v2/auth/password', {
      method: 'POST',
      body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }),
    }),
  sessions: () => request<ActiveSessionsResponse>('/api/v2/auth/sessions'),
  revokeSession: (id: number) =>
    request<{ status: string; revoked_id: number }>(`/api/v2/auth/sessions/${encodeURIComponent(String(id))}`, {
      method: 'DELETE',
    }),
  revokeOtherSessions: () =>
    request<{ status: string; revoked: number }>('/api/v2/auth/sessions/revoke-others', {
      method: 'POST',
    }),

  overview: () => request<OverviewPayload>('/api/v2/overview'),

  replaceSlot: (slotId: string, payload: { node_id?: string; country?: string }) =>
    request<TunnelSnapshot>(`/api/v2/slots/${encodeURIComponent(slotId)}/replace`, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  swapSlot: (slotId: string, standbyNodeId?: string) =>
    request<TunnelSnapshot>(`/api/v2/slots/${encodeURIComponent(slotId)}/swap`, {
      method: 'POST',
      body: JSON.stringify(standbyNodeId ? { standby_node_id: standbyNodeId } : {}),
    }),

  checkSlot: (slotId: string) =>
    request<TunnelSnapshot>(`/api/v2/slots/${encodeURIComponent(slotId)}/check`, {
      method: 'POST',
    }),

  refreshSlot: (slotId: string) =>
    request<TunnelSnapshot>(`/api/v2/slots/${encodeURIComponent(slotId)}/refresh`, {
      method: 'POST',
    }),

  setSlotCountry: (slotId: string, country: string) =>
    request<{ slot_id: string; desired_country: string }>(
      `/api/v2/slots/${encodeURIComponent(slotId)}/country`,
      {
        method: 'PUT',
        body: JSON.stringify({ country }),
      },
    ),

  setSlotProtocol: (slotId: string, protocol: 'vless_reality' | 'hysteria2') =>
    request<InboundPublic>(`/api/v2/slots/${encodeURIComponent(slotId)}/protocol`, {
      method: 'POST',
      body: JSON.stringify({ protocol }),
    }),

  speedtestSlot: (slotId: string) =>
    request<SpeedtestResult>(`/api/v2/slots/${encodeURIComponent(slotId)}/speedtest`, {
      method: 'POST',
    }),

  speedtestAllSlots: () =>
    request<{ results: Record<string, SpeedtestResult>; errors: Record<string, string> }>(
      '/api/v2/slots/speedtest-all',
      { method: 'POST' },
    ),

  slotShare: (slotId: string) =>
    request<SlotShareInfo>(`/api/v2/slots/${encodeURIComponent(slotId)}/share`),

  assignDedicatedStandby: (slotId: string, payload: { node_id?: string; country?: string }) =>
    request<TunnelSnapshot>(`/api/v2/slots/${encodeURIComponent(slotId)}/standby/assign`, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  speedtestDedicatedStandby: (slotId: string) =>
    request<SpeedtestResult>(`/api/v2/slots/${encodeURIComponent(slotId)}/standby/speedtest`, {
      method: 'POST',
    }),

  retryDedicatedStandby: (slotId: string) =>
    request<TunnelSnapshot>(`/api/v2/slots/${encodeURIComponent(slotId)}/standby/retry`, {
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

  replaceSharedStandby: (targetNodeId: string, payload: { node_id?: string; country?: string }) =>
    request<TunnelSnapshot>(`/api/v2/standby/shared/${encodeURIComponent(targetNodeId)}/replace`, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  speedtestSharedStandby: (nodeId: string) =>
    request<SpeedtestResult>(`/api/v2/standby/shared/${encodeURIComponent(nodeId)}/speedtest`, {
      method: 'POST',
    }),

  candidates: () => request<CandidateEntry[]>('/api/v2/candidates'),
  candidateCountries: () => request<CountryAvailability[]>('/api/v2/candidates/countries'),
  refreshCandidates: (country?: string) =>
    request<{
      count: number
      added: number
      country: string
      candidates: CandidateEntry[]
      countries: CountryAvailability[]
    }>('/api/v2/candidates/refresh', {
      method: 'POST',
      body: JSON.stringify(country ? { country } : {}),
    }),

  toggleFavorite: (node: { node_id: string; ip: string; host_name?: string; country?: string; note?: string }, enabled: boolean) =>
    request<{ node_id: string; favorite: boolean }>(
      `/api/v2/candidates/${encodeURIComponent(node.node_id)}/favorite`,
      {
        method: 'POST',
        body: JSON.stringify({
          enabled,
          ip: node.ip,
          host_name: node.host_name ?? '',
          country: node.country ?? '',
          note: node.note ?? '',
        }),
      },
    ),

  favorites: () => request<FavoriteView[]>('/api/v2/favorites'),
  updateFavoriteNote: (nodeId: string, note: string) =>
    request<{ node_id: string; note: string }>(`/api/v2/favorites/${encodeURIComponent(nodeId)}`, {
      method: 'PATCH',
      body: JSON.stringify({ note }),
    }),

  clearCooldown: (nodeId = '') =>
    request<{ status: string; candidates: CandidateEntry[] }>('/api/v2/cooldowns/clear', {
      method: 'POST',
      body: JSON.stringify({ node_id: nodeId }),
    }),

  speedtestCandidate: (nodeId: string) =>
    request<SpeedtestResult>(`/api/v2/candidates/${encodeURIComponent(nodeId)}/speedtest`, {
      method: 'POST',
    }),

  socksPool: () => request<SocksPoolPayload>('/api/v2/socks5h'),
  socksExport: () => requestText('/api/v2/socks5h/export'),
  updateSocksPolicy: (payload: { public_enabled: boolean; allowlist: string }) =>
    request<{ public_enabled: boolean; allowlist: string }>('/api/v2/socks5h/policy', {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  authorizeCurrentSocks: () =>
    request<{ public_enabled: boolean; allowlist: string; client_ip: string }>(
      '/api/v2/socks5h/authorize-current',
      { method: 'POST' },
    ),
  rotateSocksCreds: () =>
    request<{ username: string; password: string }>('/api/v2/socks5h/rotate-credentials', {
      method: 'POST',
    }),

  getRecovery: () => request<RecoveryPolicyPayload>('/api/v2/recovery'),
  updateRecovery: (payload: RecoveryPolicyPayload) =>
    request<RecoveryPolicyPayload>('/api/v2/recovery', {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  testOfficialTraffic: (payload: {
    vps_api_provider?: string
    vps_api_username?: string
    vps_api_public_key?: string
    vps_api_private_key?: string
    vps_api_server_id?: string
  } = {}) =>
    request<OfficialTrafficSummary>('/api/v2/host-traffic/official/test', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  updatesStatus: () => request<UpdateStatusPayload>('/api/v2/updates'),
  checkUpdates: () => request<UpdateStatusPayload>('/api/v2/updates/check', { method: 'POST' }),
  applyUpdate: () => request<UpdateStatusPayload>('/api/v2/updates/apply', { method: 'POST' }),
  rollbackUpdate: () => request<UpdateStatusPayload>('/api/v2/updates/rollback', { method: 'POST' }),
  updateUpdaterConfig: (payload: { repo?: string; token?: string; clear_token?: boolean }) =>
    request<UpdateStatusPayload>('/api/v2/updates/config', {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),

  subscriptionInfo: () => request<SubscriptionInfo>('/api/v2/subscriptions/info'),
  cfPreferredIPs: (isp = 'all', refresh = false, domain = '') => {
    const params = new URLSearchParams()
    if (isp && isp !== 'all') params.set('isp', isp)
    if (refresh) params.set('refresh', '1')
    const trimmedDomain = domain.trim()
    if (trimmedDomain) params.set('domain', trimmedDomain)
    const qs = params.toString()
    return request<CFPreferredResponse>(`/api/v2/cf/preferred-ips${qs ? `?${qs}` : ''}`)
  },
  inspectIP: (ip: string, refresh = false) => {
    const params = new URLSearchParams({ ip: ip.trim() })
    if (refresh) params.set('refresh', '1')
    return request<IPInspectReport>(`/api/v2/ip/inspect?${params.toString()}`)
  },
  getIPKeys: () => request<IPKeysPoolResponse>('/api/v2/ip/keys'),
  addIPKeys: (payload: {
    provider: string
    keys: Array<{ label?: string; username?: string; api_key: string }>
  }) =>
    request<IPKeysPoolResponse>('/api/v2/ip/keys', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  deleteIPKey: (id: string) =>
    request<IPKeysPoolResponse>(`/api/v2/ip/keys/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),
  testIPKey: (payload: {
    key_id?: string
    provider?: string
    username?: string
    api_key?: string
  }) =>
    request<IPKeyTestResult>('/api/v2/ip/keys/test', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  updateSubscriptionSettings: (payload: {
    public_host?: string
    domain?: string
    rotate_token?: boolean
    cf_enabled?: boolean
    cf_domain?: string
    cf_clean_ip?: string
    hy2_up_mbps?: number
    hy2_down_mbps?: number
  }) =>
    request<{
      public_host: string
      domain: string
      cf_enabled?: boolean
      cf_domain?: string
      cf_clean_ip?: string
      hy2_up_mbps?: number
      hy2_down_mbps?: number
    }>('/api/v2/subscriptions/settings', {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
}

export function slotDisplayLabel(slotId: string | null | undefined): string {
  const raw = (slotId ?? '').trim()
  if (!raw) return '出口'
  return raw.replace(/^slot-/i, '出口 ')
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

export function formatBytes(bytes: number | null | undefined): string {
  if (typeof bytes !== 'number' || !Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  return `${val >= 100 || idx === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[idx]}`
}

export function formatDecimalGB(bytes: number | null | undefined): string {
  if (typeof bytes !== 'number' || !Number.isFinite(bytes) || bytes < 0) return '—'
  if (bytes === 0) return '0 GB'
  const gb = bytes / 1_000_000_000
  if (gb < 0.01) return `${(bytes / 1_000_000).toFixed(1)} MB`
  if (gb < 10) return `${gb.toFixed(2)} GB`
  if (gb < 100) return `${gb.toFixed(1)} GB`
  return `${gb.toFixed(0)} GB`
}

export function formatGBValue(gb: number | null | undefined): string {
  if (typeof gb !== 'number' || !Number.isFinite(gb) || gb < 0) return '0 GB'
  if (gb === 0) return '0 GB'
  if (Math.abs(gb - Math.round(gb)) < 0.005) return `${Math.round(gb)} GB`
  if (gb < 100) return `${gb.toFixed(2)} GB`
  return `${gb.toFixed(1)} GB`
}

export function formatKBps(kbps: number | null | undefined): string {
  if (typeof kbps !== 'number' || !Number.isFinite(kbps) || kbps < 0) return '0 kB/s'
  if (kbps >= 1024) return `${(kbps / 1024).toFixed(2)} MB/s`
  if (kbps >= 100) return `${kbps.toFixed(0)} kB/s`
  return `${kbps.toFixed(1)} kB/s`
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

export function speedtestFingerprint(rec: SpeedtestResult | null | undefined): string {
  if (!rec) return ''
  return `${rec.measured_at || rec.checked_at || ''}|${rec.exit_ip || ''}|${Number(rec.download_mbps ?? 0).toFixed(3)}|${Number(rec.upload_mbps ?? 0).toFixed(3)}`
}

export function formatSpeedDetail(rec: SpeedtestResult | null | undefined): string {
  if (!rec) return '—'
  const down = `下载 ${formatMbps(rec.download_mbps)}`
  const up = typeof rec.upload_mbps === 'number' && rec.upload_mbps > 0 ? `上传 ${formatMbps(rec.upload_mbps)}` : '上传 —'
  const ttfb = rec.ttfb_ms && rec.ttfb_ms > 0 ? `首包 ${Math.round(rec.ttfb_ms)} ms` : ''
  const diag = rec.diagnosis ? `（${rec.diagnosis}）` : ''
  return [down, up, ttfb].filter(Boolean).join(' · ') + diag
}

export const COUNTRY_NAMES: Record<string, string> = {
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
  MY: '马来西亚',
  PH: '菲律宾',
  IN: '印度',
  BR: '巴西',
  RU: '俄罗斯',
  UA: '乌克兰',
  PL: '波兰',
  SE: '瑞典',
  CH: '瑞士',
  IT: '意大利',
  ES: '西班牙',
  MX: '墨西哥',
  TR: '土耳其',
  AE: '阿联酋',
  ZA: '南非',
  FI: '芬兰',
  NO: '挪威',
  DK: '丹麦',
  AT: '奥地利',
  BE: '比利时',
  CZ: '捷克',
  RO: '罗马尼亚',
  BG: '保加利亚',
  CO: '哥伦比亚',
  CL: '智利',
  AR: '阿根廷',
  CN: '中国',
}

export function countryNameOnly(code: string | null | undefined): string {
  const c = (code ?? '').trim().toUpperCase()
  if (!c) return '未知区域'
  return COUNTRY_NAMES[c] || c
}

export function countryLabel(code: string | null | undefined): string {
  const c = (code ?? '').trim().toUpperCase()
  if (!c) return '未知区域'
  return COUNTRY_NAMES[c] ? `${COUNTRY_NAMES[c]} (${c})` : c
}

const LOCATION_ZH_ALIASES: Record<string, string> = {
  tokyo: '东京',
  osaka: '大阪',
  nagoya: '名古屋',
  yokohama: '横滨',
  sapporo: '札幌',
  fukuoka: '福冈',
  kobe: '神户',
  kyoto: '京都',
  saitama: '埼玉',
  chiba: '千叶',
  'minato-ku': '港区',
  minato: '港区',
  'shibuya-ku': '涩谷区',
  shibuya: '涩谷区',
  'shinjuku-ku': '新宿区',
  shinjuku: '新宿区',
  'chiyoda-ku': '千代田区',
  chiyoda: '千代田区',
  'chuo-ku': '中央区',
  seoul: '首尔',
  busan: '釜山',
  incheon: '仁川',
  daegu: '大邱',
  daejeon: '大田',
  gwangju: '光州',
  'gyeonggi-do': '京畿道',
  'los angeles': '洛杉矶',
  'new york': '纽约',
  'san jose': '圣何塞',
  'san francisco': '旧金山',
  seattle: '西雅图',
  chicago: '芝加哥',
  dallas: '达拉斯',
  miami: '迈阿密',
  ashburn: '阿什本',
  singapore: '新加坡',
  'hong kong': '香港',
  taipei: '台北',
  hanoi: '河内',
  'ho chi minh city': '胡志明市',
  bangkok: '曼谷',
  london: '伦敦',
  frankfurt: '法兰克福',
  amsterdam: '阿姆斯特丹',
  paris: '巴黎',
  moscow: '莫斯科',
  'saint petersburg': '圣彼得堡',
  sydney: '悉尼',
  melbourne: '墨尔本',
  toronto: '多伦多',
  vancouver: '温哥华',
  bucharest: '布加勒斯特',
}

function normalizeLocationToken(raw: string | null | undefined): string {
  const s = (raw ?? '').trim()
  if (!s) return ''
  return LOCATION_ZH_ALIASES[s.toLowerCase()] || s
}

export function formatLocationCN(
  region: string | null | undefined,
  city: string | null | undefined,
): string {
  const r = normalizeLocationToken(region)
  const c = normalizeLocationToken(city)
  if (!r && !c) return ''
  if (!r) return c
  if (!c) return r
  if (r.toLowerCase() === c.toLowerCase()) return r
  if (r.includes(c)) return r
  if (c.includes(r)) return c
  return `${r} ${c}`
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

export interface CandidateProtocolView {
  protocol: 'openvpn' | 'softether'
  label: string
  altBadge: string
  live: boolean
  tooltip: string
}

export function resolveCandidateProtocol(
  node: Pick<CandidateEntry, 'se_port' | 'ovpn_port'>,
  usage?: { protocol?: string; remote_port?: number } | null,
  preferOpenVPN = false,
): CandidateProtocolView {
  const sePort = Number(node.se_port || 0)
  const ovpnPort = Number(node.ovpn_port || 0)
  const hasSE = sePort > 0
  const hasOVPN = ovpnPort > 0
  const liveProto = (usage?.protocol ?? '').toLowerCase()
  const livePort = Number(usage?.remote_port || 0)

  if (liveProto === 'openvpn') {
    const port = livePort || ovpnPort
    const label = port > 0 ? `OpenVPN :${port}` : 'OpenVPN'
    return {
      protocol: 'openvpn',
      label,
      altBadge: hasSE ? '+SE' : '',
      live: true,
      tooltip: hasSE
        ? `当前实际连接：${label}（该节点同时支持 SoftEther :${sePort}）`
        : `当前实际连接：${label}`,
    }
  }
  if (liveProto === 'softether') {
    const port = livePort || sePort
    const label = port > 0 ? `SoftEther :${port}` : 'SoftEther'
    return {
      protocol: 'softether',
      label,
      altBadge: hasOVPN ? '+OVPN' : '',
      live: true,
      tooltip: hasOVPN
        ? `当前实际连接：${label}（该节点同时支持 OpenVPN :${ovpnPort}）`
        : `当前实际连接：${label}`,
    }
  }

  if (preferOpenVPN && hasOVPN) {
    const label = `OpenVPN :${ovpnPort}`
    return {
      protocol: 'openvpn',
      label,
      altBadge: hasSE ? '+SE' : '',
      live: false,
      tooltip: hasSE
        ? `双向计费优先拨号：${label}（同时支持 SoftEther :${sePort}）`
        : label,
    }
  }
  if (hasSE) {
    const label = `SoftEther :${sePort}`
    return {
      protocol: 'softether',
      label,
      altBadge: hasOVPN ? '+OVPN' : '',
      live: false,
      tooltip: hasOVPN
        ? `默认优先拨号：${label}（同时支持 OpenVPN :${ovpnPort}）`
        : label,
    }
  }
  const label = hasOVPN ? `OpenVPN :${ovpnPort}` : 'OpenVPN'
  return {
    protocol: 'openvpn',
    label,
    altBadge: '',
    live: false,
    tooltip: label,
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

export interface CandidateMetricBadge {
  label: string
  highlight: boolean
  tooltip: string
}

export function formatShortDurationCN(seconds: number | null | undefined): string {
  if (typeof seconds !== 'number' || !Number.isFinite(seconds) || seconds <= 0) return ''
  const s = Math.floor(seconds)
  if (s >= 86400) return `${(s / 86400).toFixed(s >= 864000 ? 0 : 1)}天`
  if (s >= 3600) return `${(s / 3600).toFixed(s >= 36000 ? 0 : 1)}h`
  if (s >= 60) return `${Math.floor(s / 60)}m`
  return `${s}s`
}

export function resolveCandidateBandwidth(
  node: Pick<
    CandidateEntry,
    'measured_download_mbps' | 'measured_speed_at' | 'official_speed_bps' | 'official_sessions'
  >,
): CandidateMetricBadge | null {
  const measured = Number(node.measured_download_mbps || 0)
  const measuredAtMs = node.measured_speed_at ? Date.parse(node.measured_speed_at) : NaN
  const freshMeasured =
    Number.isFinite(measured) &&
    measured > 0 &&
    (!Number.isFinite(measuredAtMs) || Date.now() - measuredAtMs <= 24 * 3600 * 1000)

  const officialBps = Number(node.official_speed_bps || 0)
  const officialMbps = Number.isFinite(officialBps) && officialBps > 0 ? officialBps / 1_000_000 : 0
  const sessions = Number(node.official_sessions || 0)

  if (freshMeasured) {
    const val = measured >= 10 ? `${measured.toFixed(1)}M` : `${measured.toFixed(2)}M`
    const tipParts = [`24 小时内本机实测下载 ${val}（优先参与评分）`]
    if (officialMbps > 0) tipParts.push(`官方标称 ${officialMbps.toFixed(1)} Mbps`)
    return {
      label: `实测 ${val}`,
      highlight: true,
      tooltip: tipParts.join('；'),
    }
  }
  if (officialMbps > 0) {
    const val = officialMbps >= 10 ? `${Math.round(officialMbps)}M` : `${officialMbps.toFixed(1)}M`
    const perUser = sessions > 0 ? officialMbps / sessions : 0
    const tip =
      perUser > 0
        ? `VPN Gate 官方标称带宽 ${officialMbps.toFixed(1)} Mbps，当前 ${sessions} 人在线（人均约 ${perUser.toFixed(2)} Mbps）`
        : `VPN Gate 官方标称带宽 ${officialMbps.toFixed(1)} Mbps（每 5 分钟随列表自动更新）`
    return {
      label: `官方 ${val}`,
      highlight: false,
      tooltip: tip,
    }
  }
  return null
}

export function resolveCandidateLifetime(
  node: Pick<CandidateEntry, 'avg_life_seconds' | 'life_samples' | 'official_uptime_ms'>,
): CandidateMetricBadge | null {
  const avgSec = Number(node.avg_life_seconds || 0)
  const samples = Number(node.life_samples || 0)
  if (Number.isFinite(avgSec) && avgSec > 0 && samples > 0) {
    const shortText = formatShortDurationCN(avgSec)
    if (shortText) {
      return {
        label: `均寿 ${shortText}`,
        highlight: true,
        tooltip: `本机实测平均存活时长 ${formatDurationCN(avgSec)}（累计 ${samples} 次会话，优先参与评分）`,
      }
    }
  }
  const upMs = Number(node.official_uptime_ms || 0)
  if (Number.isFinite(upMs) && upMs > 0) {
    const upSec = Math.floor(upMs / 1000)
    const shortText = formatShortDurationCN(upSec)
    if (shortText) {
      return {
        label: `在线 ${shortText}`,
        highlight: false,
        tooltip: `VPN Gate 官方本次连续在线时长 ${formatDurationCN(upSec)}（每 5 分钟随列表自动更新）`,
      }
    }
  }
  return null
}
