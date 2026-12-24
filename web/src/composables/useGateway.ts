import { reactive } from 'vue'
import {
  ApiError,
  type CandidateEntry,
  type OverviewPayload,
  type SpeedtestResult,
  type SubscriptionInfo,
  v2Api,
} from '../api/v2'

export interface ToastNotice {
  id: number
  kind: 'success' | 'error' | 'info'
  text: string
}

interface GatewayState {
  authed: boolean
  authChecked: boolean
  username: string
  overview: OverviewPayload | null
  candidates: CandidateEntry[]
  subInfo: SubscriptionInfo | null
  sseConnected: boolean
  loadingOverview: boolean
  refreshingPool: boolean
  latencyHistory: Record<string, number[]>
  slotSpeedtests: Record<string, SpeedtestResult>
  candidateSpeedtests: Record<string, SpeedtestResult>
  notices: ToastNotice[]
}

const state = reactive<GatewayState>({
  authed: false,
  authChecked: false,
  username: '',
  overview: null,
  candidates: [],
  subInfo: null,
  sseConnected: false,
  loadingOverview: false,
  refreshingPool: false,
  latencyHistory: {},
  slotSpeedtests: {},
  candidateSpeedtests: {},
  notices: [],
})

let eventSource: EventSource | null = null
let noticeSeq = 1
let visibilityBound = false

function pushNotice(kind: ToastNotice['kind'], text: string) {
  const id = noticeSeq++
  state.notices.push({ id, kind, text })
  setTimeout(() => {
    const idx = state.notices.findIndex((n) => n.id === id)
    if (idx >= 0) state.notices.splice(idx, 1)
  }, 4200)
}

function recordOverview(ov: OverviewPayload) {
  state.overview = ov
  for (const sl of ov.router?.slots ?? []) {
    const ttfb = sl.active?.ttfb_ms ?? 0
    if (ttfb > 0) {
      const arr = state.latencyHistory[sl.slot_id] ?? []
      arr.push(ttfb)
      if (arr.length > 16) arr.shift()
      state.latencyHistory[sl.slot_id] = arr
    }
  }
}

function stopSSE() {
  if (eventSource) {
    eventSource.close()
    eventSource = null
  }
  state.sseConnected = false
}

function startSSE() {
  if (!state.authed || typeof EventSource === 'undefined') return
  if (typeof document !== 'undefined' && document.hidden) return
  stopSSE()

  const es = new EventSource('/api/v2/events', { withCredentials: true })
  eventSource = es

  es.onopen = () => {
    state.sseConnected = true
  }
  es.addEventListener('overview', (evt: MessageEvent) => {
    try {
      const payload = JSON.parse(String(evt.data)) as OverviewPayload
      recordOverview(payload)
      state.sseConnected = true
    } catch {
      // Ignore malformed frame
    }
  })
  es.onerror = () => {
    state.sseConnected = false
  }
}

function bindVisibilityPause() {
  if (visibilityBound || typeof document === 'undefined') return
  visibilityBound = true
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      stopSSE()
    } else if (state.authed) {
      startSSE()
    }
  })
}

async function checkAuth(): Promise<boolean> {
  try {
    const me = await v2Api.me()
    state.authed = true
    state.username = me.username || 'admin'
    state.authChecked = true
    bindVisibilityPause()
    return true
  } catch {
    state.authed = false
    state.username = ''
    state.authChecked = true
    stopSSE()
    return false
  }
}

async function loadAll(): Promise<void> {
  if (!state.authed) return
  state.loadingOverview = true
  try {
    const [ov, cands, sub] = await Promise.all([
      v2Api.overview(),
      v2Api.candidates(),
      v2Api.subscriptionInfo().catch(() => null),
    ])
    recordOverview(ov)
    state.candidates = Array.isArray(cands) ? cands : []
    if (sub) state.subInfo = sub
    startSSE()
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      state.authed = false
      stopSSE()
    } else {
      pushNotice('error', err instanceof Error ? err.message : '加载网关状态失败')
    }
  } finally {
    state.loadingOverview = false
  }
}

async function refreshPool(): Promise<void> {
  state.refreshingPool = true
  try {
    const res = await v2Api.refreshCandidates()
    state.candidates = Array.isArray(res.candidates) ? res.candidates : []
    pushNotice('success', `节点池刷新完成，当前入库 ${res.count} 个候选节点`)
    const ov = await v2Api.overview().catch(() => null)
    if (ov) recordOverview(ov)
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '刷新候选节点池失败')
  } finally {
    state.refreshingPool = false
  }
}

async function logout(): Promise<void> {
  try {
    await v2Api.logout()
  } catch {
    // ignore
  }
  stopSSE()
  state.authed = false
  state.username = ''
  state.overview = null
}

export function useGateway() {
  return {
    state,
    pushNotice,
    checkAuth,
    loadAll,
    refreshPool,
    startSSE,
    stopSSE,
    logout,
    recordOverview,
  }
}
