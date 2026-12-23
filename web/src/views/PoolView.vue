<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import {
  apiDownloadText,
  apiFetch,
  idempotencyHeaders,
  type CandidateCountryPayload,
  type ConnectionsPayload,
  type CountryRefreshPayload,
  type DedicatedStandbyPayload,
  type FavoriteListPayload,
  type FavoriteNodePayload,
  type PromoteStandbyPayload,
  type ProtocolMode,
  type ProtocolModePayload,
  type ProxyGroupPayload,
  type ProxyType,
  type SpeedtestPayload,
  type SubscriptionPayload,
} from '../api/client'
import AppIcon from '../components/AppIcon.vue'
import AppShell from '../components/AppShell.vue'
import FavoritesDialog from '../components/FavoritesDialog.vue'
import PoolFilters from '../components/PoolFilters.vue'
import PoolSummaryBar from '../components/PoolSummaryBar.vue'
import PoolTable, { type ToggleFavoriteTarget } from '../components/PoolTable.vue'
import QrCodeDialog from '../components/QrCodeDialog.vue'
import UiNotice from '../components/UiNotice.vue'
import { codeFromError, countryDisplayName, messageForCode, type NoticeKind, type UiNoticeData } from '../components/errorMessages'
import { poolStatusGroup, type PoolStatusGroup } from '../components/poolStatus'
import { qualityTier, qualityTooltip } from '../components/qualityScore'
import {
  formatDownloadSpeed,
  formatTtfb,
  speedDiagnosisLabel,
  ttfbTierClass,
} from '../components/speedtest'

const props = defineProps<{ protocol: 'vless' | 'socks5h' }>()
const groups = ref<ProxyGroupPayload[]>([])
const candidateCountries = ref<CandidateCountryPayload[]>([])
const refreshState = ref<CountryRefreshPayload | null>(null)
const country = ref('')
const supplementCountry = ref('')
const proxyType = ref<'' | ProxyType>('')
const status = ref<'' | PoolStatusGroup>('')
const sort = ref('residential_first')
const search = ref('')
const busy = ref('')
const busyRowIds = ref<string[]>([])
const speedtestRowIds = ref<string[]>([])
const speedtestStandbyIndices = ref<number[]>([])
const checkProgress = ref('')
const loading = ref(true)
const staleData = ref(false)
const lastSyncedAt = ref<number>(0)
const topNotice = ref<UiNoticeData | null>(null)
const refreshNotice = ref<UiNoticeData | null>(null)
const selectedCandidateID = ref('')
const refreshNoticeFingerprint = ref('')
const dedicatedStandbys = ref<DedicatedStandbyPayload[]>([])
const standbyBusy = ref(false)
const standbyManualIndex = ref<number | null>(null)
const standbyManualNotice = ref<UiNoticeData | null>(null)
const replacementOpen = ref(false)
const replacementMode = ref<'active' | 'standby'>('active')
const replacementTarget = ref('')
const replacementNotice = ref<UiNoticeData | null>(null)
const replacementCountry = ref('')
const replacementType = ref('')
const replacementSearch = ref('')
const qrModal = ref<{ title: string; subtitle: string; uri: string } | null>(null)
const favoritesOpen = ref(false)
const favoritesBusy = ref(false)
const favoritesList = ref<FavoriteNodePayload[]>([])
const favoritesMax = ref(100)
const promoteModal = ref<{ row: ProxyGroupPayload; standby: DedicatedStandbyPayload; swap: boolean } | null>(null)
const promoteNotice = ref<UiNoticeData | null>(null)

let refreshTimer: ReturnType<typeof setTimeout> | undefined
let standbyTimer: ReturnType<typeof setTimeout> | undefined
let noticeSequence = 0
let groupsSeq = 0
let pollFailureStreak = 0
let destroyed = false

const dismissedRefreshStorageKey = 'aimili-gateway:pool-refresh-notice-dismissed:v1'

const title = computed(() => props.protocol === 'vless' ? 'VPN 节点池' : 'SOCKS5H 代理池')
const description = computed(() => props.protocol === 'vless'
  ? '每个逻辑出口可独立使用 TCP/Vision、XHTTP/REALITY 或 Hysteria2；mixed/SOCKS5H 始终保持不变。'
  : '每个在线出口对应一个支持代理 DNS 的 SOCKS5H 地址。')

const countries = computed(() => {
  const officialNames = new Map(candidateCountries.value.map(item => [item.code.trim().toUpperCase(), countryDisplayName(item.code, [item])]))
  const merged = new Map<string, { code: string; name: string; count: number }>()
  for (const row of groups.value) {
    const code = row.countryCode.trim().toUpperCase()
    const current = merged.get(code)
    merged.set(code, {
      code,
      name: officialNames.get(code) || countryDisplayName(code, [{ code, name: row.countryName || code }]),
      count: (current?.count ?? 0) + 1,
    })
  }
  return [...merged.values()].sort((a, b) => a.code.localeCompare(b.code))
})

const officialCountries = computed(() =>
  candidateCountries.value
    .map(item => ({ code: item.code, name: countryDisplayName(item.code, [item]), count: item.candidateCount }))
    .sort((a, b) => a.code.localeCompare(b.code)),
)
const poolStats = computed(() => candidateCountries.value[0])

function runtimeRank(row: ProxyGroupPayload): number | null {
  if (row.egressSource === 'main' || row.id === 'agw-main') return 0
  const slot = row.slotNumber
  return typeof slot === 'number' && slot >= 0 ? slot + 1 : null
}

function matchesSearch(row: ProxyGroupPayload, keyword: string): boolean {
  if (!keyword) return true
  const haystack = [
    row.id,
    row.countryCode,
    row.countryName,
    countryDisplayName(row.countryCode, [{ code: row.countryCode, name: row.countryName || row.countryCode }]),
    row.exitIp,
    row.candidateIp,
  ]
    .filter(Boolean)
    .join(' ')
    .toLowerCase()
  return haystack.includes(keyword)
}

const rows = computed(() => {
  const kw = search.value.trim().toLowerCase()
  return groups.value
    .filter(row => {
      if (runtimeRank(row) !== null) return true
      return (
        (!country.value || row.countryCode === country.value)
        && (!proxyType.value || row.proxyType === proxyType.value)
        && (!status.value || poolStatusGroup(row.status) === status.value)
        && matchesSearch(row, kw)
      )
    })
    .sort((a, b) => {
      const leftRank = runtimeRank(a)
      const rightRank = runtimeRank(b)
      if (leftRank !== null || rightRank !== null) return (leftRank ?? 100) - (rightRank ?? 100)
      if (!!a.isFavorite !== !!b.isFavorite) return a.isFavorite ? -1 : 1
      if (sort.value === 'residential_first') {
        const resDiff = (a.proxyType === 'residential' ? 0 : 1) - (b.proxyType === 'residential' ? 0 : 1)
        if (resDiff !== 0) return resDiff
        const scoreDiff = (b.qualityScore ?? -1) - (a.qualityScore ?? -1)
        if (scoreDiff !== 0) return scoreDiff
      }
      if (sort.value === 'quality') {
        const scoreDiff = (b.qualityScore ?? -1) - (a.qualityScore ?? -1)
        if (scoreDiff !== 0) return scoreDiff
      }
      if (sort.value === 'country') return a.countryCode.localeCompare(b.countryCode)
      if (sort.value === 'updated') return (b.lastCheckedAt ?? '').localeCompare(a.lastCheckedAt ?? '')
      const left = (props.protocol === 'vless' ? a.vlessLatencyMs : a.socksLatencyMs) || a.candidateLatencyMs
      const right = (props.protocol === 'vless' ? b.vlessLatencyMs : b.socksLatencyMs) || b.candidateLatencyMs
      return (left || Number.MAX_SAFE_INTEGER) - (right || Number.MAX_SAFE_INTEGER)
    })
})

const standbyCandidateRows = computed(() => groups.value.filter(row => row.status === 'standby'))
const residentialCandidateCount = computed(() => standbyCandidateRows.value.filter(row => row.proxyType === 'residential').length)
const publicProxyCandidateCount = computed(() => standbyCandidateRows.value.filter(row => row.proxyType !== 'residential' && row.ipQuality === 'proxy').length)
const datacenterOnlyCandidateCount = computed(() => standbyCandidateRows.value.filter(row => row.proxyType !== 'residential' && row.ipQuality !== 'proxy').length)

const extraFavoriteCandidateRows = computed<FavoriteNodePayload[]>(() => {
  const existingStandby = rows.value.filter(row => runtimeRank(row) === null)
  const existingFavIds = new Set(existingStandby.map(row => row.favoriteId).filter(Boolean))
  const existingIPs = new Set(
    existingStandby.flatMap(row => [row.exitIp, row.candidateIp]).filter(Boolean),
  )
  const kw = search.value.trim().toLowerCase()
  return favoritesList.value
    .filter(fav => {
      if (existingFavIds.has(fav.id)) return false
      if ((fav.exit_ip && existingIPs.has(fav.exit_ip)) || (fav.ip && existingIPs.has(fav.ip))) return false
      const favCountry = (fav.country_short || '').trim().toUpperCase()
      if (country.value && favCountry !== country.value) return false
      const favType: ProxyType = fav.proxy_type === 'residential' ? 'residential' : 'datacenter'
      if (proxyType.value && favType !== proxyType.value) return false
      if (status.value === 'standby' || status.value === 'fault' || status.value === 'processing') return false
      if (status.value === 'ready' && !fav.online) return false
      if (kw) {
        const hay = [
          fav.id,
          fav.node_id,
          fav.ip,
          fav.exit_ip,
          favCountry,
          fav.country,
          countryDisplayName(favCountry, [{ code: favCountry, name: fav.country || favCountry }]),
          fav.note,
        ].filter(Boolean).join(' ').toLowerCase()
        if (!hay.includes(kw)) return false
      }
      return true
    })
    .sort((a, b) => {
      const onlineDiff = (a.online ? 0 : 1) - (b.online ? 0 : 1)
      if (onlineDiff !== 0) return onlineDiff
      const scoreDiff = (b.quality_score ?? -1) - (a.quality_score ?? -1)
      if (scoreDiff !== 0) return scoreDiff
      return (b.last_seen_at ?? 0) - (a.last_seen_at ?? 0)
    })
})
const runtimeExitRows = computed(() => groups.value.filter(row => runtimeRank(row) !== null))
const activeReadyCount = computed(() => runtimeExitRows.value.filter(row => row.status === 'ready').length)
const activeFaultCount = computed(() => runtimeExitRows.value.filter(row => poolStatusGroup(row.status) === 'fault').length)
const subscriptionReady = computed(() => groups.value.some(row => row.status === 'ready' && row.protocolState === 'ready' && row.subscriptionState === 'ready'))
const standbyTargetCount = computed(() => dedicatedStandbys.value.filter(row => row.status !== 'disabled').length)
const standbyReadyCount = computed(() => dedicatedStandbys.value.filter(row => row.status === 'ready').length)
const standbyManualCount = computed(() => dedicatedStandbys.value.filter(row => row.status === 'waiting_manual').length)
const standbyManualRow = computed(() => standbyManualIndex.value === null ? null : dedicatedStandbys.value.find(row => row.index === standbyManualIndex.value) ?? null)

const replacementCandidates = computed(() => {
  const kw = replacementSearch.value.trim().toLowerCase()
  return groups.value
    .filter(row =>
      row.status === 'standby'
      && (!replacementCountry.value || row.countryCode === replacementCountry.value)
      && (!replacementType.value || row.proxyType === replacementType.value)
      && matchesSearch(row, kw),
    )
    .sort((a, b) => {
      const favDiff = (a.isFavorite ? 0 : 1) - (b.isFavorite ? 0 : 1)
      if (favDiff !== 0) return favDiff
      const resDiff = (a.proxyType === 'residential' ? 0 : 1) - (b.proxyType === 'residential' ? 0 : 1)
      if (resDiff !== 0) return resDiff
      const scoreDiff = (b.qualityScore ?? -1) - (a.qualityScore ?? -1)
      if (scoreDiff !== 0) return scoreDiff
      return (a.candidateLatencyMs || Number.MAX_SAFE_INTEGER) - (b.candidateLatencyMs || Number.MAX_SAFE_INTEGER)
    })
})
const replacementTargetRow = computed(() => groups.value.find(row => row.id === replacementTarget.value) ?? null)
const replacementTargetLabel = (row: ProxyGroupPayload | null) =>
  row ? (row.egressSource === 'main' || row.id === 'agw-main' ? '主连接' : `出口位 ${row.slotNumber ?? '当前'}`) : '当前出口位'
const replacementDialogTitle = computed(() =>
  replacementMode.value === 'standby'
    ? `更换专属热备用 · ${replacementTargetLabel(replacementTargetRow.value)}`
    : `替换运行出口 · ${replacementTargetLabel(replacementTargetRow.value)}`,
)
const standbyTargetLabel = (row: DedicatedStandbyPayload) =>
  row.target === 'main' ? '主连接' : /^slot:\d+$/.test(row.target) ? `出口位 ${Number(row.target.split(':')[1]) + 1}` : '未启用'
const proxyTypeLabel = (row: ProxyGroupPayload) =>
  row.proxyType === 'residential' ? '住宅' : row.ipQuality === 'proxy' ? '公开代理' : '机房'
const standbyCandidateLabel = (row: ProxyGroupPayload) => {
  const scorePart = row.qualityScore && row.qualityScore > 0 ? ` · ${Math.round(row.qualityScore)}分` : ''
  const protoPart = row.proto ? ` · ${row.proto.toUpperCase()}` : ''
  return `${row.isFavorite ? '★ ' : ''}${countryDisplayName(row.countryCode, [{ code: row.countryCode, name: row.countryName || row.countryCode }])} · ${proxyTypeLabel(row)}${scorePart}${protoPart} · ${row.exitIp || row.candidateIp || '尚无出口 IP'}${row.candidateLatencyMs ? ` · ${row.candidateLatencyMs} ms` : ''}`
}
const standbySummaryState = (row: DedicatedStandbyPayload) =>
  ({ disabled: '未启用', preparing: '正在准备', ready: '已就绪', degraded: '检查异常', waiting_manual: '等待人工处理', retry_wait: '等待重试' } as Record<string, string>)[row.status] || '尚无状态'
const standbySummaryMeta = (row: DedicatedStandbyPayload) => {
  const scorePart = row.quality_score && row.quality_score > 0 ? ` · ${Math.round(row.quality_score)}分` : ''
  const protoPart = row.proto ? ` ${row.proto.toUpperCase()}` : ''
  return `${standbyTargetLabel(row)} · ${standbySummaryState(row)} · ${row.egress_ok ? '真实出口有效' : '真实出口未就绪'}${row.exit_ip || row.candidate_ip ? ` · ${row.exit_ip || row.candidate_ip}` : ''}${scorePart}${protoPart}`
}
const lastSyncedLabel = computed(() => {
  if (!lastSyncedAt.value) return '刚刚同步'
  return new Intl.DateTimeFormat('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' }).format(new Date(lastSyncedAt.value))
})
const officialCandidateTotal = computed(() =>
  poolStats.value?.officialCandidateTotal ?? candidateCountries.value.reduce((sum, item) => sum + item.candidateCount, 0),
)

function makeNotice(kind: NoticeKind, titleText: string, message = ''): UiNoticeData {
  noticeSequence += 1
  return { id: `notice-${noticeSequence}`, kind, title: titleText, message }
}

function localizedError(error: unknown, fallback: string): string {
  return messageForCode(codeFromError(error), fallback)
}

function localizedProtocolError(error: unknown, row: ProxyGroupPayload): string {
  const code = codeFromError(error)
  if (code === 'repair_required' && row.lastErrorCode) return messageForCode(row.lastErrorCode, '协议状态需要修复，请同步状态后重试。')
  return messageForCode(code, '公网协议切换失败，请同步状态后重试。')
}

function refreshCountryName(code = supplementCountry.value): string {
  if (code.trim().toUpperCase() === 'ALL') return '所有国家'
  return countryDisplayName(code, candidateCountries.value)
}

function setRowBusy(id: string, active: boolean): void {
  if (active) {
    if (!busyRowIds.value.includes(id)) busyRowIds.value = [...busyRowIds.value, id]
  } else {
    busyRowIds.value = busyRowIds.value.filter(item => item !== id)
  }
}

function setSpeedtestRowBusy(id: string, active: boolean): void {
  if (active) {
    if (!speedtestRowIds.value.includes(id)) speedtestRowIds.value = [...speedtestRowIds.value, id]
  } else {
    speedtestRowIds.value = speedtestRowIds.value.filter(item => item !== id)
  }
}

function setSpeedtestStandbyBusy(index: number, active: boolean): void {
  if (active) {
    if (!speedtestStandbyIndices.value.includes(index)) speedtestStandbyIndices.value = [...speedtestStandbyIndices.value, index]
  } else {
    speedtestStandbyIndices.value = speedtestStandbyIndices.value.filter(item => item !== index)
  }
}

function isDocumentHidden(): boolean {
  return typeof document !== 'undefined' && document.visibilityState === 'hidden'
}

function nextPollDelayMs(): number {
  if (pollFailureStreak > 0) {
    return Math.min(30_000, 5_000 * 2 ** (pollFailureStreak - 1))
  }
  const hasStartingExit = runtimeExitRows.value.some(row => row.status === 'provisioning')
  if (refreshState.value?.state === 'running' || hasStartingExit) {
    return 4_000
  }
  return 15_000
}

function onVisibilityChange(): void {
  if (destroyed) return
  if (isDocumentHidden()) {
    if (standbyTimer !== undefined) {
      clearTimeout(standbyTimer)
      standbyTimer = undefined
    }
    return
  }
  void pollDedicatedStandbys()
}

function onWindowKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && replacementOpen.value) {
    closeReplacement()
  }
}

onMounted(() => {
  void loadInitial()
  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', onVisibilityChange)
  }
  if (typeof window !== 'undefined') {
    window.addEventListener('keydown', onWindowKeydown)
  }
})

onBeforeUnmount(() => {
  destroyed = true
  if (refreshTimer !== undefined) clearTimeout(refreshTimer)
  if (standbyTimer !== undefined) clearTimeout(standbyTimer)
  if (typeof document !== 'undefined') {
    document.removeEventListener('visibilitychange', onVisibilityChange)
  }
  if (typeof window !== 'undefined') {
    window.removeEventListener('keydown', onWindowKeydown)
  }
})

async function loadInitial(): Promise<void> {
  await Promise.all([loadGroups(), loadCatalog(), readRefreshStatus(), loadDedicatedStandbys(), loadFavorites()])
  scheduleStandbyPoll()
}

async function loadFavorites(): Promise<void> {
  try {
    const result = await apiFetch<FavoriteListPayload>('/api/v1/favorites')
    favoritesList.value = Array.isArray(result?.items) ? result.items : []
    if (typeof result?.max_items === 'number' && result.max_items > 0) {
      favoritesMax.value = result.max_items
    }
  } catch {
    // 旧版或测试环境未实现收藏接口时静默兼容
  }
}

async function toggleFavorite(target: ToggleFavoriteTarget): Promise<void> {
  if (favoritesBusy.value) return
  favoritesBusy.value = true
  try {
    if (target.isFavorite && target.favoriteId) {
      await apiFetch(`/api/v1/favorites/${target.favoriteId}`, { method: 'DELETE' })
      topNotice.value = makeNotice('info', '已取消收藏', '该节点不再享有刷新优先探测与热备占位。')
    } else {
      await apiFetch('/api/v1/favorites', {
        method: 'POST',
        body: JSON.stringify({
          node_id: target.nodeId || undefined,
          ip: target.ip || undefined,
          exit_ip: target.exitIp || undefined,
          country_short: target.countryCode || undefined,
          country: target.countryName || undefined,
          proxy_type: target.proxyType || undefined,
          ip_quality: target.ipQuality || undefined,
        }),
      })
      topNotice.value = makeNotice('success', '已收藏节点', '下次刷新出现该节点时将优先探测、保留并优先用于热备与选路。')
    }
    await Promise.all([loadGroups(false), loadDedicatedStandbys(true), loadFavorites()])
  } catch (error) {
    topNotice.value = makeNotice('error', '收藏操作失败', localizedError(error, '收藏状态未能保存，请稍后重试。'))
  } finally {
    favoritesBusy.value = false
  }
}

async function saveFavoriteNote(id: string, note: string): Promise<void> {
  if (favoritesBusy.value) return
  favoritesBusy.value = true
  try {
    await apiFetch(`/api/v1/favorites/${id}`, {
      method: 'PATCH',
      body: JSON.stringify({ note }),
    })
    await Promise.all([loadFavorites(), loadGroups(false), loadDedicatedStandbys(true)])
  } catch (error) {
    topNotice.value = makeNotice('error', '备注保存失败', localizedError(error, '备注未能保存，请稍后重试。'))
  } finally {
    favoritesBusy.value = false
  }
}

async function removeFavorite(id: string): Promise<void> {
  if (favoritesBusy.value) return
  favoritesBusy.value = true
  try {
    await apiFetch(`/api/v1/favorites/${id}`, { method: 'DELETE' })
    await Promise.all([loadFavorites(), loadGroups(false), loadDedicatedStandbys(true)])
  } catch (error) {
    topNotice.value = makeNotice('error', '取消收藏失败', localizedError(error, '请稍后重试。'))
  } finally {
    favoritesBusy.value = false
  }
}

function openStandbyPromote(row: ProxyGroupPayload, standby: DedicatedStandbyPayload): void {
  if (busy.value || standbyBusy.value) return
  promoteNotice.value = null
  promoteModal.value = {
    row,
    standby,
    swap: row.status === 'ready',
  }
}

function closeStandbyPromote(): void {
  if (standbyBusy.value) return
  promoteModal.value = null
  promoteNotice.value = null
}

async function confirmStandbyPromote(): Promise<void> {
  const modal = promoteModal.value
  if (!modal || standbyBusy.value || busy.value) return
  standbyBusy.value = true
  promoteNotice.value = makeNotice('progress', '正在复检并切换至专属热备', '将先复测热备真实出口；若失败则自动保留原健康出口。')
  try {
    const result = await apiFetch<PromoteStandbyPayload>(`/api/v1/settings/aimilivpn/standbys/${modal.standby.index}/promote`, {
      method: 'POST',
      body: JSON.stringify({ swap: modal.swap && modal.row.status === 'ready' }),
    })
    promoteModal.value = null
    promoteNotice.value = null
    const label = replacementTargetLabel(modal.row)
    topNotice.value = makeNotice(
      'success',
      result.swapped ? `${label}已与专属热备互换` : `${label}已提前切换至专属热备`,
      result.swapped
        ? `当前出口 IP 已切换为 ${result.exit_ip || '已验证出口'}，原健康节点已零拨号转入热备位。`
        : `当前出口 IP 已切换为 ${result.exit_ip || '已验证出口'}，旧连接排空后后台将自动补齐新热备。`,
    )
    await Promise.all([loadGroups(false), loadDedicatedStandbys(true), loadFavorites()])
  } catch (error) {
    promoteNotice.value = makeNotice('error', '提前切换失败', localizedError(error, '热备切换未通过验证，原健康出口保持不变。'))
    await Promise.all([loadGroups(false), loadDedicatedStandbys(true)])
  } finally {
    standbyBusy.value = false
  }
}

async function loadDedicatedStandbys(preserveCurrent = false): Promise<void> {
  try {
    const result = await apiFetch<DedicatedStandbyPayload[]>('/api/v1/settings/aimilivpn/standbys')
    dedicatedStandbys.value = Array.isArray(result) ? result : []
    pollFailureStreak = 0
    staleData.value = false
  } catch {
    if (!preserveCurrent) dedicatedStandbys.value = []
    else {
      pollFailureStreak = Math.min(pollFailureStreak + 1, 4)
      staleData.value = true
    }
  }
}

function scheduleStandbyPoll(): void {
  if (destroyed || isDocumentHidden()) return
  if (standbyTimer !== undefined) clearTimeout(standbyTimer)
  standbyTimer = setTimeout(pollDedicatedStandbys, nextPollDelayMs())
}

async function pollDedicatedStandbys(): Promise<void> {
  standbyTimer = undefined
  if (destroyed || isDocumentHidden()) return
  if (!standbyBusy.value && busy.value === '' && busyRowIds.value.length === 0) {
    // 后台轮询同时刷新专属热备与运行出口列表，避免启动/恢复完成后页面停留在旧的故障快照上
    await Promise.all([loadDedicatedStandbys(true), loadGroups(false)])
  }
  scheduleStandbyPoll()
}

async function assignDedicatedStandby(index: number, candidateId: string): Promise<boolean> {
  if (standbyBusy.value || busy.value) return false
  standbyBusy.value = true
  standbyManualNotice.value = makeNotice('progress', '正在验证备用候选', '正在隔离隧道拨号并检测真实出口，原健康备用不受影响。')
  try {
    await apiFetch(`/api/v1/settings/aimilivpn/standbys/${index}/assign`, { method: 'POST', body: JSON.stringify({ candidateId }) })
    topNotice.value = makeNotice('success', `备用 ${index + 1} 已重新验证`, '备用节点已通过真实出口检测。')
    return true
  } catch (error) {
    standbyManualNotice.value = makeNotice('error', '备用节点设置失败', localizedError(error, '该候选没有通过真实出口检测。'))
    return false
  } finally {
    await Promise.all([loadDedicatedStandbys(true), loadGroups(false)])
    standbyBusy.value = false
  }
}

async function retryDedicatedStandby(index: number): Promise<void> {
  if (standbyBusy.value || busy.value) return
  standbyBusy.value = true
  try {
    await apiFetch(`/api/v1/settings/aimilivpn/standbys/${index}/retry`, { method: 'POST', body: '{}' })
    topNotice.value = makeNotice('success', '已重新开始恢复', '后台按恢复策略验证候选，页面将持续更新备用状态。')
    standbyManualNotice.value = topNotice.value
  } catch (error) {
    standbyManualNotice.value = makeNotice('error', '重试未开始', localizedError(error, '请稍后重试并查看恢复日志。'))
  } finally {
    await loadDedicatedStandbys(true)
    standbyBusy.value = false
  }
}

function openActiveReplacement(row: ProxyGroupPayload): void {
  if (standbyBusy.value || busy.value) return
  standbyManualIndex.value = null
  selectedCandidateID.value = ''
  standbyManualNotice.value = null
  replacementOpen.value = true
  replacementMode.value = 'active'
  replacementTarget.value = row.id
  replacementNotice.value = null
  replacementCountry.value = country.value
  replacementType.value = proxyType.value
  replacementSearch.value = ''
}

function openStandbyManual(row: ProxyGroupPayload): void {
  if (standbyBusy.value || busy.value) return
  const target = row.egressSource === 'main' || row.id === 'agw-main' ? 'main' : `slot:${(row.slotNumber ?? 0) - 1}`
  const standby = dedicatedStandbys.value.find(item => item.target === target && item.status !== 'disabled')
  if (!standby) {
    openActiveReplacement(row)
    return
  }
  standbyManualIndex.value = standby.index
  selectedCandidateID.value = ''
  standbyManualNotice.value = null
  replacementOpen.value = true
  replacementMode.value = 'standby'
  replacementTarget.value = row.id
  replacementNotice.value = null
  replacementCountry.value = country.value
  replacementType.value = proxyType.value
  replacementSearch.value = ''
}

async function confirmReplacement(): Promise<void> {
  const target = replacementTargetRow.value
  const candidate = replacementCandidates.value.find(row => row.id === selectedCandidateID.value)
  if (replacementMode.value !== 'active' || busy.value || standbyBusy.value || !target || !candidate) return
  busy.value = `replace-${candidate.id}`
  replacementNotice.value = makeNotice('progress', '正在先建后拆替换运行出口', '将保留当前端口与入站；新候选验证失败时保留原健康出口。')
  try {
    await apiFetch(`/api/v1/proxy-groups/${candidate.id}/replace`, {
      method: 'POST',
      headers: idempotencyHeaders(),
      body: JSON.stringify({ targetGroupId: target.id }),
    })
    busy.value = ''
    closeReplacement()
    topNotice.value = makeNotice('success', target.egressSource === 'main' ? '主连接替换成功' : '出口位替换成功', '端口与入站保持不变。')
    await Promise.all([loadGroups(false), loadDedicatedStandbys(true)])
  } catch (error) {
    replacementNotice.value = makeNotice('error', '出口替换失败', localizedError(error, '出口替换失败，请重试或选择其他候选。'))
    await loadGroups(false)
  } finally {
    busy.value = ''
  }
}

async function confirmStandbyManual(): Promise<void> {
  if (standbyManualIndex.value === null || !replacementCandidates.value.some(row => row.id === selectedCandidateID.value)) return
  const ok = await assignDedicatedStandby(standbyManualIndex.value, selectedCandidateID.value)
  if (ok) closeReplacement()
}

async function loadGroups(showLoading = true): Promise<void> {
  if (showLoading) loading.value = true
  const seq = ++groupsSeq
  try {
    const loaded = await apiFetch<ProxyGroupPayload[]>('/api/v1/proxy-groups')
    if (seq !== groupsSeq) return
    groups.value = loaded
    staleData.value = false
    lastSyncedAt.value = Date.now()
    pollFailureStreak = 0
  } catch (error) {
    if (seq !== groupsSeq) return
    const hadData = groups.value.length > 0
    if (hadData) staleData.value = true
    const code = codeFromError(error)
    const noticeTitle = code === 'unauthorized' ? '登录会话已失效' : '代理池读取失败'
    const message = localizedError(
      error,
      hadData
        ? '本次刷新失败，页面保留上一次已验证的出口状态。'
        : '暂时无法读取代理池，在线代理状态未被修改；请稍后重试。',
    )
    topNotice.value = makeNotice('error', noticeTitle, message)
  } finally {
    if (showLoading) loading.value = false
  }
}

async function loadCatalog(): Promise<void> {
  try {
    candidateCountries.value = await apiFetch<CandidateCountryPayload[]>('/api/v1/settings/aimilivpn/countries')
  } catch (error) {
    if (candidateCountries.value.length === 0) {
      topNotice.value = makeNotice('error', '候选目录读取失败', localizedError(error, '暂时无法读取候选国家目录；在线代理状态未被修改。'))
    }
  }
}

async function readRefreshStatus(): Promise<void> {
  try {
    refreshState.value = await apiFetch<CountryRefreshPayload>('/api/v1/settings/aimilivpn/refresh')
    showRefreshNotice(refreshState.value)
    if (refreshState.value.state === 'running') scheduleRefreshPoll()
  } catch { /* 代理池仍可独立使用 */ }
}

function scheduleRefreshPoll(): void {
  if (destroyed) return
  if (refreshTimer !== undefined) clearTimeout(refreshTimer)
  refreshTimer = setTimeout(pollRefreshStatus, 2_000)
}

async function pollRefreshStatus(): Promise<void> {
  refreshTimer = undefined
  if (destroyed) return
  try {
    const current = await apiFetch<CountryRefreshPayload>('/api/v1/settings/aimilivpn/refresh')
    refreshState.value = current
    showRefreshNotice(current)
    if (current.state === 'running') {
      scheduleRefreshPoll()
    } else if (current.state === 'completed') {
      await Promise.all([loadGroups(false), loadCatalog()])
    }
  } catch {
    refreshNotice.value = makeNotice('error', '刷新状态读取失败', '暂时无法读取节点刷新状态。')
  }
}

async function refreshCountry(): Promise<void> {
  if (!supplementCountry.value) {
    refreshNoticeFingerprint.value = ''
    refreshNotice.value = makeNotice('info', '请选择国家', '请先选择要刷新的国家。')
    return
  }
  const displayName = refreshCountryName()
  busy.value = 'country-refresh'
  refreshNoticeFingerprint.value = ''
  refreshNotice.value = makeNotice('progress', `${displayName}刷新已开始`, '当前在线代理不会中断。')
  try {
    refreshState.value = await apiFetch<CountryRefreshPayload>('/api/v1/settings/aimilivpn/refresh', {
      method: 'POST',
      headers: idempotencyHeaders(),
      body: JSON.stringify({ country: supplementCountry.value }),
    })
    showRefreshNotice(refreshState.value)
    if (refreshState.value.state === 'running') scheduleRefreshPoll()
  } catch (error) {
    refreshNoticeFingerprint.value = ''
    refreshNotice.value = makeNotice('error', `${displayName}刷新失败`, localizedError(error, '国家节点刷新失败，请稍后重试。'))
  } finally {
    busy.value = ''
  }
}

async function copyAddress(row: ProxyGroupPayload): Promise<void> {
  setRowBusy(row.id, true)
  topNotice.value = null
  try {
    const value = await apiFetch<ConnectionsPayload>(`/api/v1/proxy-groups/${row.id}/connections`)
    const address = props.protocol === 'vless' ? value.publicUri : value.socks5hUri
    if (!address) throw new Error(value.vlessError || 'protocol_not_ready')
    await navigator.clipboard.writeText(address)
    topNotice.value = makeNotice('success', '地址已复制', '连接秘密不会保存在浏览器存储中。')
  } catch (error) {
    topNotice.value = makeNotice('error', '复制失败', localizedError(error, '暂时无法复制地址。'))
  } finally {
    setRowBusy(row.id, false)
  }
}

async function openQrDialog(row: ProxyGroupPayload): Promise<void> {
  setRowBusy(row.id, true)
  topNotice.value = null
  try {
    const value = await apiFetch<ConnectionsPayload>(`/api/v1/proxy-groups/${row.id}/connections`)
    const address = props.protocol === 'vless' ? value.publicUri : value.socks5hUri
    if (!address) throw new Error(value.vlessError || 'protocol_not_ready')
    const label = row.egressSource === 'main' || row.id === 'agw-main' ? '主连接' : `出口位 ${row.slotNumber ?? ''}`
    const cName = countryDisplayName(row.countryCode, [{ code: row.countryCode, name: row.countryName || row.countryCode }])
    qrModal.value = {
      title: `${label} · ${cName}`,
      subtitle: `${props.protocol === 'vless' ? `端口 ${row.publicPort ?? row.vlessPort}` : `SOCKS5H ${row.mixedPort}`} · ${row.exitIp || row.candidateIp || ''}`,
      uri: address,
    }
  } catch (error) {
    topNotice.value = makeNotice('error', '二维码生成失败', localizedError(error, '暂时无法读取该节点连接信息。'))
  } finally {
    setRowBusy(row.id, false)
  }
}

async function copyAll(): Promise<void> {
  busy.value = 'copy-all'
  topNotice.value = null
  try {
    const text = (await apiDownloadText(exportPath())).replace(/\s+$/u, '')
    if (!text) {
      topNotice.value = makeNotice('info', '当前没有可用地址', '当前筛选结果中没有可复制的地址。')
      return
    }
    await navigator.clipboard.writeText(text)
    topNotice.value = makeNotice('success', '节点列表已复制', `已复制 ${text.split('\n').length} 条当前筛选结果。`)
  } catch (error) {
    topNotice.value = makeNotice('error', '批量复制失败', localizedError(error, '暂时无法复制节点列表。'))
  } finally {
    busy.value = ''
  }
}

async function copySubscription(): Promise<void> {
  busy.value = 'copy-subscription'
  topNotice.value = null
  try {
    const value = await apiFetch<SubscriptionPayload>('/api/v1/proxy-groups/subscription')
    if (!value.url) {
      topNotice.value = makeNotice('info', '没有可用订阅', '当前没有可用的节点订阅。')
      return
    }
    await navigator.clipboard.writeText(value.url)
    topNotice.value = makeNotice('success', '节点订阅已复制', `包含 ${value.inboundCount} 个独立节点。`)
  } catch (error) {
    topNotice.value = makeNotice('error', '订阅复制失败', localizedError(error, '暂时无法复制节点订阅。'))
  } finally {
    busy.value = ''
  }
}

async function exportRows(): Promise<void> {
  busy.value = 'export'
  topNotice.value = null
  try {
    const text = await apiDownloadText(exportPath())
    if (typeof URL.createObjectURL === 'function') {
      const url = URL.createObjectURL(new Blob([text], { type: 'text/plain;charset=utf-8' }))
      const link = document.createElement('a')
      link.href = url
      link.download = `aimili-${props.protocol}.txt`
      link.click()
      URL.revokeObjectURL(url)
    }
    topNotice.value = makeNotice('success', '导出完成', `已导出 ${rows.value.filter(row => row.status === 'ready').length} 条可用地址。`)
  } catch (error) {
    topNotice.value = makeNotice('error', '导出失败', localizedError(error, '暂时无法导出地址。'))
  } finally {
    busy.value = ''
  }
}

function exportPath(): string {
  const query = new URLSearchParams({ protocol: props.protocol })
  if (country.value) query.set('country', country.value)
  if (proxyType.value) query.set('proxyType', proxyType.value)
  if (status.value === 'standby' || status.value === 'ready') query.set('status', status.value)
  return `/api/v1/proxy-groups/export?${query}`
}

async function refreshAllCountries(): Promise<void> {
  busy.value = 'all-country-refresh'
  refreshNoticeFingerprint.value = ''
  refreshNotice.value = makeNotice('progress', '所有国家刷新已开始', '系统会逐个检测候选，当前在线代理不会中断。')
  try {
    refreshState.value = await apiFetch<CountryRefreshPayload>('/api/v1/settings/aimilivpn/refresh', {
      method: 'POST',
      headers: idempotencyHeaders(),
      body: JSON.stringify({ country: 'ALL' }),
    })
    showRefreshNotice(refreshState.value)
    if (refreshState.value.state === 'running') scheduleRefreshPoll()
  } catch (error) {
    refreshNoticeFingerprint.value = ''
    refreshNotice.value = makeNotice('error', '所有国家刷新失败', localizedError(error, '全部国家节点刷新失败，请稍后重试。'))
  } finally {
    busy.value = ''
  }
}

function closeReplacement(): void {
  if (standbyBusy.value || busy.value.startsWith('replace-')) return
  replacementOpen.value = false
  selectedCandidateID.value = ''
  replacementTarget.value = ''
  replacementNotice.value = null
  standbyManualIndex.value = null
  standbyManualNotice.value = null
  replacementSearch.value = ''
}

async function switchProtocol(row: ProxyGroupPayload, protocolMode: ProtocolMode): Promise<void> {
  if (protocolMode === row.protocolMode) return
  setRowBusy(row.id, true)
  topNotice.value = makeNotice('progress', '正在切换公网协议', '切换期间 mixed/SOCKS5H 保持不变。')
  try {
    await apiFetch<ProtocolModePayload>(`/api/v1/proxy-groups/${row.id}/protocol-mode`, {
      method: 'PUT',
      headers: idempotencyHeaders(),
      body: JSON.stringify({ protocolMode }),
    })
    topNotice.value = makeNotice('success', '公网协议切换成功', 'mixed/SOCKS5H 未变化。')
    await loadGroups(false)
  } catch (error) {
    await loadGroups(false)
    const current = groups.value.find(item => item.id === row.id) ?? row
    const code = codeFromError(error)
    topNotice.value = code === 'operation_busy' || code === 'maintenance_busy'
      ? makeNotice('info', '协议未更改', localizedProtocolError(error, current))
      : makeNotice('error', '协议切换失败，已请求恢复旧协议', localizedProtocolError(error, current))
  } finally {
    setRowBusy(row.id, false)
  }
}

async function checkRow(row: ProxyGroupPayload): Promise<void> {
  const subject = row.egressSource === 'main' ? '主连接' : row.slotNumber ? `出口 ${row.slotNumber}` : `${row.countryName || row.countryCode}出口`
  setRowBusy(row.id, true)
  topNotice.value = makeNotice('progress', `正在检测${subject}`, '正在核对节点隧道、真实出口和代理链路；后台确认节点失效后优先由专属热备用接替，备用不可用时按恢复策略重试，超出预算后提示人工处理。')
  try {
    const path = row.egressSource === 'main' ? '/api/v1/proxy-groups/agw-main/check' : `/api/v1/proxy-groups/${row.id}/check`
    const result = await apiFetch<ProxyGroupPayload>(path, { method: 'POST', ...(row.egressSource === 'main' ? { headers: idempotencyHeaders() } : {}) })
    topNotice.value = result.autoRepairPerformed
      ? makeNotice('success', `${subject} 自动修复成功`, '已由专属热备用接替，并重新验证真实出口和代理链路。')
      : makeNotice('success', `${subject} 本机检测成功`, '真实出口、SOCKS5H 和 VPS 本机代理链路正常；公网防火墙、客户端网络及客户端测速目标需另外验证。本次没有更换节点。')
    await loadGroups(false)
  } catch (error) {
    await loadGroups(false)
    const code = codeFromError(error)
    const repairResult = ['no_same_country_candidate', 'replacement_failed'].includes(code)
    const alreadyAttempted = ['manual_repair_required', 'manual_replacement_required'].includes(code)
    topNotice.value = makeNotice(
      'error',
      repairResult ? `${subject} 自动修复未成功` : alreadyAttempted ? `${subject} 等待人工更换` : `${subject} 检测失败`,
      localizedError(error, '节点检测失败，当前代理数据面保持不变，请稍后重试。'),
    )
  } finally {
    setRowBusy(row.id, false)
  }
}

async function speedtestRow(row: ProxyGroupPayload): Promise<void> {
  const subject = row.egressSource === 'main' ? '主连接' : row.slotNumber ? `出口 ${row.slotNumber}` : `${row.countryName || row.countryCode}出口`
  setRowBusy(row.id, true)
  setSpeedtestRowBusy(row.id, true)
  topNotice.value = makeNotice('progress', `正在对${subject}执行实机测速`, '通过服务端流式下载 1.5 MB 样本测量首包延迟 (TTFB)、下载速度与近 15 分钟 DNS 状态，不会中断已有连接。')
  try {
    const result = await apiFetch<SpeedtestPayload>(`/api/v1/proxy-groups/${row.id}/speedtest`, { method: 'POST', body: '{}' })
    const diagText = speedDiagnosisLabel(result.diagnosis) || '已测'
    const dnsText = result.dns_timeouts_15m > 0 ? ` · 近15分钟 DNS 超时 ${result.dns_timeouts_15m} 次` : ''
    const cacheText = result.cached ? '（15秒缓存）' : ''
    if (result.speedtest_ok) {
      topNotice.value = makeNotice(
        result.diagnosis === 'congested' ? 'error' : result.diagnosis === 'slow' ? 'info' : 'success',
        `${subject}实机测速完成 · ${diagText}${cacheText}`,
        `首包延迟 TTFB ${formatTtfb(result.ttfb_ms)} · 下载速度 ${formatDownloadSpeed(result.download_bps)}${dnsText}（服务端实测：VPS → 出口隧道）`,
      )
    } else {
      topNotice.value = makeNotice(
        'error',
        `${subject}实机测速超时或拥堵${cacheText}`,
        `本次流式测速未能完成（${result.error || 'timeout'}）${dnsText}；建议对比专属热备或更换节点。`,
      )
    }
    await loadGroups(false)
  } catch (error) {
    topNotice.value = makeNotice('error', `${subject}测速未能执行`, localizedError(error, '实机测速未能执行，请稍后重试。'))
  } finally {
    setSpeedtestRowBusy(row.id, false)
    setRowBusy(row.id, false)
  }
}

async function speedtestStandby(row: ProxyGroupPayload, standby: DedicatedStandbyPayload): Promise<void> {
  const subject = `${replacementTargetLabel(row)}专属热备`
  setSpeedtestStandbyBusy(standby.index, true)
  topNotice.value = makeNotice('progress', `正在对${subject}执行实机测速`, '通过热备隧道流式下载 1.5 MB 样本评估真实速度，不影响当前运行出口。')
  try {
    const result = await apiFetch<SpeedtestPayload>(`/api/v1/settings/aimilivpn/standbys/${standby.index}/speedtest`, { method: 'POST', body: '{}' })
    const diagText = speedDiagnosisLabel(result.diagnosis) || '已测'
    const dnsText = result.dns_timeouts_15m > 0 ? ` · 近15分钟 DNS 超时 ${result.dns_timeouts_15m} 次` : ''
    const cacheText = result.cached ? '（15秒缓存）' : ''
    if (result.speedtest_ok) {
      topNotice.value = makeNotice(
        result.diagnosis === 'congested' ? 'error' : result.diagnosis === 'slow' ? 'info' : 'success',
        `${subject}实机测速完成 · ${diagText}${cacheText}`,
        `首包延迟 TTFB ${formatTtfb(result.ttfb_ms)} · 下载速度 ${formatDownloadSpeed(result.download_bps)}${dnsText}`,
      )
    } else {
      topNotice.value = makeNotice(
        'error',
        `${subject}实机测速超时或拥堵${cacheText}`,
        `热备测速未能完成（${result.error || 'timeout'}）${dnsText}；建议更换热备节点后再切换。`,
      )
    }
    await loadDedicatedStandbys(true)
  } catch (error) {
    topNotice.value = makeNotice('error', `${subject}测速未能执行`, localizedError(error, '热备实机测速未能执行，请稍后重试。'))
  } finally {
    setSpeedtestStandbyBusy(standby.index, false)
  }
}

async function checkAllRows(): Promise<void> {
  const targets = groups.value
    .filter(row => row.egressSource === 'main' || (typeof row.slotNumber === 'number' && row.slotNumber > 0))
    .sort((a, b) => (runtimeRank(a) ?? 100) - (runtimeRank(b) ?? 100))
  if (!targets.length) {
    topNotice.value = makeNotice('info', '没有可检测的出口', '当前没有已配置的固定出口。')
    return
  }
  busy.value = 'check-all'
  checkProgress.value = `1/${targets.length}`
  topNotice.value = makeNotice('progress', `正在检测出口 1/${targets.length}`, '系统会逐个检测，单个出口失败不会影响后续出口。')
  let passed = 0
  const failures: string[] = []
  for (let index = 0; index < targets.length; index += 1) {
    const row = targets[index]
    const subject = row.egressSource === 'main' ? '主连接' : `出口 ${row.slotNumber}`
    checkProgress.value = `${index + 1}/${targets.length}`
    topNotice.value = makeNotice('progress', `正在检测出口 ${index + 1}/${targets.length}`, `${subject} · 单个出口失败不会影响后续检测。`)
    const path = row.egressSource === 'main' ? '/api/v1/proxy-groups/agw-main/check' : `/api/v1/proxy-groups/${row.id}/check`
    try {
      await apiFetch<ProxyGroupPayload>(path, { method: 'POST', ...(row.egressSource === 'main' ? { headers: idempotencyHeaders() } : {}) })
      passed += 1
    } catch {
      failures.push(subject)
    }
  }
  await loadGroups(false)
  const failed = failures.length
  topNotice.value = makeNotice(failed ? 'error' : 'success', '全部出口检测完成', `正常 ${passed} · 故障 ${failed}${failed ? ` · ${failures.join('、')}` : ''}`)
  checkProgress.value = ''
  busy.value = ''
}

async function rotateSOCKS5HCredentials(): Promise<void> {
  busy.value = 'rotate-socks-credentials'
  topNotice.value = makeNotice('progress', '正在随机更换 SOCKS5H 用户名和密码', '正在更新全部出口；故障出口也会保留新设置，健康出口会逐一验证。')
  try {
    await apiFetch('/api/v1/settings/socks5h-credentials/rotate', { method: 'POST', headers: idempotencyHeaders() })
    topNotice.value = makeNotice('success', 'SOCKS5H 用户名和密码已更换', '旧代理地址已失效，请重新复制新的 SOCKS5H 地址。')
    await loadGroups(false)
  } catch (error) {
    topNotice.value = makeNotice('error', 'SOCKS5H 凭据更换失败', localizedError(error, '系统已尝试恢复原用户名和密码，请稍后重试。'))
  } finally {
    busy.value = ''
  }
}

function focusFaultExits(): void {
  const faultEl = document.querySelector('[data-card-status="fault"]')
  if (faultEl && typeof faultEl.scrollIntoView === 'function') {
    faultEl.scrollIntoView({ behavior: 'smooth', block: 'center' })
  }
}

function refreshNoticeFor(current: CountryRefreshPayload): UiNoticeData | null {
  if (current.state === 'idle') return null
  const name = refreshCountryName(current.country)
  if (current.state === 'running') {
    const total = current.countryCandidateCount ?? 0
    const scope = current.phase === 'waiting_maintenance'
      ? '正在等待当前节点池批次结束；主连接故障恢复优先，在线代理不会中断'
      : current.country === 'ALL' ? '正在分批复验和补充候选，保留未检查的缓存' : '正在检查该国全部官方候选'
    return makeNotice('progress', `${name}正在刷新`, `${scope} · 已检测 ${current.testedCount}${total ? `/${total}` : ''} · 通过 ${current.passedCount ?? 0} · 失败 ${current.failedCount ?? 0}，当前在线代理不会中断。`)
  }
  const official = current.officialCount ?? current.catalogCount ?? 0
  const usable = current.usableCount ?? current.validCount
  const timeText = formatRefreshTime(current.finishedAt)
  const poolTotal = current.cacheTotal ?? usable
  const counts = current.country === 'ALL'
    ? `官方候选 ${official} · 本次检测 ${current.testedCount} · 最终保留 ${poolTotal} · 节点池共 ${poolTotal}${timeText ? ` · ${timeText}` : ''}`
    : `官方原始 ${official} · 去重候选 ${current.countryCandidateCount ?? 0} · 本次检测 ${current.testedCount} · 检测通过 ${current.passedCount ?? 0} · 复验通过 ${current.revalidatedCount ?? 0} · 新增节点 ${current.newUsableCount ?? 0} · 检测失败 ${current.failedCount ?? 0} · 该国现有 ${current.countryValidCount ?? usable} · 节点池共 ${poolTotal}${timeText ? ` · ${timeText}` : ''}`
  if (current.state === 'completed' && (!current.resultCode || current.resultCode === 'success')) {
    const reasons: Record<string, string> = {
      resource_pressure: '资源紧张，已暂停新增拨号，后台稍后重试',
      batch_budget: '本轮检测预算已用完，后台稍后继续',
      candidates_exhausted: '本轮候选已检查完，不足容量时等待后续目录',
      target_reached: '候选池已达到容量',
    }
    const reason = reasons[current.stopReason ?? '']
    return makeNotice('success', `最后刷新：${name} · 成功`, `刷新已完成 · ${counts}${reason ? ' · ' + reason : ''}`)
  }
  const code = current.resultCode || current.errorCode || 'refresh_failed'
  return makeNotice('error', `最后刷新：${name} · 失败`, `${counts}。${messageForCode(code, '国家节点刷新失败，请稍后重试。')}`)
}

function refreshResultFingerprint(current: CountryRefreshPayload): string {
  if (current.state === 'idle' || current.state === 'running') return ''
  const timestamp = current.finishedAt || current.startedAt || 0
  if (!timestamp) return ''
  return JSON.stringify([current.state, current.country, current.resultCode || current.errorCode || '', timestamp])
}

function showRefreshNotice(current: CountryRefreshPayload): void {
  const fingerprint = refreshResultFingerprint(current)
  refreshNoticeFingerprint.value = fingerprint
  try {
    if (fingerprint && localStorage.getItem(dismissedRefreshStorageKey) === fingerprint) {
      refreshNotice.value = null
      return
    }
  } catch { /* ignore */ }
  refreshNotice.value = refreshNoticeFor(current)
}

function dismissRefreshNotice(): void {
  const fingerprint = refreshNoticeFingerprint.value
  try {
    if (fingerprint) localStorage.setItem(dismissedRefreshStorageKey, fingerprint)
  } catch { /* ignore */ }
  refreshNotice.value = null
}

function formatRefreshTime(value?: number): string {
  if (!value || value < 0) return ''
  return new Intl.DateTimeFormat('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }).format(new Date(value * 1000))
}
</script>

<template>
  <AppShell>
    <section class="page-heading">
      <div>
        <p class="eyebrow">ONLINE EGRESS POOL</p>
        <h1>{{ title }}</h1>
        <p class="subtitle">{{ description }}</p>
      </div>
      <div class="heading-actions">
        <button data-refresh-all class="secondary" :disabled="busy !== ''" @click="refreshAllCountries">
          <AppIcon name="refresh" :size="14" />
          <span>{{ busy === 'all-country-refresh' ? '正在刷新…' : '刷新所有国家' }}</span>
        </button>
        <button data-check-all class="secondary" :disabled="busy !== ''" @click="checkAllRows">
          <AppIcon name="activity" :size="14" />
          <span>{{ busy === 'check-all' ? `检测中 ${checkProgress}` : '检测全部出口' }}</span>
        </button>
        <button
          data-refresh-country
          class="secondary"
          :disabled="busy !== '' || !supplementCountry"
          :title="supplementCountry ? '检测该国全部官方候选；最终受全局保护上限限制' : '请先在“补充国家”中选择国家'"
          @click="refreshCountry"
        >
          <span>{{ busy === 'country-refresh' ? '正在检测…' : supplementCountry ? '优先检测该国家' : '请先选择补充国家' }}</span>
        </button>
        <button
          v-if="protocol === 'vless'"
          data-copy-subscription
          :disabled="busy !== '' || !subscriptionReady"
          @click="copySubscription"
        >
          <AppIcon name="copy" :size="14" />
          <span>复制节点订阅</span>
        </button>
        <button
          v-else
          data-rotate-socks-credentials
          class="secondary"
          :disabled="busy !== ''"
          @click="rotateSOCKS5HCredentials"
        >
          <AppIcon name="key" :size="14" />
          <span>{{ busy === 'rotate-socks-credentials' ? '正在更换…' : '随机更换用户名和密码' }}</span>
        </button>
        <button data-copy-all class="secondary" :disabled="busy !== ''" @click="copyAll">
          <AppIcon name="copy" :size="14" />
          <span>复制节点列表</span>
        </button>
        <button data-export class="secondary" :disabled="busy !== ''" @click="exportRows">
          <AppIcon name="download" :size="14" />
          <span>导出</span>
        </button>
      </div>
    </section>

    <PoolSummaryBar
      :active-ready="activeReadyCount"
      :active-total="runtimeExitRows.length"
      :active-faults="activeFaultCount"
      :standby-ready="standbyReadyCount"
      :standby-total="standbyTargetCount"
      :standby-manual="standbyManualCount"
      :valid-candidates="poolStats?.validNodeCount ?? '—'"
      :country-count="poolStats?.validCountryCount ?? countries.length"
      :official-total="officialCandidateTotal"
      :subscription-ready="subscriptionReady"
      :protocol="protocol"
      :stale="staleData"
      :last-synced-label="lastSyncedLabel"
      @focus-faults="focusFaultExits"
    />

    <UiNotice v-if="topNotice" :key="topNotice.id" data-top-notice :notice="topNotice" @close="topNotice = null" />

    <section class="pool-toolbar">
      <PoolFilters
        :countries="countries"
        :official-countries="officialCountries"
        :country="country"
        :supplement-country="supplementCountry"
        :proxy-type="proxyType"
        :status="status"
        :sort="sort"
        :search="search"
        :favorites-count="favoritesList.length"
        @country="country = $event"
        @supplement-country="supplementCountry = $event"
        @proxy-type="proxyType = $event"
        @status="status = $event"
        @sort="sort = $event"
        @search="search = $event"
        @open-favorites="favoritesOpen = true; void loadFavorites()"
      />
      <div data-pool-stats class="pool-stats">
        <span data-pool-stats-official class="pool-stat official">官方 <strong class="mono">{{ officialCandidateTotal }}</strong></span>
        <span data-pool-stats-valid class="pool-stat valid" title="本机已检测通过并保留的有效缓存节点（含上方运行中与热备占用）">候选节点 <strong class="mono">{{ poolStats?.validNodeCount ?? '—' }}</strong> 个</span>
        <span
          data-pool-stats-type
          class="pool-stat type-breakdown"
          title="下方未占用可选节点的 IP 类型分布（已排除上方运行中与专属热备占用的节点）"
        >
          可选 <strong class="mono">{{ standbyCandidateRows.length }}</strong>：住宅 <strong class="mono">{{ residentialCandidateCount }}</strong> · 公开代理 <strong class="mono">{{ publicProxyCandidateCount }}</strong><template v-if="datacenterOnlyCandidateCount > 0"> · 机房 <strong class="mono">{{ datacenterOnlyCandidateCount }}</strong></template>
        </span>
        <span data-pool-stats-countries class="pool-stat countries"><strong class="mono">{{ poolStats?.validCountryCount ?? countries.length }}</strong> 国</span>
      </div>
    </section>

    <UiNotice v-if="refreshNotice" :key="refreshNotice.id" data-refresh-notice class="refresh-notice" :notice="refreshNotice" @close="dismissRefreshNotice" />

    <section v-if="dedicatedStandbys.length > 0" data-dedicated-standbys class="standby-summary-bar">
      <div class="standby-summary-heading">
        <div>
          <p class="eyebrow">DEDICATED HOT STANDBY</p>
          <strong>专属热备用</strong>
          <span>{{ standbyReadyCount }}/{{ standbyTargetCount }} 已就绪</span>
        </div>
        <span v-if="standbyManualCount" class="standby-summary-warning">{{ standbyManualCount }} 个等待人工处理</span>
      </div>
      <div class="standby-summary-items">
        <span
          v-for="row in dedicatedStandbys"
          :key="row.index"
          :data-standby-summary="row.index"
          :class="['standby-summary-item mono', { ready: row.status === 'ready', fault: row.status === 'waiting_manual' }]"
        >
          {{ standbySummaryMeta(row) }}
        </span>
      </div>
    </section>

    <div v-if="loading" class="loading-skeleton" role="status" aria-live="polite">
      <div class="skeleton-card" />
      <div class="skeleton-card" />
      <div class="skeleton-card" />
      <p class="loading-text">正在读取代理池…</p>
    </div>

    <PoolTable
      v-else
      :rows="rows"
      :protocol="protocol"
      :busy="standbyBusy ? 'standby' : busy"
      :busy-row-ids="busyRowIds"
      :speedtest-row-ids="speedtestRowIds"
      :speedtest-standby-indices="speedtestStandbyIndices"
      :standbys="dedicatedStandbys"
      :extra-favorites="extraFavoriteCandidateRows"
      @copy="copyAddress"
      @qr="openQrDialog"
      @check="checkRow"
      @speedtest="speedtestRow"
      @protocol="switchProtocol"
      @replace-active="openActiveReplacement"
      @standby-manual="openStandbyManual"
      @standby-promote="openStandbyPromote"
      @standby-speedtest="speedtestStandby"
      @toggle-favorite="toggleFavorite"
    />

    <FavoritesDialog
      v-if="favoritesOpen"
      :items="favoritesList"
      :max-items="favoritesMax"
      :busy="favoritesBusy"
      @close="favoritesOpen = false"
      @save-note="saveFavoriteNote"
      @remove="removeFavorite"
    />

    <div v-if="promoteModal" class="dialog-backdrop" tabindex="-1" @keydown.esc="closeStandbyPromote" @click.self="closeStandbyPromote">
      <section
        data-standby-promote-dialog
        class="replace-dialog promote-dialog"
        role="dialog"
        aria-modal="true"
        aria-labelledby="promote-title"
        @keydown.esc="closeStandbyPromote"
      >
        <button class="dialog-close" type="button" aria-label="关闭" :disabled="standbyBusy" @click="closeStandbyPromote">
          <AppIcon name="close" :size="18" />
        </button>
        <p class="eyebrow">PROACTIVE STANDBY SWITCH</p>
        <h2 id="promote-title">提前切换使用专属热备 · {{ replacementTargetLabel(promoteModal.row) }}</h2>

        <div class="promote-compare">
          <div class="compare-card">
            <span class="compare-label">当前运行出口</span>
            <strong>{{ countryDisplayName(promoteModal.row.countryCode, [{ code: promoteModal.row.countryCode, name: promoteModal.row.countryName || promoteModal.row.countryCode }]) }} · {{ proxyTypeLabel(promoteModal.row) }}</strong>
            <code class="mono compare-ip">{{ promoteModal.row.exitIp || promoteModal.row.candidateIp || '—' }}</code>
            <div class="compare-quality" :title="qualityTooltip(promoteModal.row.qualityScore, promoteModal.row.qualityReasons, promoteModal.row.proto)">
              <span :class="['quality-badge', 'mono', qualityTier(promoteModal.row.qualityScore)]">
                {{ promoteModal.row.qualityScore && promoteModal.row.qualityScore > 0 ? `${Math.round(promoteModal.row.qualityScore)} 分` : '评分 —' }}
              </span>
              <span v-if="promoteModal.row.proto" :class="['proto-tag', 'mono', promoteModal.row.proto]">{{ promoteModal.row.proto.toUpperCase() }}</span>
            </div>
            <div v-if="(promoteModal.row.speedTestedAt && promoteModal.row.speedTestedAt > 0) || promoteModal.row.speedDiagnosis" class="compare-speed mono">
              <span v-if="promoteModal.row.ttfbMs && promoteModal.row.ttfbMs > 0" :class="ttfbTierClass(promoteModal.row.ttfbMs)">TTFB {{ formatTtfb(promoteModal.row.ttfbMs) }}</span>
              <span v-if="promoteModal.row.downloadBps && promoteModal.row.downloadBps > 0">· {{ formatDownloadSpeed(promoteModal.row.downloadBps) }}</span>
              <span v-if="promoteModal.row.speedDiagnosis" class="compare-diag" :data-diagnosis="promoteModal.row.speedDiagnosis">{{ speedDiagnosisLabel(promoteModal.row.speedDiagnosis) }}</span>
            </div>
          </div>
          <span class="compare-arrow" :class="{ swap: promoteModal.swap && promoteModal.row.status === 'ready' }" aria-hidden="true">
            {{ promoteModal.swap && promoteModal.row.status === 'ready' ? '⇄' : '→' }}
          </span>
          <div class="compare-card target">
            <span class="compare-label">
              专属热备用
              <em v-if="promoteModal.standby.is_favorite" class="compare-fav">★ 收藏</em>
            </span>
            <strong>{{ countryDisplayName(promoteModal.standby.country || '', [{ code: promoteModal.standby.country || '', name: promoteModal.standby.country || '' }]) }} · {{ promoteModal.standby.proxy_type === 'residential' ? '住宅' : '公开代理 / 机房' }}</strong>
            <code class="mono compare-ip">{{ promoteModal.standby.exit_ip || promoteModal.standby.candidate_ip || '—' }}</code>
            <div class="compare-quality" :title="qualityTooltip(promoteModal.standby.quality_score, promoteModal.standby.quality_reasons, promoteModal.standby.proto)">
              <span :class="['quality-badge', 'mono', qualityTier(promoteModal.standby.quality_score)]">
                {{ promoteModal.standby.quality_score && promoteModal.standby.quality_score > 0 ? `${Math.round(promoteModal.standby.quality_score)} 分` : '评分 —' }}
              </span>
              <span v-if="promoteModal.standby.proto" :class="['proto-tag', 'mono', promoteModal.standby.proto]">{{ promoteModal.standby.proto.toUpperCase() }}</span>
            </div>
            <div v-if="(promoteModal.standby.speed_tested_at && promoteModal.standby.speed_tested_at > 0) || promoteModal.standby.speed_diagnosis" class="compare-speed mono">
              <span v-if="promoteModal.standby.ttfb_ms && promoteModal.standby.ttfb_ms > 0" :class="ttfbTierClass(promoteModal.standby.ttfb_ms)">TTFB {{ formatTtfb(promoteModal.standby.ttfb_ms) }}</span>
              <span v-if="promoteModal.standby.download_bps && promoteModal.standby.download_bps > 0">· {{ formatDownloadSpeed(promoteModal.standby.download_bps) }}</span>
              <span v-if="promoteModal.standby.speed_diagnosis" class="compare-diag" :data-diagnosis="promoteModal.standby.speed_diagnosis">{{ speedDiagnosisLabel(promoteModal.standby.speed_diagnosis) }}</span>
            </div>
          </div>
        </div>

        <p v-if="promoteModal.row.egressSource === 'main' || promoteModal.row.id === 'agw-main'" class="promote-warn">
          注意：切换<strong>主连接</strong>会重置当前经主连接建立的长连接（浏览器/客户端会自动重连）。
        </p>
        <p
          v-if="(promoteModal.standby.country && promoteModal.standby.country !== promoteModal.row.countryCode) || (promoteModal.row.proxyType === 'residential' && promoteModal.standby.proxy_type !== 'residential')"
          class="promote-warn"
        >
          提示：该专属热备的国家或 IP 类型与当前出口不同（属于兜底热备），切换不会永久覆盖您的长期期望策略。
        </p>

        <label
          class="swap-option"
          :class="{
            checked: promoteModal.swap && promoteModal.row.status === 'ready',
            disabled: standbyBusy || promoteModal.row.status !== 'ready',
          }"
        >
          <input
            v-model="promoteModal.swap"
            data-standby-promote-swap
            type="checkbox"
            :disabled="standbyBusy || promoteModal.row.status !== 'ready'"
          />
          <span class="swap-option-body">
            <span class="swap-option-title">
              与当前健康节点互换
              <em class="swap-badge">推荐 · 零拨号</em>
            </span>
            <small class="swap-option-desc">无 512 MiB 内存峰值，原运行节点直接转入专属热备位，随时可切回。</small>
          </span>
        </label>

        <UiNotice
          v-if="promoteNotice"
          :key="promoteNotice.id"
          data-standby-promote-notice
          class="replacement-notice"
          :notice="promoteNotice"
          @close="promoteNotice = null"
        />

        <div class="dialog-actions">
          <button class="secondary" type="button" :disabled="standbyBusy" @click="closeStandbyPromote">取消</button>
          <button
            data-standby-promote-confirm
            type="button"
            :disabled="standbyBusy || busy !== ''"
            @click="confirmStandbyPromote"
          >
            {{ standbyBusy ? '正在复检并切换…' : promoteModal.swap && promoteModal.row.status === 'ready' ? '确认与热备互换' : '确认切换至热备' }}
          </button>
        </div>
      </section>
    </div>

    <QrCodeDialog
      v-if="qrModal"
      :title="qrModal.title"
      :subtitle="qrModal.subtitle"
      :uri="qrModal.uri"
      @close="qrModal = null"
    />

    <div v-if="replacementOpen" class="dialog-backdrop" tabindex="-1" @keydown.esc="closeReplacement" @click.self="closeReplacement">
      <section
        data-replace-dialog
        :data-standby-manual-dialog="replacementMode === 'standby' ? true : undefined"
        class="replace-dialog"
        role="dialog"
        aria-modal="true"
        aria-labelledby="replace-title"
        @keydown.esc="closeReplacement"
      >
        <button class="dialog-close" type="button" aria-label="关闭" :disabled="standbyBusy" @click="closeReplacement">
          <AppIcon name="close" :size="18" />
        </button>
        <p class="eyebrow">{{ replacementMode === 'standby' ? 'DEDICATED HOT STANDBY' : 'ACTIVE EGRESS REPLACEMENT' }}</p>
        <h2 id="replace-title">{{ replacementDialogTitle }}</h2>

        <div class="replacement-filters">
          <label>
            国家
            <select data-replacement-country v-model="replacementCountry" :disabled="!!busy || standbyBusy" @change="selectedCandidateID = ''">
              <option value="">全部国家</option>
              <option v-for="item in countries" :key="item.code" :value="item.code">{{ item.name }}</option>
            </select>
          </label>
          <label>
            IP 类型
            <select data-replacement-type v-model="replacementType" :disabled="!!busy || standbyBusy" @change="selectedCandidateID = ''">
              <option value="">全部类型</option>
              <option value="residential">住宅</option>
              <option value="datacenter">公开代理 / 机房</option>
            </select>
          </label>
          <label class="search-field">
            关键词
            <input
              v-model="replacementSearch"
              type="search"
              placeholder="按 IP 或国家过滤候选"
              :disabled="!!busy || standbyBusy"
            />
          </label>
        </div>

        <label class="candidate-select-label">
          候选节点 · {{ replacementCandidates.length }} 个
          <select data-replacement-candidate v-model="selectedCandidateID" :disabled="!!busy || standbyBusy">
            <option value="">请选择可用候选</option>
            <option v-for="candidate in replacementCandidates" :key="candidate.id" :value="candidate.id">
              {{ standbyCandidateLabel(candidate) }}
            </option>
          </select>
        </label>

        <p v-if="!replacementCandidates.length" class="empty-hint">当前筛选没有可用候选，请调整国家、IP 类型或关键词。</p>

        <template v-if="replacementMode === 'active'">
          <div v-if="replacementTargetRow" class="replace-current-summary" :title="qualityTooltip(replacementTargetRow.qualityScore, replacementTargetRow.qualityReasons, replacementTargetRow.proto)">
            <span class="replace-current-label">当前运行</span>
            <span class="mono">{{ countryDisplayName(replacementTargetRow.countryCode, [{ code: replacementTargetRow.countryCode, name: replacementTargetRow.countryName || replacementTargetRow.countryCode }]) }} · {{ replacementTargetRow.exitIp || replacementTargetRow.candidateIp || '—' }}</span>
            <span :class="['quality-badge', 'mono', qualityTier(replacementTargetRow.qualityScore)]">
              {{ replacementTargetRow.qualityScore && replacementTargetRow.qualityScore > 0 ? `${Math.round(replacementTargetRow.qualityScore)} 分` : '评分 —' }}
            </span>
            <span v-if="replacementTargetRow.proto" :class="['proto-tag', 'mono', replacementTargetRow.proto]">{{ replacementTargetRow.proto.toUpperCase() }}</span>
          </div>
          <p class="mode-desc">
            目标为 <strong>{{ replacementTargetLabel(replacementTargetRow) }}</strong>。系统优先采用先建后拆替换当前出口位，保留公网端口和入站；新候选验证失败时自动保留原健康出口。
          </p>
          <UiNotice
            v-if="replacementNotice"
            :key="replacementNotice.id"
            data-replace-notice
            class="replacement-notice"
            :notice="replacementNotice"
            @close="replacementNotice = null"
          />
          <div class="dialog-actions">
            <button class="secondary" type="button" @click="closeReplacement">取消</button>
            <button
              data-confirm-replace
              type="button"
              :disabled="!replacementTarget || !selectedCandidateID || busy !== ''"
              @click="confirmReplacement"
            >
              {{ busy.startsWith('replace-') ? '正在替换…' : '确认替换现有出口' }}
            </button>
          </div>
        </template>

        <template v-else-if="standbyManualRow">
          <p class="mode-desc">
            目标为 <strong>{{ standbyTargetLabel(standbyManualRow) }}</strong>。系统只会更新这个出口位的专属备用，验证真实出口成功后才写入绑定，不会切换当前活动出口。
          </p>
          <dl class="standby-details">
            <div><dt>当前状态</dt><dd>{{ standbySummaryState(standbyManualRow) }}</dd></div>
            <div v-if="standbyManualRow.quality_score && standbyManualRow.quality_score > 0">
              <dt>当前热备评分</dt>
              <dd class="compare-quality" :title="qualityTooltip(standbyManualRow.quality_score, standbyManualRow.quality_reasons, standbyManualRow.proto)">
                <span :class="['quality-badge', 'mono', qualityTier(standbyManualRow.quality_score)]">{{ Math.round(standbyManualRow.quality_score) }} 分</span>
                <span v-if="standbyManualRow.proto" :class="['proto-tag', 'mono', standbyManualRow.proto]">{{ standbyManualRow.proto.toUpperCase() }}</span>
              </dd>
            </div>
            <div><dt>恢复轮次</dt><dd class="mono">{{ standbyManualRow.attempt_count ?? 0 }}</dd></div>
            <div v-if="standbyManualRow.last_error_code">
              <dt>最近原因</dt>
              <dd>{{ messageForCode(standbyManualRow.last_error_code, '最近恢复未通过验证，请查看恢复日志') }}</dd>
            </div>
          </dl>
          <UiNotice
            v-if="standbyManualNotice"
            :key="standbyManualNotice.id"
            data-standby-manual-notice
            :notice="standbyManualNotice"
            @close="standbyManualNotice = null"
          />
          <div class="dialog-actions standby-manual-actions">
            <button
              data-retry-standby
              class="secondary"
              type="button"
              :disabled="standbyBusy || busy !== ''"
              @click="retryDedicatedStandby(standbyManualRow.index)"
            >
              重新开始自动恢复
            </button>
            <button
              data-standby-manual-confirm
              type="button"
              :disabled="standbyBusy || busy !== '' || !selectedCandidateID"
              @click="confirmStandbyManual"
            >
              {{ standbyBusy ? '正在验证…' : '验证并设为备用' }}
            </button>
          </div>
        </template>
      </section>
    </div>
  </AppShell>
</template>

<style scoped>
.page-heading {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: 20px;
  margin-bottom: 18px;
}

.promote-compare {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto minmax(0, 1fr);
  align-items: center;
  gap: 10px;
  margin: 4px 0 2px;
}

.compare-card {
  display: grid;
  gap: 5px;
  padding: 12px 14px;
  border: 1px solid var(--border);
  border-radius: 10px;
  background: var(--subtle);
  font-size: 13px;
}

.compare-card.target {
  border-color: color-mix(in srgb, var(--accent) 48%, var(--border));
  background: color-mix(in srgb, var(--accent) 8%, var(--panel));
}

.compare-label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--muted-text);
  font-size: 11px;
  font-weight: 650;
}

.compare-fav {
  font-style: normal;
  color: #f59e0b;
  font-weight: 700;
}

.compare-ip {
  font-size: 12.5px;
  color: var(--text-secondary);
}

.compare-quality {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  margin-top: 2px;
}

.compare-speed {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
  margin-top: 2px;
  font-size: 11px;
  color: var(--text-secondary);
}

.compare-diag {
  padding: 1px 6px;
  border-radius: 999px;
  font-size: 10px;
  font-weight: 700;
}

.compare-diag[data-diagnosis="healthy"] {
  background: var(--healthy-soft);
  color: var(--healthy);
}

.compare-diag[data-diagnosis="slow"] {
  background: color-mix(in srgb, var(--warning) 16%, var(--panel));
  color: var(--warning);
}

.compare-diag[data-diagnosis="congested"] {
  background: var(--danger-soft);
  color: var(--danger);
}

.replace-current-summary {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  padding: 8px 11px;
  border: 1px solid var(--border);
  border-radius: 8px;
  background: var(--subtle);
  font-size: 12px;
}

.replace-current-label {
  color: var(--muted-text);
  font-weight: 700;
}

.quality-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 40px;
  padding: 1px 6px;
  border-radius: 6px;
  font-size: 11px;
  font-weight: 700;
  border: 1px solid var(--border);
  background: var(--panel);
  color: var(--text-secondary);
}

.quality-badge.high {
  border-color: color-mix(in srgb, #10b981 42%, var(--border));
  background: color-mix(in srgb, #10b981 12%, var(--panel));
  color: #059669;
}

.quality-badge.mid {
  border-color: color-mix(in srgb, var(--accent) 42%, var(--border));
  background: color-mix(in srgb, var(--accent) 10%, var(--panel));
  color: var(--accent);
}

.quality-badge.low,
.quality-badge.muted {
  color: var(--muted-text);
}

.proto-tag {
  display: inline-flex;
  align-items: center;
  padding: 1px 5px;
  border-radius: 4px;
  font-size: 10px;
  font-weight: 700;
  border: 1px solid var(--border);
  background: var(--panel);
  color: var(--muted-text);
}

.proto-tag.udp {
  border-color: color-mix(in srgb, #10b981 45%, var(--border));
  background: color-mix(in srgb, #10b981 12%, var(--panel));
  color: #059669;
}

.compare-arrow {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  border-radius: 999px;
  border: 1px solid color-mix(in srgb, var(--accent) 32%, var(--border));
  background: color-mix(in srgb, var(--accent) 10%, var(--panel));
  color: var(--accent);
  font-size: 15px;
  font-weight: 800;
  line-height: 1;
}

.compare-arrow.swap {
  border-color: color-mix(in srgb, var(--accent) 55%, var(--border));
  background: color-mix(in srgb, var(--accent) 16%, var(--panel));
}

.promote-warn {
  margin: 0;
  padding: 9px 12px;
  border: 1px solid color-mix(in srgb, var(--warning) 40%, var(--border));
  border-radius: 8px;
  background: color-mix(in srgb, var(--warning) 10%, var(--panel));
  color: var(--text);
  font-size: 12px;
  line-height: 1.5;
}

.replace-dialog label.swap-option {
  display: flex;
  flex-direction: row;
  align-items: flex-start;
  gap: 11px;
  margin: 2px 0;
  padding: 12px 14px;
  border: 1px solid var(--border);
  border-radius: 10px;
  background: var(--subtle);
  color: var(--text);
  font-size: 13px;
  font-weight: 500;
  line-height: 1.45;
  cursor: pointer;
  transition: border-color 0.15s ease, background-color 0.15s ease;
}

.replace-dialog label.swap-option:hover:not(.disabled) {
  border-color: color-mix(in srgb, var(--accent) 50%, var(--border));
}

.replace-dialog label.swap-option.checked {
  border-color: color-mix(in srgb, var(--accent) 55%, var(--border));
  background: color-mix(in srgb, var(--accent) 8%, var(--panel));
}

.replace-dialog label.swap-option.disabled {
  opacity: 0.6;
  cursor: not-allowed;
}

.replace-dialog label.swap-option input[type='checkbox'] {
  width: 16px;
  height: 16px;
  min-width: 16px;
  min-height: 16px;
  margin: 2px 0 0;
  padding: 0;
  border-radius: 4px;
  accent-color: var(--accent);
  flex: none;
  cursor: inherit;
}

.swap-option-body {
  display: grid;
  gap: 3px;
  min-width: 0;
}

.swap-option-title {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 7px;
  font-size: 13px;
  font-weight: 700;
  color: var(--text);
}

.swap-badge {
  display: inline-flex;
  align-items: center;
  padding: 1px 7px;
  border-radius: 999px;
  border: 1px solid color-mix(in srgb, var(--accent) 38%, var(--border));
  background: color-mix(in srgb, var(--accent) 12%, var(--panel));
  color: var(--accent);
  font-style: normal;
  font-size: 11px;
  font-weight: 700;
}

.swap-option-desc {
  color: var(--muted-text);
  font-size: 12px;
  line-height: 1.45;
  font-weight: 400;
}

@media (max-width: 560px) {
  .promote-compare {
    grid-template-columns: 1fr;
  }
  .compare-arrow {
    justify-self: center;
    transform: rotate(90deg);
  }
}

.eyebrow {
  margin: 0 0 5px;
  color: var(--accent);
  font-size: 10px;
  font-weight: 800;
  letter-spacing: 0.14em;
}

.page-heading h1 {
  margin: 0;
  font-size: 26px;
  letter-spacing: -0.03em;
}

.subtitle {
  margin: 6px 0 0;
  color: var(--muted-text);
  font-size: 13px;
}

.heading-actions {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 8px;
}

[data-top-notice],
.refresh-notice {
  margin: 0 0 14px;
}

.pool-toolbar {
  display: grid;
  gap: 10px;
  margin-bottom: 14px;
  padding: 12px 14px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--panel);
  box-shadow: var(--shadow-soft);
}

.pool-stats {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  padding-top: 9px;
  border-top: 1px solid var(--border-soft);
  font-size: 12px;
}

.pool-stat {
  display: inline-flex;
  align-items: baseline;
  gap: 4px;
  padding: 5px 10px;
  border: 1px solid var(--border);
  border-radius: 999px;
  font-weight: 700;
  background: var(--panel);
}

.pool-stat.official {
  color: var(--accent);
  background: var(--accent-soft);
}

.pool-stat.valid {
  color: var(--healthy);
  background: var(--healthy-soft);
}

.pool-stat.countries {
  color: var(--residential-fg);
  background: var(--residential-bg);
}

.standby-summary-bar {
  display: grid;
  gap: 9px;
  margin: 0 0 18px;
  padding: 12px 14px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--panel);
  box-shadow: var(--shadow-soft);
}

.standby-summary-heading {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

.standby-summary-heading > div {
  display: flex;
  align-items: baseline;
  gap: 8px;
  min-width: 0;
}

.standby-summary-heading .eyebrow {
  margin: 0;
  font-size: 9px;
}

.standby-summary-heading strong {
  font-size: 13px;
}

.standby-summary-heading span:not(.standby-summary-warning) {
  color: var(--muted-text);
  font-size: 12px;
}

.standby-summary-warning {
  padding: 3px 9px;
  border-radius: 999px;
  background: var(--danger-soft);
  color: var(--danger);
  font-size: 11px;
  font-weight: 700;
  white-space: nowrap;
}

.standby-summary-items {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.standby-summary-item {
  max-width: 100%;
  padding: 4px 9px;
  border: 1px solid var(--border);
  border-radius: 999px;
  color: var(--muted-text);
  font-size: 11px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.standby-summary-item.ready {
  border-color: color-mix(in srgb, var(--healthy) 36%, var(--border));
  color: var(--healthy);
  background: var(--healthy-soft);
}

.standby-summary-item.fault {
  border-color: color-mix(in srgb, var(--danger) 42%, var(--border));
  color: var(--danger);
  background: var(--danger-soft);
}

.loading-skeleton {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 14px;
}

.skeleton-card {
  height: 180px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: linear-gradient(90deg, var(--panel) 25%, var(--subtle) 50%, var(--panel) 75%);
  background-size: 200% 100%;
}

.loading-text {
  grid-column: 1 / -1;
  margin: 0;
  color: var(--muted-text);
  font-size: 13px;
}

/* Modal */
.dialog-backdrop {
  position: fixed;
  inset: 0;
  z-index: 50;
  display: grid;
  place-items: center;
  padding: 20px;
  background: rgba(15, 23, 42, 0.56);
  backdrop-filter: blur(4px);
}

.replace-dialog {
  position: relative;
  width: min(520px, 100%);
  max-height: 90vh;
  overflow-y: auto;
  padding: 24px;
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  background: var(--panel);
  box-shadow: var(--shadow);
  display: grid;
  gap: 14px;
}

.replace-dialog h2 {
  margin: 0;
  font-size: 20px;
  padding-right: 36px;
}

.dialog-close {
  position: absolute;
  top: 14px;
  right: 14px;
  width: 32px;
  height: 32px;
  min-height: 32px;
  padding: 0;
  border: 1px solid var(--border);
  border-radius: 8px;
  background: transparent;
  color: var(--muted-text);
}

.replacement-modes {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 8px;
  padding: 4px;
  border-radius: 10px;
  background: var(--subtle);
}

.replacement-modes button {
  background: transparent;
  color: var(--muted-text);
  border: 1px solid transparent;
}

.replacement-modes button[aria-pressed="true"] {
  background: var(--panel);
  color: var(--accent);
  border-color: var(--border);
  box-shadow: var(--shadow-soft);
}

.replacement-filters {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
}

.replacement-filters .search-field {
  grid-column: 1 / -1;
}

.replace-dialog label {
  display: grid;
  gap: 6px;
  font-size: 12px;
  font-weight: 700;
  color: var(--text-secondary);
}

.replace-dialog select,
.replace-dialog input:not([type='checkbox']) {
  height: 38px;
  padding: 0 10px;
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
  background: var(--input);
  color: var(--text);
  font: inherit;
  font-size: 13px;
}

.mode-desc,
.empty-hint {
  margin: 0;
  color: var(--muted-text);
  font-size: 12px;
  line-height: 1.6;
}

.standby-details {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(120px, 1fr));
  gap: 10px;
  margin: 0;
  padding: 12px;
  border-radius: 10px;
  background: var(--subtle);
}

.standby-details dt {
  color: var(--muted-text);
  font-size: 11px;
}

.standby-details dd {
  margin: 4px 0 0;
  font-size: 13px;
  font-weight: 700;
}

.dialog-actions {
  display: flex;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 4px;
}

@media (max-width: 900px) {
  .page-heading {
    flex-direction: column;
    align-items: flex-start;
  }

  .heading-actions {
    justify-content: flex-start;
  }

  .loading-skeleton {
    grid-template-columns: 1fr;
  }
}
</style>
