import { reactive } from 'vue'
import {
  ApiError,
  humanizeErrorMessage,
  speedtestFingerprint,
  type CandidateEntry,
  type CountryAvailability,
  type FavoriteView,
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

interface DismissedSpeedMap {
  slot: Record<string, string>
  standby: Record<string, string>
  sharedStandby: Record<string, string>
  candidate: Record<string, string>
}

const DISMISSED_SPEED_KEY = 'aimili-gateway:dismissed-speedtests:v1'
const TOAST_AUTO_CLOSE_MS = 8000

function loadDismissedSpeeds(): DismissedSpeedMap {
  const empty: DismissedSpeedMap = { slot: {}, standby: {}, sharedStandby: {}, candidate: {} }
  if (typeof window === 'undefined' || !window.localStorage) return empty
  try {
    const raw = window.localStorage.getItem(DISMISSED_SPEED_KEY)
    if (!raw) return empty
    const parsed = JSON.parse(raw) as Partial<DismissedSpeedMap>
    return {
      slot: parsed.slot && typeof parsed.slot === 'object' ? parsed.slot : {},
      standby: parsed.standby && typeof parsed.standby === 'object' ? parsed.standby : {},
      sharedStandby: parsed.sharedStandby && typeof parsed.sharedStandby === 'object' ? parsed.sharedStandby : {},
      candidate: parsed.candidate && typeof parsed.candidate === 'object' ? parsed.candidate : {},
    }
  } catch {
    return empty
  }
}

function saveDismissedSpeeds(map: DismissedSpeedMap) {
  if (typeof window === 'undefined' || !window.localStorage) return
  try {
    window.localStorage.setItem(DISMISSED_SPEED_KEY, JSON.stringify(map))
  } catch {
    // Ignore storage quota errors
  }
}

interface GatewayState {
  authed: boolean
  authChecked: boolean
  username: string
  overview: OverviewPayload | null
  candidates: CandidateEntry[]
  countries: CountryAvailability[]
  favorites: FavoriteView[]
  subInfo: SubscriptionInfo | null
  sseConnected: boolean
  loadingOverview: boolean
  refreshingPool: boolean
  latencyHistory: Record<string, number[]>
  slotSpeedtests: Record<string, SpeedtestResult>
  standbySpeedtests: Record<string, SpeedtestResult>
  sharedStandbySpeedtests: Record<string, SpeedtestResult>
  candidateSpeedtests: Record<string, SpeedtestResult>
  dismissedSpeeds: DismissedSpeedMap
  notices: ToastNotice[]
}

const state = reactive<GatewayState>({
  authed: false,
  authChecked: false,
  username: '',
  overview: null,
  candidates: [],
  countries: [],
  favorites: [],
  subInfo: null,
  sseConnected: false,
  loadingOverview: false,
  refreshingPool: false,
  latencyHistory: {},
  slotSpeedtests: {},
  standbySpeedtests: {},
  sharedStandbySpeedtests: {},
  candidateSpeedtests: {},
  dismissedSpeeds: loadDismissedSpeeds(),
  notices: [],
})

let eventSource: EventSource | null = null
let noticeSeq = 1
let visibilityBound = false
let lastPoolRevision = 0
let syncingPoolSilent = false
const noticeTimers = new Map<number, ReturnType<typeof setTimeout>>()

async function syncPoolSilent(nextRev: number): Promise<void> {
  if (syncingPoolSilent || state.refreshingPool || !state.authed) return
  syncingPoolSilent = true
  try {
    const [cands, countries] = await Promise.all([
      v2Api.candidates(),
      v2Api.candidateCountries().catch(() => null),
    ])
    if (Array.isArray(cands)) state.candidates = cands
    if (Array.isArray(countries)) state.countries = countries
    lastPoolRevision = nextRev
  } catch {
    // Ignore transient background sync error
  } finally {
    syncingPoolSilent = false
  }
}

function dismissNotice(id: number) {
  const t = noticeTimers.get(id)
  if (t) {
    clearTimeout(t)
    noticeTimers.delete(id)
  }
  const idx = state.notices.findIndex((n) => n.id === id)
  if (idx >= 0) state.notices.splice(idx, 1)
}

function scheduleNoticeClose(id: number) {
  const prev = noticeTimers.get(id)
  if (prev) clearTimeout(prev)
  const timer = setTimeout(() => {
    dismissNotice(id)
  }, TOAST_AUTO_CLOSE_MS)
  noticeTimers.set(id, timer)
}

function pauseNotice(id: number) {
  const t = noticeTimers.get(id)
  if (t) {
    clearTimeout(t)
    noticeTimers.delete(id)
  }
}

function resumeNotice(id: number) {
  if (state.notices.some((n) => n.id === id)) {
    scheduleNoticeClose(id)
  }
}

function pushNotice(kind: ToastNotice['kind'], text: string) {
  const id = noticeSeq++
  const normalized = kind === 'error' ? humanizeErrorMessage(text) : text
  state.notices.push({ id, kind, text: normalized })
  // Keep at most 4 stacked notices to avoid obscuring the viewport
  while (state.notices.length > 4) {
    const oldest = state.notices[0]
    if (oldest) dismissNotice(oldest.id)
  }
  scheduleNoticeClose(id)
}

function dismissSpeedtest(scope: 'slot' | 'standby' | 'sharedStandby' | 'candidate', key: string, rec?: SpeedtestResult) {
  const fp = speedtestFingerprint(rec)
  if (!fp) return
  state.dismissedSpeeds[scope] = {
    ...state.dismissedSpeeds[scope],
    [key]: fp,
  }
  saveDismissedSpeeds(state.dismissedSpeeds)
}

function isSpeedtestVisible(scope: 'slot' | 'standby' | 'sharedStandby' | 'candidate', key: string, rec?: SpeedtestResult): boolean {
  if (!rec) return false
  const fp = speedtestFingerprint(rec)
  if (!fp) return false
  return state.dismissedSpeeds[scope][key] !== fp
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
  if (ov.slot_speedtests) {
    Object.assign(state.slotSpeedtests, ov.slot_speedtests)
  }
  if (ov.standby_speedtests) {
    Object.assign(state.standbySpeedtests, ov.standby_speedtests)
  }
  if (ov.shared_standby_speedtests) {
    Object.assign(state.sharedStandbySpeedtests, ov.shared_standby_speedtests)
  }
  if (ov.candidate_speedtests) {
    Object.assign(state.candidateSpeedtests, ov.candidate_speedtests)
  }
  const rev = ov.candidate_stats?.revision ?? 0
  if (rev > 0 && lastPoolRevision > 0 && rev !== lastPoolRevision) {
    void syncPoolSilent(rev)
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

async function loadFavorites(): Promise<void> {
  try {
    state.favorites = await v2Api.favorites()
  } catch {
    // Ignore transient failure
  }
}

async function loadAll(): Promise<void> {
  if (!state.authed) return
  state.loadingOverview = true
  try {
    const [ov, cands, countries, sub, favs] = await Promise.all([
      v2Api.overview(),
      v2Api.candidates(),
      v2Api.candidateCountries().catch(() => [] as CountryAvailability[]),
      v2Api.subscriptionInfo().catch(() => null),
      v2Api.favorites().catch(() => [] as FavoriteView[]),
    ])
    recordOverview(ov)
    state.candidates = Array.isArray(cands) ? cands : []
    state.countries = Array.isArray(countries) ? countries : []
    state.favorites = Array.isArray(favs) ? favs : []
    lastPoolRevision = ov.candidate_stats?.revision ?? 1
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

async function refreshPool(country?: string): Promise<number> {
  state.refreshingPool = true
  try {
    const res = await v2Api.refreshCandidates(country)
    state.candidates = Array.isArray(res.candidates) ? res.candidates : []
    if (Array.isArray(res.countries)) {
      state.countries = res.countries
    }
    const added = typeof res.added === 'number' ? res.added : 0
    if (country) {
      if (added > 0) {
        pushNotice('success', `已完成 ${country} 定向补充，入池 ${added} 条节点并已自动筛选展示`)
      } else {
        pushNotice('info', `${country} 本轮未探测到可拨号入池的在线节点（上游节点可能离线或握手超时）`)
      }
    } else {
      pushNotice('success', `节点池刷新完成，当前入库 ${res.count} 条候选节点`)
    }
    const ov = await v2Api.overview().catch(() => null)
    if (ov) {
      lastPoolRevision = ov.candidate_stats?.revision ?? lastPoolRevision
      recordOverview(ov)
    }
    return added
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '刷新候选节点池失败')
    return 0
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
    dismissNotice,
    pauseNotice,
    resumeNotice,
    dismissSpeedtest,
    isSpeedtestVisible,
    checkAuth,
    loadAll,
    loadFavorites,
    refreshPool,
    startSSE,
    stopSSE,
    logout,
    recordOverview,
  }
}
