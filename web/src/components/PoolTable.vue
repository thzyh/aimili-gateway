<script setup lang="ts">
import { computed, ref } from 'vue'
import type { DedicatedStandbyPayload, FavoriteNodePayload, ProtocolMode, ProxyGroupPayload } from '../api/client'
import AppIcon from './AppIcon.vue'
import { countryDisplayName } from './errorMessages'
import { poolStatusDetail, poolStatusGroup, poolStatusLabel } from './poolStatus'
import { qualityTier, qualityTooltip as formatQualityTooltip } from './qualityScore'
import {
  formatDownloadSpeed,
  formatSpeedTestedTime,
  formatTtfb,
  speedDiagnosisLabel,
  speedDiagnosisTooltip,
  ttfbTierClass,
} from './speedtest'

const props = defineProps<{
  rows: ProxyGroupPayload[]
  protocol: 'vless' | 'socks5h'
  busy: string
  busyRowIds?: string[]
  speedtestRowIds?: string[]
  speedtestStandbyIndices?: number[]
  standbys?: DedicatedStandbyPayload[]
  extraFavorites?: FavoriteNodePayload[]
}>()

export interface ToggleFavoriteTarget {
  nodeId: string
  ip: string
  exitIp: string
  countryCode: string
  countryName: string
  proxyType: string
  ipQuality?: string
  isFavorite: boolean
  favoriteId?: string
}

const emit = defineEmits<{
  copy: [row: ProxyGroupPayload]
  qr: [row: ProxyGroupPayload]
  check: [row: ProxyGroupPayload]
  speedtest: [row: ProxyGroupPayload]
  protocol: [row: ProxyGroupPayload, mode: ProtocolMode]
  'replace-active': [row: ProxyGroupPayload]
  'standby-manual': [row: ProxyGroupPayload]
  'standby-promote': [row: ProxyGroupPayload, standby: DedicatedStandbyPayload]
  'standby-speedtest': [row: ProxyGroupPayload, standby: DedicatedStandbyPayload]
  'toggle-favorite': [target: ToggleFavoriteTarget]
}>()

const isRuntimeRow = (row: ProxyGroupPayload) =>
  row.egressSource === 'main' || row.id === 'agw-main' || (typeof row.slotNumber === 'number' && row.slotNumber > 0)

const runtimeRows = computed(() => props.rows.filter(isRuntimeRow))
const candidateRows = computed(() => props.rows.filter(row => !isRuntimeRow(row)))
const favoriteCandidateRows = computed(() => candidateRows.value.filter(row => row.isFavorite))
const regularCandidateRows = computed(() => candidateRows.value.filter(row => !row.isFavorite))
const extraFavoriteRows = computed(() => props.extraFavorites ?? [])
const totalCandidateCount = computed(() => candidateRows.value.length + extraFavoriteRows.value.length)

const dismissedSpeedtestStorageKey = 'aimili-gateway:dismissed-speedtest:v1'

function loadDismissedSpeedState(): { rows: Record<string, string>; standbys: Record<number, string> } {
  try {
    const raw = localStorage.getItem(dismissedSpeedtestStorageKey)
    if (!raw) return { rows: {}, standbys: {} }
    const parsed = JSON.parse(raw) as { rows?: Record<string, unknown>; standbys?: Record<string, unknown> }
    const rows: Record<string, string> = {}
    const standbys: Record<number, string> = {}
    if (parsed && typeof parsed.rows === 'object' && parsed.rows !== null) {
      for (const [k, v] of Object.entries(parsed.rows)) {
        if (typeof v === 'string' && v) rows[k] = v
      }
    }
    if (parsed && typeof parsed.standbys === 'object' && parsed.standbys !== null) {
      for (const [k, v] of Object.entries(parsed.standbys)) {
        const idx = Number(k)
        if (Number.isFinite(idx) && typeof v === 'string' && v) standbys[idx] = v
      }
    }
    return { rows, standbys }
  } catch {
    return { rows: {}, standbys: {} }
  }
}

function saveDismissedSpeedState(rows: Record<string, string>, standbys: Record<number, string>): void {
  try {
    const rowEntries = Object.entries(rows).slice(-100)
    const sbEntries = Object.entries(standbys).slice(-32)
    localStorage.setItem(
      dismissedSpeedtestStorageKey,
      JSON.stringify({
        rows: Object.fromEntries(rowEntries),
        standbys: Object.fromEntries(sbEntries),
      }),
    )
  } catch { /* ignore storage quota or private mode */ }
}

const initialDismissed = loadDismissedSpeedState()
const dismissedRowSpeed = ref<Record<string, string>>(initialDismissed.rows)
const dismissedStandbySpeed = ref<Record<number, string>>(initialDismissed.standbys)

const rowSpeedSignature = (row: ProxyGroupPayload) =>
  `${row.speedTestedAt ?? 0}|${row.dnsTimeouts15m ?? 0}|${row.speedDiagnosis ?? ''}`
const standbySpeedSignature = (standby?: DedicatedStandbyPayload) =>
  standby ? `${standby.speed_tested_at ?? 0}|${standby.dns_timeouts_15m ?? 0}|${standby.speed_diagnosis ?? ''}` : ''

function dismissRowSpeed(row: ProxyGroupPayload): void {
  const next = { ...dismissedRowSpeed.value, [row.id]: rowSpeedSignature(row) }
  dismissedRowSpeed.value = next
  saveDismissedSpeedState(next, dismissedStandbySpeed.value)
}

function dismissStandbySpeed(standby: DedicatedStandbyPayload): void {
  const next = { ...dismissedStandbySpeed.value, [standby.index]: standbySpeedSignature(standby) }
  dismissedStandbySpeed.value = next
  saveDismissedSpeedState(dismissedRowSpeed.value, next)
}

function triggerRowSpeedtest(row: ProxyGroupPayload): void {
  if (dismissedRowSpeed.value[row.id]) {
    const next = { ...dismissedRowSpeed.value }
    delete next[row.id]
    dismissedRowSpeed.value = next
    saveDismissedSpeedState(next, dismissedStandbySpeed.value)
  }
  emit('speedtest', row)
}

function triggerStandbySpeedtest(row: ProxyGroupPayload, standby: DedicatedStandbyPayload): void {
  if (dismissedStandbySpeed.value[standby.index]) {
    const next = { ...dismissedStandbySpeed.value }
    delete next[standby.index]
    dismissedStandbySpeed.value = next
    saveDismissedSpeedState(dismissedRowSpeed.value, next)
  }
  emit('standby-speedtest', row, standby)
}

const isRowBusy = (row: ProxyGroupPayload) =>
  props.busy !== '' || (props.busyRowIds?.includes(row.id) ?? false)
const isAnySpeedtestRunning = computed(
  () => (props.speedtestRowIds?.length ?? 0) > 0 || (props.speedtestStandbyIndices?.length ?? 0) > 0,
)
const isSpeedtestingRow = (row: ProxyGroupPayload) =>
  props.speedtestRowIds?.includes(row.id) ?? false
const isSpeedtestingStandby = (standby?: DedicatedStandbyPayload) =>
  standby !== undefined && (props.speedtestStandbyIndices?.includes(standby.index) ?? false)
const hasRowSpeedTelemetry = (row: ProxyGroupPayload) =>
  Boolean((row.speedTestedAt && row.speedTestedAt > 0) || (row.dnsTimeouts15m && row.dnsTimeouts15m > 0) || row.speedDiagnosis)
const showRowSpeedTelemetry = (row: ProxyGroupPayload) =>
  hasRowSpeedTelemetry(row) && dismissedRowSpeed.value[row.id] !== rowSpeedSignature(row)
const hasStandbySpeedTelemetry = (standby?: DedicatedStandbyPayload) =>
  Boolean(standby && ((standby.speed_tested_at && standby.speed_tested_at > 0) || (standby.dns_timeouts_15m && standby.dns_timeouts_15m > 0) || standby.speed_diagnosis))
const showStandbySpeedTelemetry = (standby?: DedicatedStandbyPayload) =>
  Boolean(standby && hasStandbySpeedTelemetry(standby) && dismissedStandbySpeed.value[standby.index] !== standbySpeedSignature(standby))

const typeKey = (row: ProxyGroupPayload) =>
  row.proxyType === 'residential' ? 'residential' : row.ipQuality === 'proxy' ? 'proxy' : 'datacenter'
const typeLabel = (row: ProxyGroupPayload) =>
  row.proxyType === 'residential' ? '住宅' : row.ipQuality === 'proxy' ? '公开代理' : '机房'
const typeTooltip = (row: ProxyGroupPayload) =>
  row.proxyType === 'residential'
    ? '纯净住宅/家宽 IP（未被 IP 库标记为公开代理或机房）'
    : row.ipQuality === 'proxy'
      ? '家宽 ISP 志愿节点，但已被 IP 库标记为公开代理，不计入纯净住宅'
      : '数据中心或未归类机房 IP'
const latency = (row: ProxyGroupPayload) => props.protocol === 'vless' ? row.vlessLatencyMs : row.socksLatencyMs
const displayLatency = (row: ProxyGroupPayload) => latency(row) || row.candidateLatencyMs || 0
const latencyTierClass = (ms: number) => {
  if (!ms || ms <= 0) return 'latency-unknown'
  if (ms < 500) return 'latency-fast'
  if (ms <= 1500) return 'latency-medium'
  return 'latency-slow'
}
const qualityTooltip = (row: ProxyGroupPayload): string =>
  formatQualityTooltip(row.qualityScore, row.qualityReasons, row.proto)
const standbyQualityTooltip = (row?: DedicatedStandbyPayload): string =>
  formatQualityTooltip(row?.quality_score, row?.quality_reasons, row?.proto)
const checkedAt = (value?: string) =>
  value
    ? new Intl.DateTimeFormat('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }).format(new Date(value))
    : '尚未检测'

const allModes: ProtocolMode[] = ['vless_tcp_reality_vision', 'vless_xhttp_reality', 'hysteria2_quic_tls']
const protocolLabel = (mode: ProtocolMode) => ({
  vless_tcp_reality_vision: 'TCP/Vision',
  vless_xhttp_reality: 'XHTTP/REALITY',
  hysteria2_quic_tls: 'Hysteria2/QUIC',
})[mode]

const protocolRecoverable = (row: ProxyGroupPayload) =>
  row.protocolState === 'repair_required' && row.subscriptionState === 'repair_required'
const automaticRepairFinished = (row: ProxyGroupPayload) =>
  ['no_same_country_candidate', 'replacement_failed', 'repair_interrupted', 'manual_repair_required', 'manual_replacement_required'].includes(row.lastErrorCode || '')
const countryName = (row: ProxyGroupPayload) =>
  countryDisplayName(row.countryCode, [{ code: row.countryCode, name: row.countryName || row.countryCode }])
const protocolDisabled = (row: ProxyGroupPayload) =>
  row.status !== 'ready' || (row.protocolState !== 'ready' && !protocolRecoverable(row)) || (row.subscriptionState !== 'ready' && !protocolRecoverable(row)) || isRowBusy(row)
const copyDisabled = (row: ProxyGroupPayload) =>
  row.status !== 'ready' || isRowBusy(row) || (props.protocol === 'vless' && (row.protocolState !== 'ready' || row.subscriptionState !== 'ready'))
const ipSource = (row: ProxyGroupPayload) => row.exitIp ? 'exit' : row.candidateIp ? 'candidate' : 'missing'
const ipText = (row: ProxyGroupPayload) => row.exitIp || (row.candidateIp ? `节点 IP ${row.candidateIp}` : '暂无可验证 IP')
const portText = (row: ProxyGroupPayload) =>
  props.protocol === 'vless' ? `VPN 节点 ${row.publicPort ?? row.vlessPort}` : `SOCKS5H ${row.mixedPort}`

const standbyFor = (row: ProxyGroupPayload) => {
  const target = row.egressSource === 'main' || row.id === 'agw-main' ? 'main' : row.slotNumber ? `slot:${row.slotNumber - 1}` : ''
  return target ? props.standbys?.find(item => item.target === target) : undefined
}
const standbyStatusLabel = (row?: DedicatedStandbyPayload) =>
  ({ disabled: '未启用', preparing: '正在准备', ready: '已就绪', degraded: '检查异常', waiting_manual: '等待人工处理', retry_wait: '等待重试' } as Record<string, string>)[row?.status || ''] || '尚无状态'
const standbyIpText = (row?: DedicatedStandbyPayload) => row?.exit_ip || row?.candidate_ip || '备用出口未就绪'
const standbyCountryText = (row?: DedicatedStandbyPayload) =>
  row?.country ? countryDisplayName(row.country, [{ code: row.country, name: row.country }]) : '待分配'

const favTypeKey = (fav: FavoriteNodePayload) =>
  fav.proxy_type === 'residential' ? 'residential' : fav.ip_quality === 'proxy' ? 'proxy' : 'datacenter'
const favTypeLabel = (fav: FavoriteNodePayload) =>
  fav.proxy_type === 'residential' ? '住宅' : fav.ip_quality === 'proxy' ? '公开代理' : '机房'
const favCountryName = (fav: FavoriteNodePayload) =>
  countryDisplayName(fav.country_short || '', [{ code: fav.country_short || '', name: fav.country || fav.country_short || '' }])
const favUsageLabel = (inUseBy?: string) => {
  if (!inUseBy) return ''
  if (inUseBy === 'main') return '主连接使用中'
  if (inUseBy.startsWith('slot:')) return `出口位 ${Number(inUseBy.split(':')[1]) + 1} 使用中`
  if (inUseBy.startsWith('standby:')) return `热备 ${Number(inUseBy.split(':')[1]) + 1} 占位中`
  return inUseBy
}
const favLastSeen = (ts?: number) =>
  ts && ts > 0
    ? new Intl.DateTimeFormat('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }).format(new Date(ts * 1000))
    : '未知'
const favQualityTooltip = (fav: FavoriteNodePayload) =>
  formatQualityTooltip(fav.quality_score, fav.quality_reasons, fav.proto)

function changeProtocol(row: ProxyGroupPayload, event: Event): void {
  emit('protocol', row, (event.target as HTMLSelectElement).value as ProtocolMode)
}

function toggleRowFavorite(row: ProxyGroupPayload): void {
  emit('toggle-favorite', {
    nodeId: row.id.startsWith('agw-') ? '' : row.id,
    ip: row.candidateIp || row.exitIp || '',
    exitIp: row.exitIp || '',
    countryCode: row.countryCode,
    countryName: row.countryName || row.countryCode,
    proxyType: row.proxyType,
    ipQuality: row.ipQuality,
    isFavorite: !!row.isFavorite,
    favoriteId: row.favoriteId,
  })
}

function toggleStandbyFavorite(sb: DedicatedStandbyPayload): void {
  emit('toggle-favorite', {
    nodeId: sb.node_id || '',
    ip: sb.candidate_ip || sb.exit_ip || '',
    exitIp: sb.exit_ip || '',
    countryCode: sb.country || '',
    countryName: sb.country || '',
    proxyType: sb.proxy_type || '',
    isFavorite: !!sb.is_favorite,
    favoriteId: sb.favorite_id,
  })
}

function toggleExtraFavorite(fav: FavoriteNodePayload): void {
  emit('toggle-favorite', {
    nodeId: fav.matched_node_id || fav.node_id || '',
    ip: fav.ip || fav.exit_ip || '',
    exitIp: fav.exit_ip || '',
    countryCode: fav.country_short || '',
    countryName: fav.country || fav.country_short || '',
    proxyType: fav.proxy_type || '',
    ipQuality: fav.ip_quality,
    isFavorite: true,
    favoriteId: fav.id,
  })
}
</script>

<template>
  <div class="pool-zones">
    <!-- Zone 1: 固定运行出口（科技风紧凑卡片，无多层套框） -->
    <section v-if="runtimeRows.length > 0" class="runtime-section" aria-label="运行中固定出口">
      <header class="zone-header compact">
        <div class="zone-title-wrap">
          <span class="zone-pulse" aria-hidden="true" />
          <h2>运行中固定出口</h2>
          <span class="zone-count mono">{{ runtimeRows.length }}</span>
        </div>
        <span class="zone-hint">独立公网端口 · 先建后拆替换 · 一对一专属热备</span>
      </header>

      <div class="exit-card-grid">
        <article
          v-for="row in runtimeRows"
          :key="row.id"
          data-pool-row
          :data-row-id="row.id"
          class="exit-card"
          :data-card-status="poolStatusGroup(row.status)"
        >
          <!-- Row 1: Identity + Status -->
          <div class="card-head">
            <div class="card-identity">
              <span class="country-code mono">{{ row.countryCode }}</span>
              <strong class="country-name">{{ countryName(row) }}</strong>
              <span v-if="row.egressSource === 'main' || row.id === 'agw-main'" class="slot-chip main">主连接</span>
              <span v-else-if="row.slotNumber" class="slot-chip">出口 {{ row.slotNumber }}</span>
              <span class="type-chip" :data-type="typeKey(row)" :title="typeTooltip(row)">{{ typeLabel(row) }}</span>
              <button
                type="button"
                class="star-btn"
                :class="{ active: row.isFavorite }"
                :data-favorite-toggle="row.id"
                :disabled="isRowBusy(row)"
                :title="row.isFavorite ? (row.favoriteNote ? `已收藏：${row.favoriteNote}（点击取消）` : '已收藏（点击取消）') : '收藏该节点'"
                :aria-label="row.isFavorite ? '取消收藏' : '收藏节点'"
                @click="toggleRowFavorite(row)"
              >
                {{ row.isFavorite ? '★' : '☆' }}
              </button>
            </div>
            <div class="status-stack">
              <span class="status-pill" :data-status="poolStatusGroup(row.status)" :data-row-status="row.id">
                <i />{{ poolStatusLabel(row.status) }}
              </span>
            </div>
          </div>

          <small v-if="poolStatusDetail(row)" class="status-detail-bar" :data-row-detail="row.id">
            {{ poolStatusDetail(row) }}
          </small>

          <!-- Row 2: Crisp Single-Line Tech Telemetry (IP + Port + Score/Proto + Latency) -->
          <div class="telemetry-line">
            <div class="ip-block" :data-row-ip="row.id" :data-ip-source="ipSource(row)">
              <code class="exit-ip mono">{{ ipText(row) }}</code>
              <span class="port-chip mono" :data-row-ports="row.id">{{ portText(row) }}</span>
            </div>
            <div class="telemetry-right">
              <span
                class="quality-wrap"
                :data-row-quality="row.id"
                :title="qualityTooltip(row)"
              >
                <span v-if="row.qualityScore && row.qualityScore > 0" :class="['quality-badge', 'mono', qualityTier(row.qualityScore)]">
                  {{ Math.round(row.qualityScore) }} 分
                </span>
                <span v-else class="quality-badge muted">—</span>
                <span v-if="row.proto" :class="['proto-tag', 'mono', row.proto]">{{ row.proto.toUpperCase() }}</span>
              </span>
              <span :class="['latency-inline mono', latencyTierClass(latency(row))]" title="最近实测代理延迟">
                {{ latency(row) ? `${latency(row)} ms` : '—' }}
              </span>
            </div>
          </div>

          <!-- Row 3: Dismissible Speedtest Telemetry -->
          <div
            v-if="showRowSpeedTelemetry(row)"
            :data-row-speedtest="row.id"
            class="card-speed-strip"
            :title="speedDiagnosisTooltip({
              ttfbMs: row.ttfbMs,
              downloadBps: row.downloadBps,
              dnsTimeouts15m: row.dnsTimeouts15m,
              testedAt: row.speedTestedAt,
              diagnosis: row.speedDiagnosis,
            })"
          >
            <div class="speed-strip-metrics mono">
              <template v-if="row.speedTestedAt && row.speedTestedAt > 0">
                <template v-if="(row.ttfbMs && row.ttfbMs > 0) || (row.downloadBps && row.downloadBps > 0)">
                  <span><em class="k">TTFB</em> <strong :class="ttfbTierClass(row.ttfbMs)">{{ formatTtfb(row.ttfbMs) }}</strong></span>
                  <span class="sep">·</span>
                  <span><em class="k">下载</em> <strong>{{ formatDownloadSpeed(row.downloadBps) }}</strong></span>
                </template>
                <span v-else class="speed-failed">测速超时/不可达</span>
                <span v-if="formatSpeedTestedTime(row.speedTestedAt)" class="speed-time">{{ formatSpeedTestedTime(row.speedTestedAt) }}</span>
              </template>
              <span v-if="row.dnsTimeouts15m && row.dnsTimeouts15m > 0" class="dns-warn-chip">
                DNS超时 {{ row.dnsTimeouts15m }}次(15m)
              </span>
            </div>
            <div class="speed-strip-right">
              <span v-if="row.speedDiagnosis" class="diagnosis-pill" :data-diagnosis="row.speedDiagnosis">
                {{ speedDiagnosisLabel(row.speedDiagnosis) }}
              </span>
              <button
                type="button"
                class="speed-dismiss-btn"
                :data-speedtest-dismiss="row.id"
                title="关闭测速结果"
                aria-label="关闭测速结果"
                @click="dismissRowSpeed(row)"
              >
                ×
              </button>
            </div>
          </div>

          <!-- Row 4: Inline Protocol + Checked Time -->
          <div class="meta-bar">
            <div v-if="protocol === 'vless'" class="proto-inline">
              <span class="meta-label">协议</span>
              <select
                v-if="row.protocolMode"
                :data-protocol="row.id"
                :value="row.protocolMode"
                :disabled="protocolDisabled(row)"
                aria-label="公网协议"
                class="protocol-select"
                @change="changeProtocol(row, $event)"
              >
                <option v-for="mode in row.availableProtocolModes || allModes" :key="mode" :value="mode">
                  {{ protocolLabel(mode) }}
                </option>
              </select>
              <span v-else class="muted-cell">不可用</span>
            </div>
            <span class="checked-time mono">检测 {{ checkedAt(row.lastCheckedAt) }}</span>
          </div>

          <!-- Row 5: Active Exit Actions -->
          <div class="card-actions">
            <button
              :data-copy="row.id"
              class="act-btn primary"
              :disabled="copyDisabled(row)"
              @click="emit('copy', row)"
            >
              <AppIcon name="copy" :size="12" />
              <span>复制{{ protocol === 'vless' ? '节点' : '代理' }}</span>
            </button>
            <button
              :data-qr="row.id"
              class="act-btn icon-only"
              :disabled="copyDisabled(row)"
              title="本地生成二维码"
              aria-label="显示本地二维码"
              @click="emit('qr', row)"
            >
              <AppIcon name="qr" :size="13" />
            </button>
            <button
              :data-replace-active="row.id"
              class="act-btn accent"
              :disabled="isRowBusy(row)"
              title="先建后拆替换当前运行出口节点（保留公网端口与入站）"
              @click="emit('replace-active', row)"
            >
              <AppIcon name="swap" :size="12" />
              <span>更换出口</span>
            </button>
            <button
              v-if="row.status === 'ready'"
              :data-check="row.id"
              class="act-btn"
              :disabled="isRowBusy(row)"
              title="重新检测当前出口"
              @click="emit('check', row)"
            >
              <AppIcon name="refresh" :size="12" />
              <span>{{ props.busyRowIds?.includes(row.id) && !isSpeedtestingRow(row) ? '检测中' : '检测' }}</span>
            </button>
            <button
              v-if="row.status === 'ready'"
              :data-speedtest="row.id"
              class="act-btn"
              :disabled="isRowBusy(row) || isSpeedtestingRow(row)"
              title="服务端实测该出口 TTFB、下载速度与 DNS 状态"
              @click="triggerRowSpeedtest(row)"
            >
              <AppIcon name="activity" :size="12" />
              <span>{{ isSpeedtestingRow(row) ? '测速中' : '测速' }}</span>
            </button>
            <button
              v-else-if="row.status === 'repair_required' || row.status === 'degraded'"
              :data-repair="row.id"
              class="act-btn danger"
              :disabled="isRowBusy(row)"
              :title="automaticRepairFinished(row) ? '复核当前状态，并查看专属备用恢复进度' : '检测节点；后台确认失效后优先由专属热备用接替'"
              @click="emit('check', row)"
            >
              {{ props.busyRowIds?.includes(row.id) ? '处理中' : automaticRepairFinished(row) ? '复核状态' : '检测并自动修复' }}
            </button>
          </div>

          <!-- Row 6: Dedicated Standby (Hairline Divider, Zero Nested Dashed Box) -->
          <div
            class="card-standby"
            :data-standby-cell="row.id"
            :data-standby-summary="standbyFor(row)?.index"
          >
            <div class="standby-top">
              <div class="standby-left">
                <span class="standby-kicker">热备</span>
                <span
                  v-if="standbyFor(row)"
                  class="standby-state"
                  :data-standby-status="row.id"
                  :data-state="standbyFor(row)?.status"
                >
                  {{ standbyStatusLabel(standbyFor(row)) }}
                </span>
                <span v-else class="muted-cell">—</span>
                <span v-if="standbyFor(row)" class="standby-ip mono">
                  {{ standbyCountryText(standbyFor(row)) }} · {{ standbyIpText(standbyFor(row)) }}
                </span>
                <span
                  v-if="standbyFor(row)?.quality_score && standbyFor(row)!.quality_score! > 0"
                  :data-standby-quality="row.id"
                  class="quality-wrap"
                  :title="standbyQualityTooltip(standbyFor(row))"
                >
                  <span :class="['quality-badge', 'mini', 'mono', qualityTier(standbyFor(row)?.quality_score)]">
                    {{ Math.round(standbyFor(row)!.quality_score!) }} 分
                  </span>
                  <span v-if="standbyFor(row)?.proto" :class="['proto-tag', 'mini', 'mono', standbyFor(row)?.proto]">
                    {{ standbyFor(row)?.proto?.toUpperCase() }}
                  </span>
                </span>
              </div>
              <div class="standby-right">
                <small
                  v-if="standbyFor(row)?.is_favorite && standbyFor(row)?.favorite_note"
                  class="fav-note-chip"
                  :title="standbyFor(row)?.favorite_note"
                >
                  {{ standbyFor(row)?.favorite_note }}
                </small>
                <button
                  v-if="standbyFor(row)?.node_id"
                  type="button"
                  class="star-btn small"
                  :class="{ active: standbyFor(row)?.is_favorite }"
                  :data-standby-favorite="row.id"
                  :disabled="isRowBusy(row)"
                  :title="standbyFor(row)?.is_favorite ? (standbyFor(row)?.favorite_note ? `已收藏：${standbyFor(row)?.favorite_note}（点击取消）` : '已收藏（点击取消）') : '收藏此热备节点'"
                  @click="toggleStandbyFavorite(standbyFor(row)!)"
                >
                  {{ standbyFor(row)?.is_favorite ? '★' : '☆' }}
                </button>
              </div>
            </div>

            <div
              v-if="showStandbySpeedTelemetry(standbyFor(row))"
              :data-standby-speed-info="row.id"
              class="standby-speed-row mono"
              :title="speedDiagnosisTooltip({
                ttfbMs: standbyFor(row)?.ttfb_ms,
                downloadBps: standbyFor(row)?.download_bps,
                dnsTimeouts15m: standbyFor(row)?.dns_timeouts_15m,
                testedAt: standbyFor(row)?.speed_tested_at,
                diagnosis: standbyFor(row)?.speed_diagnosis,
              })"
            >
              <div class="standby-speed-metrics">
                <span v-if="standbyFor(row)?.speed_tested_at && standbyFor(row)!.speed_tested_at! > 0">
                  <template v-if="(standbyFor(row)?.ttfb_ms && standbyFor(row)!.ttfb_ms! > 0) || (standbyFor(row)?.download_bps && standbyFor(row)!.download_bps! > 0)">
                    TTFB <strong :class="ttfbTierClass(standbyFor(row)?.ttfb_ms)">{{ formatTtfb(standbyFor(row)?.ttfb_ms) }}</strong>
                    · <strong>{{ formatDownloadSpeed(standbyFor(row)?.download_bps) }}</strong>
                  </template>
                  <span v-else class="speed-failed">测速超时</span>
                </span>
                <span v-if="standbyFor(row)?.dns_timeouts_15m && standbyFor(row)!.dns_timeouts_15m! > 0" class="dns-warn-chip mini">
                  DNS超时 {{ standbyFor(row)!.dns_timeouts_15m }}次
                </span>
              </div>
              <div class="speed-strip-right">
                <span v-if="standbyFor(row)?.speed_diagnosis" class="diagnosis-pill mini" :data-diagnosis="standbyFor(row)?.speed_diagnosis">
                  {{ speedDiagnosisLabel(standbyFor(row)?.speed_diagnosis) }}
                </span>
                <button
                  type="button"
                  class="speed-dismiss-btn mini"
                  :data-standby-speedtest-dismiss="row.id"
                  title="关闭热备测速结果"
                  aria-label="关闭热备测速结果"
                  @click="dismissStandbySpeed(standbyFor(row)!)"
                >
                  ×
                </button>
              </div>
            </div>

            <div v-if="standbyFor(row) && standbyFor(row)?.status !== 'disabled'" class="standby-bottom">
              <div class="standby-actions">
                <button
                  v-if="standbyFor(row)?.status === 'ready' && standbyFor(row)?.egress_ok"
                  type="button"
                  class="sb-btn promote"
                  :data-standby-promote="row.id"
                  :disabled="isRowBusy(row)"
                  title="手动提前将此专属热备切换为当前运行出口"
                  @click="emit('standby-promote', row, standbyFor(row)!)"
                >
                  提前切换
                </button>
                <button
                  type="button"
                  class="sb-btn"
                  :data-standby-manual="row.id"
                  :disabled="isRowBusy(row)"
                  title="单独更换此出口位的专属热备节点或重新触发恢复"
                  @click="emit('standby-manual', row)"
                >
                  更换热备
                </button>
                <button
                  v-if="standbyFor(row)?.status === 'ready' && standbyFor(row)?.egress_ok"
                  type="button"
                  class="sb-btn"
                  :data-standby-speedtest="row.id"
                  :disabled="isRowBusy(row) || isSpeedtestingStandby(standbyFor(row))"
                  title="对专属热备执行按需服务端流式测速"
                  @click="triggerStandbySpeedtest(row, standbyFor(row)!)"
                >
                  {{ isSpeedtestingStandby(standbyFor(row)) ? '测速中' : '测速' }}
                </button>
              </div>
              <small :class="standbyFor(row)?.egress_ok ? 'egress-ok' : 'muted-cell'">
                {{ standbyFor(row)?.egress_ok ? '真实出口有效' : '真实出口未就绪' }}
              </small>
            </div>
          </div>
        </article>
      </div>
    </section>

    <!-- Zone 2: 候选节点池高密度数据表（内嵌筛选与单节点按需实机测速） -->
    <section class="candidate-section" aria-label="候选节点池">
      <div class="candidate-shell">
        <div class="candidate-head">
          <div class="zone-title-wrap">
            <h2>候选节点池</h2>
            <span class="zone-count mono">
              {{ totalCandidateCount }}
              <template v-if="extraFavoriteRows.length > 0"> · 置顶收藏 {{ extraFavoriteRows.length }}</template>
            </span>
          </div>
          <slot name="candidate-stats" />
        </div>

        <div v-if="$slots['candidate-filters']" class="candidate-filters-bar">
          <slot name="candidate-filters" />
        </div>

        <div class="table-wrap">
          <table v-if="totalCandidateCount > 0">
            <thead>
              <tr>
                <th>国家与地区</th>
                <th>IP 类型</th>
                <th>出口 / 节点 IP</th>
                <th>候选延迟</th>
                <th>优选评分</th>
                <th>实机测速</th>
                <th>状态</th>
                <th>最近检测</th>
              </tr>
            </thead>
            <tbody>
              <!-- 1. 在线可选的收藏候选（最高优先级） -->
              <tr v-for="row in favoriteCandidateRows" :key="row.id" data-pool-row :data-row-id="row.id" class="favorite-row">
                <td class="country-cell">
                  <div class="country-content">
                    <button
                      type="button"
                      class="star-btn small active"
                      :data-favorite-toggle="row.id"
                      :disabled="isRowBusy(row)"
                      :title="row.favoriteNote ? `已收藏：${row.favoriteNote}（点击取消）` : '已收藏（点击取消）'"
                      aria-label="取消收藏"
                      @click="toggleRowFavorite(row)"
                    >
                      ★
                    </button>
                    <span class="country-code mini mono">{{ row.countryCode }}</span>
                    <strong>{{ countryName(row) }}</strong>
                    <small v-if="row.favoriteNote" class="fav-note-chip" :title="row.favoriteNote">{{ row.favoriteNote }}</small>
                  </div>
                </td>
                <td class="type-cell">
                  <span class="type-chip" :data-type="typeKey(row)" :title="typeTooltip(row)">{{ typeLabel(row) }}</span>
                </td>
                <td class="ip-cell" :data-row-ip="row.id" :data-ip-source="ipSource(row)">
                  <code class="mono">{{ ipText(row) }}</code>
                </td>
                <td class="latency-cell">
                  <span :class="['mono', latencyTierClass(displayLatency(row))]">
                    {{ displayLatency(row) ? `${displayLatency(row)} ms` : '—' }}
                  </span>
                </td>
                <td class="quality-cell" :data-row-quality="row.id">
                  <div class="quality-wrap" :title="qualityTooltip(row)">
                    <span v-if="row.qualityScore && row.qualityScore > 0" :class="['quality-badge', 'mono', qualityTier(row.qualityScore)]">
                      {{ Math.round(row.qualityScore) }} 分
                    </span>
                    <span v-else class="quality-badge muted">—</span>
                    <span v-if="row.proto" :class="['proto-tag', 'mono', row.proto]">{{ row.proto.toUpperCase() }}</span>
                  </div>
                </td>
                <td class="speedtest-cell">
                  <div class="cand-speed-wrap">
                    <template v-if="showRowSpeedTelemetry(row)">
                      <span
                        :data-row-speedtest="row.id"
                        class="cand-speed-metrics mono"
                        :title="speedDiagnosisTooltip({ ttfbMs: row.ttfbMs, downloadBps: row.downloadBps, testedAt: row.speedTestedAt, diagnosis: row.speedDiagnosis })"
                      >
                        <template v-if="(row.ttfbMs && row.ttfbMs > 0) || (row.downloadBps && row.downloadBps > 0)">
                          <strong :class="ttfbTierClass(row.ttfbMs)">{{ formatTtfb(row.ttfbMs) }}</strong>
                          · {{ formatDownloadSpeed(row.downloadBps) }}
                        </template>
                        <span v-else class="speed-failed">超时</span>
                      </span>
                      <span v-if="row.speedDiagnosis" class="diagnosis-pill mini" :data-diagnosis="row.speedDiagnosis">
                        {{ speedDiagnosisLabel(row.speedDiagnosis) }}
                      </span>
                      <button
                        type="button"
                        class="cand-speed-btn"
                        :data-speedtest="row.id"
                        :disabled="isRowBusy(row) || isAnySpeedtestRunning"
                        title="重新临时隧道实机测速（60秒内复用缓存）"
                        @click="triggerRowSpeedtest(row)"
                      >
                        {{ isSpeedtestingRow(row) ? '测速中' : '重测' }}
                      </button>
                      <button
                        type="button"
                        class="speed-dismiss-btn mini"
                        :data-speedtest-dismiss="row.id"
                        title="关闭测速结果"
                        @click="dismissRowSpeed(row)"
                      >
                        ×
                      </button>
                    </template>
                    <button
                      v-else
                      type="button"
                      class="cand-speed-btn"
                      :data-speedtest="row.id"
                      :disabled="isRowBusy(row) || isAnySpeedtestRunning"
                      title="拉起隔离临时隧道实测该候选节点 TTFB 与下载速度（约 4–10 秒）"
                      @click="triggerRowSpeedtest(row)"
                    >
                      <AppIcon name="activity" :size="11" />
                      <span>{{ isSpeedtestingRow(row) ? '测速中…' : '测速' }}</span>
                    </button>
                  </div>
                </td>
                <td class="status-cell">
                  <div class="status-content">
                    <span class="status-pill" :data-status="poolStatusGroup(row.status)" :data-row-status="row.id">
                      <i />{{ poolStatusLabel(row.status) }}
                    </span>
                    <small v-if="poolStatusDetail(row)" class="status-detail" :data-row-detail="row.id">
                      {{ poolStatusDetail(row) }}
                    </small>
                  </div>
                </td>
                <td class="muted-cell checked-cell mono">{{ checkedAt(row.lastCheckedAt) }}</td>
              </tr>

              <!-- 2. 其他已收藏节点（当前使用中或暂离线，置顶展示） -->
              <tr
                v-for="fav in extraFavoriteRows"
                :key="`fav-${fav.id}`"
                data-favorite-pool-row
                :data-favorite-row-id="fav.id"
                :class="['favorite-row', { 'favorite-offline': !fav.online }]"
              >
                <td class="country-cell">
                  <div class="country-content">
                    <button
                      type="button"
                      class="star-btn small active"
                      :data-favorite-toggle="fav.id"
                      :disabled="busy !== ''"
                      :title="fav.note ? `已收藏：${fav.note}（点击取消）` : '已收藏（点击取消）'"
                      aria-label="取消收藏"
                      @click="toggleExtraFavorite(fav)"
                    >
                      ★
                    </button>
                    <span class="country-code mini mono">{{ fav.country_short || '—' }}</span>
                    <strong>{{ favCountryName(fav) }}</strong>
                    <small v-if="fav.note" class="fav-note-chip" :title="fav.note">{{ fav.note }}</small>
                  </div>
                </td>
                <td class="type-cell">
                  <span class="type-chip" :data-type="favTypeKey(fav)">{{ favTypeLabel(fav) }}</span>
                </td>
                <td class="ip-cell">
                  <code class="mono">{{ fav.exit_ip || fav.ip || '—' }}</code>
                </td>
                <td class="latency-cell">
                  <span :class="['mono', latencyTierClass(fav.latency_ms || 0)]">
                    {{ fav.latency_ms && fav.latency_ms > 0 ? `${fav.latency_ms} ms` : '—' }}
                  </span>
                </td>
                <td class="quality-cell">
                  <div class="quality-wrap" :title="favQualityTooltip(fav)">
                    <span v-if="fav.quality_score && fav.quality_score > 0" :class="['quality-badge', 'mono', qualityTier(fav.quality_score)]">
                      {{ Math.round(fav.quality_score) }} 分
                    </span>
                    <span v-else class="quality-badge muted">—</span>
                    <span v-if="fav.proto" :class="['proto-tag', 'mono', fav.proto]">{{ fav.proto.toUpperCase() }}</span>
                  </div>
                </td>
                <td class="speedtest-cell">
                  <span class="muted-cell">—</span>
                </td>
                <td class="status-cell">
                  <div class="status-content">
                    <span class="status-pill" :data-status="fav.online ? 'ready' : 'standby'">
                      <i />{{ fav.online ? (favUsageLabel(fav.in_use_by) || '在线') : '暂离线' }}
                    </span>
                    <small v-if="!fav.online" class="status-detail">上线优先连接</small>
                  </div>
                </td>
                <td class="muted-cell checked-cell mono">{{ favLastSeen(fav.last_seen_at) }}</td>
              </tr>

              <!-- 3. 其余可选候选节点 -->
              <tr v-for="row in regularCandidateRows" :key="row.id" data-pool-row :data-row-id="row.id">
                <td class="country-cell">
                  <div class="country-content">
                    <button
                      type="button"
                      class="star-btn small"
                      :class="{ active: row.isFavorite }"
                      :data-favorite-toggle="row.id"
                      :disabled="isRowBusy(row)"
                      title="收藏该节点"
                      aria-label="收藏节点"
                      @click="toggleRowFavorite(row)"
                    >
                      ☆
                    </button>
                    <span class="country-code mini mono">{{ row.countryCode }}</span>
                    <strong>{{ countryName(row) }}</strong>
                  </div>
                </td>
                <td class="type-cell">
                  <span class="type-chip" :data-type="typeKey(row)" :title="typeTooltip(row)">{{ typeLabel(row) }}</span>
                </td>
                <td class="ip-cell" :data-row-ip="row.id" :data-ip-source="ipSource(row)">
                  <code class="mono">{{ ipText(row) }}</code>
                </td>
                <td class="latency-cell">
                  <span :class="['mono', latencyTierClass(displayLatency(row))]">
                    {{ displayLatency(row) ? `${displayLatency(row)} ms` : '—' }}
                  </span>
                </td>
                <td class="quality-cell" :data-row-quality="row.id">
                  <div class="quality-wrap" :title="qualityTooltip(row)">
                    <span v-if="row.qualityScore && row.qualityScore > 0" :class="['quality-badge', 'mono', qualityTier(row.qualityScore)]">
                      {{ Math.round(row.qualityScore) }} 分
                    </span>
                    <span v-else class="quality-badge muted">—</span>
                    <span v-if="row.proto" :class="['proto-tag', 'mono', row.proto]">{{ row.proto.toUpperCase() }}</span>
                  </div>
                </td>
                <td class="speedtest-cell">
                  <div class="cand-speed-wrap">
                    <template v-if="showRowSpeedTelemetry(row)">
                      <span
                        :data-row-speedtest="row.id"
                        class="cand-speed-metrics mono"
                        :title="speedDiagnosisTooltip({ ttfbMs: row.ttfbMs, downloadBps: row.downloadBps, testedAt: row.speedTestedAt, diagnosis: row.speedDiagnosis })"
                      >
                        <template v-if="(row.ttfbMs && row.ttfbMs > 0) || (row.downloadBps && row.downloadBps > 0)">
                          <strong :class="ttfbTierClass(row.ttfbMs)">{{ formatTtfb(row.ttfbMs) }}</strong>
                          · {{ formatDownloadSpeed(row.downloadBps) }}
                        </template>
                        <span v-else class="speed-failed">超时</span>
                      </span>
                      <span v-if="row.speedDiagnosis" class="diagnosis-pill mini" :data-diagnosis="row.speedDiagnosis">
                        {{ speedDiagnosisLabel(row.speedDiagnosis) }}
                      </span>
                      <button
                        type="button"
                        class="cand-speed-btn"
                        :data-speedtest="row.id"
                        :disabled="isRowBusy(row) || isAnySpeedtestRunning"
                        title="重新临时隧道实机测速（60秒内复用缓存）"
                        @click="triggerRowSpeedtest(row)"
                      >
                        {{ isSpeedtestingRow(row) ? '测速中' : '重测' }}
                      </button>
                      <button
                        type="button"
                        class="speed-dismiss-btn mini"
                        :data-speedtest-dismiss="row.id"
                        title="关闭测速结果"
                        @click="dismissRowSpeed(row)"
                      >
                        ×
                      </button>
                    </template>
                    <button
                      v-else-if="row.status === 'standby'"
                      type="button"
                      class="cand-speed-btn"
                      :data-speedtest="row.id"
                      :disabled="isRowBusy(row) || isAnySpeedtestRunning"
                      title="拉起隔离临时隧道实测该候选节点 TTFB 与下载速度（约 4–10 秒）"
                      @click="triggerRowSpeedtest(row)"
                    >
                      <AppIcon name="activity" :size="11" />
                      <span>{{ isSpeedtestingRow(row) ? '测速中…' : '测速' }}</span>
                    </button>
                    <span v-else class="muted-cell">—</span>
                  </div>
                </td>
                <td class="status-cell">
                  <div class="status-content">
                    <span class="status-pill" :data-status="poolStatusGroup(row.status)" :data-row-status="row.id">
                      <i />{{ poolStatusLabel(row.status) }}
                    </span>
                    <small v-if="poolStatusDetail(row)" class="status-detail" :data-row-detail="row.id">
                      {{ poolStatusDetail(row) }}
                    </small>
                  </div>
                </td>
                <td class="muted-cell checked-cell mono">{{ checkedAt(row.lastCheckedAt) }}</td>
              </tr>
            </tbody>
          </table>
          <div v-else class="empty">
            <strong>{{ rows.length === 0 ? '没有符合条件的代理' : '当前筛选下没有候选节点' }}</strong>
            <span>调整筛选条件、清空关键词，或刷新国家节点池获取最新候选。</span>
          </div>
        </div>
      </div>
    </section>
  </div>
</template>

<style scoped>
.pool-zones {
  display: grid;
  gap: 16px;
  min-width: 0;
}

.pool-zones > section {
  min-width: 0;
}

.zone-header.compact {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 8px;
}

.zone-title-wrap {
  display: inline-flex;
  align-items: center;
  gap: 7px;
}

.zone-pulse {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--accent);
  box-shadow: 0 0 8px var(--accent);
}

.zone-title-wrap h2 {
  margin: 0;
  font-size: 13.5px;
  font-weight: 700;
  letter-spacing: -0.01em;
}

.zone-count {
  padding: 1px 6px;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: var(--subtle);
  color: var(--muted-text);
  font-size: 11px;
  font-weight: 650;
}

.zone-hint {
  color: var(--muted-text);
  font-size: 11.5px;
}

/* Zone 1: Cyber-Tech Compact Exit Cards */
.exit-card-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 10px;
  min-width: 0;
}

.exit-card {
  position: relative;
  display: grid;
  gap: 8px;
  min-width: 0;
  padding: 12px 13px 11px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--panel);
  box-shadow: var(--shadow-card);
  overflow: hidden;
  transition: border-color 0.15s ease, box-shadow 0.15s ease;
}

.exit-card::before {
  content: '';
  position: absolute;
  top: 0;
  left: 0;
  right: 0;
  height: 2px;
  background: linear-gradient(90deg, var(--accent), var(--accent-2));
  opacity: 0.72;
}

.exit-card[data-card-status="ready"]::before {
  background: linear-gradient(90deg, var(--healthy), var(--accent));
}

.exit-card[data-card-status="fault"]::before {
  background: var(--danger);
  opacity: 0.95;
}

.exit-card[data-card-status="fault"] {
  border-color: color-mix(in srgb, var(--danger) 45%, var(--border));
}

.exit-card:hover {
  border-color: var(--border-strong);
  box-shadow: var(--tech-glow);
}

.card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.card-identity {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
  min-width: 0;
}

.country-name {
  font-size: 13.5px;
  font-weight: 700;
}

.country-code {
  display: inline-grid;
  place-items: center;
  width: 24px;
  height: 20px;
  border-radius: 5px;
  border: 1px solid color-mix(in srgb, var(--accent) 32%, var(--border));
  background: var(--accent-soft);
  color: var(--accent);
  font-size: 10px;
  font-weight: 800;
  flex: none;
}

.country-code.mini {
  width: 22px;
  height: 18px;
  font-size: 9.5px;
}

.slot-chip {
  padding: 1px 6px;
  border-radius: 4px;
  border: 1px solid color-mix(in srgb, var(--accent) 28%, var(--border));
  background: var(--accent-soft);
  color: var(--accent);
  font-size: 10.5px;
  font-weight: 700;
  white-space: nowrap;
}

.slot-chip.main {
  border-color: color-mix(in srgb, var(--accent-2) 45%, var(--border));
  background: color-mix(in srgb, var(--accent-2) 15%, var(--panel));
  color: var(--accent);
}

.type-chip {
  padding: 1px 6px;
  border-radius: 4px;
  border: 1px solid var(--border);
  background: var(--subtle);
  font-size: 10.5px;
  font-weight: 650;
  white-space: nowrap;
}

.type-chip[data-type="residential"] {
  border-color: color-mix(in srgb, var(--residential-fg) 32%, transparent);
  color: var(--residential-fg);
  background: var(--residential-bg);
}

.type-chip[data-type="datacenter"] {
  border-color: color-mix(in srgb, var(--datacenter-fg) 30%, transparent);
  color: var(--datacenter-fg);
  background: var(--datacenter-bg);
}

.type-chip[data-type="proxy"] {
  border-color: color-mix(in srgb, var(--warning) 35%, transparent);
  color: var(--warning);
  background: var(--warning-soft);
}

.star-btn {
  display: inline-grid;
  place-items: center;
  width: 20px;
  height: 20px;
  min-height: 20px;
  padding: 0;
  border: 1px solid transparent;
  border-radius: 4px;
  background: transparent;
  color: var(--muted-text);
  font-size: 14px;
  line-height: 1;
  cursor: pointer;
}

.star-btn.small {
  width: 19px;
  height: 19px;
  min-height: 19px;
  font-size: 13px;
}

.star-btn:hover {
  filter: none;
  box-shadow: none;
  border-color: var(--border);
  background: var(--subtle);
}

.star-btn.active {
  color: #f59e0b;
}

.status-stack {
  flex: none;
}

.status-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 2px 7px;
  border-radius: 999px;
  background: var(--subtle);
  font-size: 10.5px;
  font-weight: 650;
  white-space: nowrap;
}

.status-pill i {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--warning);
}

.status-pill[data-status="ready"] {
  background: var(--healthy-soft);
  color: var(--healthy);
}

.status-pill[data-status="ready"] i {
  background: var(--healthy);
  box-shadow: var(--healthy-glow);
}

.status-pill[data-status="standby"] {
  background: var(--subtle);
  color: var(--muted-text);
}

.status-pill[data-status="standby"] i {
  background: var(--muted-text);
}

.status-pill[data-status="fault"] {
  background: var(--danger-soft);
  color: var(--danger);
}

.status-pill[data-status="fault"] i {
  background: var(--danger);
}

.status-detail-bar {
  color: var(--warning);
  font-size: 11px;
  line-height: 1.3;
}

/* Telemetry Row */
.telemetry-line {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 0;
  border-top: 1px solid var(--border-soft);
  border-bottom: 1px solid var(--border-soft);
}

.ip-block {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 6px;
  min-width: 0;
}

.exit-ip {
  color: var(--text);
  font-size: 13.5px;
  font-weight: 700;
  letter-spacing: -0.01em;
}

.port-chip {
  color: var(--muted-text);
  font-size: 10.5px;
}

.telemetry-right {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex: none;
}

.latency-inline {
  font-size: 11.5px;
}

/* Speedtest Strip */
.card-speed-strip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 4px 6px 4px 8px;
  border: 1px solid color-mix(in srgb, var(--accent) 26%, var(--border));
  border-radius: 6px;
  background: color-mix(in srgb, var(--accent) 6%, var(--panel));
  font-size: 11px;
}

.speed-strip-metrics {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
  min-width: 0;
}

.speed-strip-metrics .k {
  font-style: normal;
  color: var(--muted-text);
  font-size: 10px;
}

.speed-strip-metrics .sep,
.speed-time {
  color: var(--muted-text);
  font-size: 10px;
}

.speed-strip-right {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  flex: none;
}

.speed-failed {
  color: var(--danger);
  font-weight: 650;
}

.dns-warn-chip {
  padding: 0 5px;
  border-radius: 4px;
  background: var(--warning-soft);
  color: var(--warning);
  font-size: 10px;
  font-weight: 650;
}

.diagnosis-pill {
  padding: 1px 6px;
  border-radius: 4px;
  font-size: 10px;
  font-weight: 700;
  white-space: nowrap;
}

.diagnosis-pill.mini {
  padding: 0 5px;
  font-size: 9.5px;
}

.diagnosis-pill[data-diagnosis="healthy"] {
  background: var(--healthy-soft);
  color: var(--healthy);
}

.diagnosis-pill[data-diagnosis="slow"] {
  background: var(--warning-soft);
  color: var(--warning);
}

.diagnosis-pill[data-diagnosis="congested"] {
  background: var(--danger-soft);
  color: var(--danger);
}

.speed-dismiss-btn {
  display: inline-grid;
  place-items: center;
  width: 18px;
  height: 18px;
  min-height: 18px;
  padding: 0;
  border: 1px solid transparent;
  border-radius: 4px;
  background: transparent;
  color: var(--muted-text);
  font-size: 13px;
  line-height: 1;
}

.speed-dismiss-btn:hover {
  filter: none;
  box-shadow: none;
  border-color: var(--border);
  background: var(--panel);
  color: var(--text);
}

/* Meta Bar */
.meta-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.proto-inline {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.meta-label {
  color: var(--muted-text);
  font-size: 11px;
  font-weight: 600;
}

.protocol-select {
  height: 25px;
  min-width: 122px;
  padding: 0 6px;
  border: 1px solid var(--border);
  border-radius: 5px;
  background: var(--input);
  color: var(--text);
  font: inherit;
  font-size: 11.5px;
  font-weight: 600;
}

.checked-time {
  color: var(--muted-text);
  font-size: 10.5px;
  margin-left: auto;
}

/* Active Exit Actions */
.card-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
}

.act-btn {
  min-height: 26px;
  height: 26px;
  padding: 0 8px;
  border: 1px solid var(--border);
  border-radius: 5px;
  background: var(--subtle);
  color: var(--text);
  font-size: 11.5px;
  font-weight: 600;
  gap: 4px;
}

.act-btn:hover:not(:disabled) {
  filter: none;
  box-shadow: none;
  border-color: var(--border-strong);
  background: var(--hover);
}

.act-btn.primary {
  border-color: color-mix(in srgb, var(--accent) 50%, transparent);
  background: linear-gradient(135deg, var(--accent), var(--accent-2));
  color: #ffffff;
}

.act-btn.primary:hover:not(:disabled) {
  filter: brightness(1.08);
  box-shadow: var(--tech-glow);
}

.act-btn.icon-only {
  width: 26px;
  padding: 0;
}

.act-btn.accent {
  border-color: color-mix(in srgb, var(--accent) 36%, var(--border));
  color: var(--accent);
  background: var(--accent-soft);
}

.act-btn.danger {
  border-color: color-mix(in srgb, var(--danger) 42%, var(--border));
  color: var(--danger);
  background: var(--danger-soft);
}

/* Dedicated Standby Section */
.card-standby {
  display: grid;
  gap: 5px;
  padding-top: 8px;
  border-top: 1px solid var(--border);
}

.standby-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  min-width: 0;
}

.standby-left {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
  min-width: 0;
  font-size: 11px;
}

.standby-right {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  flex: none;
}

.standby-kicker {
  color: var(--muted-text);
  font-size: 10.5px;
  font-weight: 700;
}

.standby-state {
  padding: 1px 6px;
  border-radius: 4px;
  background: var(--subtle);
  color: var(--muted-text);
  font-size: 10px;
  font-weight: 700;
}

.standby-state[data-state="ready"] {
  background: var(--healthy-soft);
  color: var(--healthy);
}

.standby-state[data-state="waiting_manual"],
.standby-state[data-state="degraded"] {
  background: var(--danger-soft);
  color: var(--danger);
}

.standby-ip {
  color: var(--text-secondary);
  font-size: 11px;
}

.standby-speed-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 3px 6px;
  border-radius: 5px;
  background: var(--subtle);
  font-size: 10.5px;
  color: var(--text-secondary);
}

.standby-speed-metrics {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
}

.standby-bottom {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.standby-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
}

.sb-btn {
  min-height: 23px;
  height: 23px;
  padding: 0 7px;
  border: 1px solid var(--border);
  border-radius: 4px;
  background: transparent;
  color: var(--text-secondary);
  font-size: 11px;
  font-weight: 600;
}

.sb-btn:hover:not(:disabled) {
  filter: none;
  box-shadow: none;
  border-color: var(--border-strong);
  color: var(--text);
  background: var(--hover);
}

.sb-btn.promote {
  border-color: color-mix(in srgb, var(--accent) 40%, var(--border));
  background: var(--accent-soft);
  color: var(--accent);
}

.sb-btn.promote:hover:not(:disabled) {
  background: var(--accent);
  color: #ffffff;
}

.egress-ok {
  color: var(--healthy);
  font-size: 10.5px;
  font-weight: 600;
  white-space: nowrap;
}

.fav-mini-badge,
.fav-note-chip {
  padding: 0 5px;
  border-radius: 4px;
  background: var(--warning-soft);
  color: var(--warning);
  font-size: 10px;
  font-weight: 650;
  max-width: 110px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

/* Zone 2: Candidate Table Shell */
.candidate-shell {
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--panel);
  box-shadow: var(--shadow-soft);
  overflow: hidden;
}

.candidate-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 12px;
  padding: 9px 12px;
  border-bottom: 1px solid var(--border-soft);
  background: var(--subtle);
}

.candidate-filters-bar {
  padding: 8px 12px;
  border-bottom: 1px solid var(--border-soft);
}

.table-wrap {
  width: 100%;
  max-width: 100%;
  overflow-x: auto;
}

table {
  width: 100%;
  min-width: 780px;
  border-collapse: collapse;
}

th {
  height: 32px;
  padding: 0 11px;
  border-bottom: 1px solid var(--border);
  background: color-mix(in srgb, var(--subtle) 65%, var(--panel));
  color: var(--muted-text);
  font-size: 11px;
  font-weight: 700;
  text-align: left;
  white-space: nowrap;
  letter-spacing: 0.02em;
}

td {
  height: 36px;
  vertical-align: middle;
  padding: 0 11px;
  border-bottom: 1px solid var(--border-soft);
  font-size: 12px;
  white-space: nowrap;
}

tbody tr:last-child td {
  border-bottom: 0;
}

tbody tr:hover {
  background: var(--hover);
}

tr.favorite-row {
  background: color-mix(in srgb, var(--warning) 4%, var(--panel));
}

tr.favorite-offline {
  opacity: 0.72;
}

.country-content,
.status-content,
.cand-speed-wrap {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.cand-speed-metrics {
  font-size: 11.5px;
  color: var(--text-secondary);
}

.cand-speed-btn {
  min-height: 22px;
  height: 22px;
  padding: 0 7px;
  border: 1px solid color-mix(in srgb, var(--accent) 34%, var(--border));
  border-radius: 4px;
  background: var(--accent-soft);
  color: var(--accent);
  font-size: 11px;
  font-weight: 600;
  gap: 3px;
}

.cand-speed-btn:hover:not(:disabled) {
  filter: none;
  box-shadow: none;
  background: var(--accent);
  color: #ffffff;
}

.status-detail {
  color: var(--muted-text);
  font-size: 10.5px;
}

.muted-cell {
  color: var(--muted-text);
  font-size: 11.5px;
}

.empty {
  display: grid;
  place-items: center;
  gap: 5px;
  padding: 36px 20px;
  color: var(--muted-text);
  text-align: center;
}

.empty strong {
  color: var(--text);
  font-size: 13px;
}

/* Quality & Proto Chips */
.quality-wrap {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.quality-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 38px;
  padding: 1px 5px;
  border-radius: 4px;
  font-size: 11px;
  font-weight: 700;
  border: 1px solid var(--border);
  background: var(--subtle);
  color: var(--text-secondary);
}

.quality-badge.mini {
  min-width: 32px;
  padding: 0 4px;
  font-size: 10px;
  line-height: 1.45;
}

.quality-badge.high {
  border-color: color-mix(in srgb, var(--healthy) 42%, transparent);
  background: var(--healthy-soft);
  color: var(--healthy);
}

.quality-badge.mid {
  border-color: color-mix(in srgb, var(--accent) 40%, transparent);
  background: var(--accent-soft);
  color: var(--accent);
}

.quality-badge.low,
.quality-badge.muted {
  color: var(--muted-text);
}

.proto-tag {
  display: inline-flex;
  align-items: center;
  padding: 1px 4px;
  border-radius: 4px;
  font-size: 9.5px;
  font-weight: 700;
  border: 1px solid var(--border);
  background: var(--subtle);
  color: var(--muted-text);
}

.proto-tag.mini {
  padding: 0 3px;
  font-size: 9px;
}

.proto-tag.udp {
  border-color: color-mix(in srgb, var(--healthy) 42%, transparent);
  background: var(--healthy-soft);
  color: var(--healthy);
}

@media (max-width: 1180px) {
  .exit-card-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (max-width: 760px) {
  .exit-card-grid {
    grid-template-columns: 1fr;
  }
  .zone-hint {
    display: none;
  }
}
</style>
