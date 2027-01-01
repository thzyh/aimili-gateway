<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { Activity, Gauge, Layers, PlusCircle, RefreshCw, ShieldCheck, SlidersHorizontal, X } from 'lucide-vue-next'
import CyberShell from '../components/CyberShell.vue'
import ExitSlotCard from '../components/ExitSlotCard.vue'
import CandidateTable from '../components/CandidateTable.vue'
import CountryFlag from '../components/CountryFlag.vue'
import ReplaceNodeModal from '../components/ReplaceNodeModal.vue'
import SwapStandbyModal from '../components/SwapStandbyModal.vue'
import FavoritesModal from '../components/FavoritesModal.vue'
import QrCodeModal from '../components/QrCodeModal.vue'
import IpInspectModal from '../components/IpInspectModal.vue'
import { useGateway } from '../composables/useGateway'
import { enrichSpeedtestWithClientLink, formatSmartSpeedToast } from '../utils/smartSpeedtest'
import {
  countryLabel,
  countryNameOnly,
  formatDecimalGB,
  formatGBValue,
  formatKBps,
  formatMbps,
  formatMs,
  slotDisplayLabel,
  v2Api,
  type CandidateEntry,
  type FavoriteView,
  type SpeedtestResult,
} from '../api/v2'

const {
  state,
  loadAll,
  loadFavorites,
  refreshPool,
  pushNotice,
  recordOverview,
  dismissSpeedtest,
  isSpeedtestVisible,
} = useGateway()

const vueRouter = useRouter()
const switchingStandby = ref(false)
const trafficTab = ref<'day1' | 'day7' | 'cycle'>('day7')
const refreshingOfficialTraffic = ref(false)
const batchTesting = ref(false)
const modalBusy = ref(false)
const swapBusy = ref(false)
const testingCandidateIds = reactive<Record<string, boolean>>({})
const testingSharedIds = reactive<Record<string, boolean>>({})
const ipInspectModal = ref<{ ip: string; label?: string } | null>(null)

function openIpInspect(ip = '', label = '') {
  ipInspectModal.value = { ip: ip.trim(), label: label.trim() || undefined }
}

const replaceModal = ref<{
  targetId: string
  mode: 'active' | 'standby' | 'shared'
  currentNodeId?: string
  desiredCountry?: string
} | null>(null)
const swapModalSlotId = ref<string | null>(null)
const favoritesOpen = ref(false)
const qrModal = ref<{ title: string; subtitle: string; uri: string } | null>(null)
const focusPoolCountry = ref('')
const focusPoolSeq = ref(0)

async function handleRefreshPool(country?: string) {
  const added = await refreshPool(country)
  if (country && added > 0) {
    focusPoolCountry.value = country.toUpperCase()
    focusPoolSeq.value += 1
  }
}

onMounted(() => {
  if (!state.overview) {
    void loadAll()
  }
})

const slots = computed(() => state.overview?.router?.slots ?? [])
const slotGridClass = computed(() => {
  const n = slots.value.length
  if (n <= 1) return 'grid auto-rows-fr grid-cols-1 gap-3'
  if (n === 2) return 'grid auto-rows-fr grid-cols-1 gap-3 md:grid-cols-2'
  if (n === 3) return 'grid auto-rows-fr grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-3'
  return 'grid auto-rows-fr grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-4'
})
const hostTraffic = computed(() => state.overview?.host_traffic ?? null)
const selectedTrafficWindow = computed(() => {
  const ht = hostTraffic.value
  if (!ht) return null
  if (trafficTab.value === 'day1') {
    return {
      label: '今日 (1天)',
      rx: ht.day1?.rx_bytes ?? 0,
      tx: ht.day1?.tx_bytes ?? 0,
      total: ht.day1?.total_bytes ?? 0,
      ratio: ht.day1?.ratio ?? 0,
    }
  }
  if (trafficTab.value === 'cycle') {
    const rx = ht.cycle?.rx_bytes ?? 0
    const tx = ht.cycle?.tx_bytes ?? 0
    const ratio = tx > 0 ? Math.round((rx / tx) * 100) / 100 : 0
    return {
      label: `本账期 (${ht.cycle?.cycle_start || '当月'} 起)`,
      rx,
      tx,
      total: rx + tx,
      ratio,
    }
  }
  return {
    label: `近 ${Math.max(ht.day7?.days_counted || 1, 1)} 天`,
    rx: ht.day7?.rx_bytes ?? 0,
    tx: ht.day7?.tx_bytes ?? 0,
    total: ht.day7?.total_bytes ?? 0,
    ratio: ht.day7?.ratio ?? 0,
  }
})
const officialTraffic = computed(() => hostTraffic.value?.official ?? null)
const officialTrafficReady = computed(() => Boolean(officialTraffic.value?.available))
const quotaProgressPct = computed(() => {
  const pct = officialTrafficReady.value
    ? (officialTraffic.value?.used_percent ?? 0)
    : (hostTraffic.value?.cycle?.used_percent ?? 0)
  if (!Number.isFinite(pct) || pct <= 0) return 0
  return Math.min(100, pct)
})

async function handleRefreshOfficialTraffic() {
  if (refreshingOfficialTraffic.value) return
  refreshingOfficialTraffic.value = true
  try {
    const res = await v2Api.testOfficialTraffic()
    await syncOverview()
    if (res.available) {
      pushNotice('success', `已同步 ${res.provider_label} 流量：已用 ${formatGBValue(res.used_gb)} / 剩余 ${formatGBValue(res.remaining_gb)}`)
    } else if (res.error) {
      pushNotice('error', res.error)
    }
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '同步官方流量失败')
  } finally {
    refreshingOfficialTraffic.value = false
  }
}
const slotIds = computed(() => slots.value.map((s) => s.slot_id))
const standbyMode = computed<'shared' | 'dedicated'>(() => state.overview?.router?.standby_mode ?? 'shared')
const sharedStandbys = computed(() => state.overview?.router?.shared_standbys ?? [])
const maxSessionAgeMin = computed(() => state.overview?.router?.max_session_age_min ?? 45)
const maxIdleNoiseKBps = computed(() => state.overview?.router?.max_idle_noise_kbps ?? 35)
const preferOpenVPN = computed(() => state.overview?.host_traffic?.cycle?.billing_mode === 'bidirectional')
const swapModalSlot = computed(() => slots.value.find((s) => s.slot_id === swapModalSlotId.value) ?? null)

// 方案 C 双翼状态条左翼：出口链路健康度实时摘要
const healthSummary = computed(() => {
  const list = slots.value
  const total = list.length
  const healthy = list.filter((s) => s.health === 'healthy' && s.active).length
  const pct = total > 0 ? Math.round((healthy / total) * 100) : 0
  const activeConns = list.reduce((sum, s) => sum + (s.active?.active_conns ?? 0), 0)
  const radius = 21
  const circumference = 2 * Math.PI * radius
  const dashOffset = circumference * (1 - pct / 100)
  return { total, healthy, pct, activeConns, radius, circumference, dashOffset }
})

const nodeUsageMap = computed<
  Record<
    string,
    {
      kind: 'active' | 'shared_standby' | 'dedicated_standby'
      label: string
      exit_ip?: string
      protocol?: string
      remote_port?: number
    }
  >
>(() => {
  const map: Record<
    string,
    {
      kind: 'active' | 'shared_standby' | 'dedicated_standby'
      label: string
      exit_ip?: string
      protocol?: string
      remote_port?: number
    }
  > = {}
  for (const sl of slots.value) {
    if (sl.active?.node_id) {
      map[sl.active.node_id] = {
        kind: 'active',
        label: slotDisplayLabel(sl.slot_id),
        exit_ip: sl.active.exit_ip || sl.active.ip,
        protocol: sl.active.protocol,
        remote_port: sl.active.remote_port,
      }
    }
    if (sl.dedicated_standby?.node_id && !map[sl.dedicated_standby.node_id]) {
      map[sl.dedicated_standby.node_id] = {
        kind: 'dedicated_standby',
        label: `${slotDisplayLabel(sl.slot_id)}热备`,
        exit_ip: sl.dedicated_standby.exit_ip || sl.dedicated_standby.ip,
        protocol: sl.dedicated_standby.protocol,
        remote_port: sl.dedicated_standby.remote_port,
      }
    }
  }
  sharedStandbys.value.forEach((st, idx) => {
    if (st.node_id && !map[st.node_id]) {
      map[st.node_id] = {
        kind: 'shared_standby',
        label: `热备 ${idx + 1}`,
        exit_ip: st.exit_ip || st.ip,
        protocol: st.protocol,
        remote_port: st.remote_port,
      }
    }
  })
  return map
})

const availableCountryCodes = computed(() => {
  const set = new Set<string>()
  for (const st of state.countries) {
    if (st.code) set.add(st.code.toUpperCase())
  }
  for (const c of state.candidates) {
    if (c.country) set.add(c.country.toUpperCase())
  }
  return Array.from(set).sort()
})

async function syncOverview() {
  const [ov, sub] = await Promise.all([
    v2Api.overview(),
    v2Api.subscriptionInfo().catch(() => null),
  ])
  recordOverview(ov)
  if (sub) state.subInfo = sub
}

async function handleSwap(slotId: string) {
  if (standbyMode.value === 'shared') {
    if (sharedStandbys.value.length === 0) {
      pushNotice('info', '共享热备池当前暂无已预热节点，请稍候后台补位')
      return
    }
    swapModalSlotId.value = slotId
    return
  }
  try {
    const res = await v2Api.swapSlot(slotId)
    pushNotice('success', `${slotDisplayLabel(slotId)} 已零拨号互换至 ${countryLabel(res.country)}`)
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '互换热备失败')
  }
}

async function handleConfirmSharedSwap(standbyNodeId: string) {
  const slotId = swapModalSlotId.value
  if (!slotId || swapBusy.value) return
  swapBusy.value = true
  try {
    const res = await v2Api.swapSlot(slotId, standbyNodeId)
    pushNotice('success', `${slotDisplayLabel(slotId)} 已互换至 ${countryLabel(res.country)}（${res.exit_ip || res.ip}）`)
    swapModalSlotId.value = null
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '互换共享热备失败')
  } finally {
    swapBusy.value = false
  }
}

function openReplaceModal(slotId: string, mode: 'active' | 'standby') {
  const sl = slots.value.find((s) => s.slot_id === slotId)
  replaceModal.value = {
    targetId: slotId,
    mode,
    currentNodeId: mode === 'standby' ? sl?.dedicated_standby?.node_id : sl?.active?.node_id,
    desiredCountry: sl?.desired_country || undefined,
  }
}

function openReplaceSharedModal(nodeId: string, country?: string) {
  replaceModal.value = {
    targetId: nodeId,
    mode: 'shared',
    currentNodeId: nodeId,
    desiredCountry: country || undefined,
  }
}

async function handleModalSelect(nodeId?: string, country?: string) {
  const modal = replaceModal.value
  if (!modal) return
  modalBusy.value = true
  try {
    if (modal.mode === 'standby') {
      const res = await v2Api.assignDedicatedStandby(modal.targetId, { node_id: nodeId, country })
      pushNotice('success', `${slotDisplayLabel(modal.targetId)} 专属热备已更新为 ${countryLabel(res.country)}（${res.exit_ip || res.ip}）`)
    } else if (modal.mode === 'shared') {
      const res = await v2Api.replaceSharedStandby(modal.targetId, { node_id: nodeId, country })
      pushNotice('success', `共享热备已替换为 ${countryLabel(res.country)}（${res.exit_ip || res.ip}）`)
    } else {
      const res = await v2Api.replaceSlot(modal.targetId, { node_id: nodeId, country })
      pushNotice('success', `${slotDisplayLabel(modal.targetId)} 已先建后拆切换至 ${countryLabel(res.country)}（${res.exit_ip || res.ip}）`)
    }
    replaceModal.value = null
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '节点切换失败，原健康隧道已保留')
  } finally {
    modalBusy.value = false
  }
}

async function handleSharedStandbySpeedtest(nodeId: string) {
  if (testingSharedIds[nodeId]) return
  testingSharedIds[nodeId] = true
  pushNotice('info', `正在测速共享热备 ${nodeId} 并自动识别本机链路…`)
  try {
    const raw = await v2Api.speedtestSharedStandby(nodeId)
    const res = await enrichSpeedtestWithClientLink(raw, slots.value)
    state.sharedStandbySpeedtests[nodeId] = res
    pushNotice('success', formatSmartSpeedToast(`共享热备 ${nodeId}`, res))
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '共享热备测速失败')
  } finally {
    testingSharedIds[nodeId] = false
  }
}

async function handleAssignFromTable(slotId: string, nodeId: string) {
  try {
    const res = await v2Api.replaceSlot(slotId, { node_id: nodeId })
    pushNotice('success', `${slotDisplayLabel(slotId)} 已先建后拆切换至 ${res.exit_ip || res.ip}`)
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '切换节点失败，已保留原健康出口')
  }
}

async function handleSlotCheck(slotId: string) {
  try {
    const res = await v2Api.checkSlot(slotId)
    pushNotice('success', `${slotDisplayLabel(slotId)} 连通正常：${res.exit_ip || res.ip}（${formatMs(res.ttfb_ms)}）`)
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '快速连通性检测失败')
  }
}

async function handleSlotForceRefresh(slotId: string) {
  pushNotice('info', `正在对 ${slotDisplayLabel(slotId)} 执行先建后拆防老化刷新…`)
  try {
    const res = await v2Api.refreshSlot(slotId)
    pushNotice('success', `${slotDisplayLabel(slotId)} 已无感刷新至第 ${res.generation} 代（${res.exit_ip || res.ip}）`)
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '主动刷新失败')
  }
}

async function handleSlotCountry(slotId: string, country: string) {
  try {
    await v2Api.setSlotCountry(slotId, country)
    pushNotice('success', country ? `${slotDisplayLabel(slotId)} 已偏好锁定 ${countryLabel(country)}` : `${slotDisplayLabel(slotId)} 已恢复不限国家`)
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '更新国家偏好失败')
  }
}

async function handleSlotProtocol(slotId: string, proto: 'vless_reality' | 'hysteria2') {
  try {
    const res = await v2Api.setSlotProtocol(slotId, proto)
    const label = proto === 'hysteria2' ? `Hysteria2（UDP :${res.public_port}）` : `VLESS REALITY（TCP :${res.public_port}）`
    pushNotice('success', `${slotDisplayLabel(slotId)} 已热切换为 ${label}，其他出口零中断`)
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '切换入站协议失败')
  }
}

async function handleSlotCopyLink(slotId: string) {
  try {
    const info = await v2Api.slotShare(slotId)
    await navigator.clipboard.writeText(info.uri)
    pushNotice('success', `已复制 ${slotDisplayLabel(slotId)} 单节点链接`)
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '复制节点链接失败')
  }
}

async function handleSlotShowQr(slotId: string) {
  try {
    const info = await v2Api.slotShare(slotId)
    qrModal.value = {
      title: `${slotDisplayLabel(slotId)} · 单节点二维码`,
      subtitle: `${countryLabel(info.country)} · 端口 :${info.public_port}`,
      uri: info.uri,
    }
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '获取节点二维码失败')
  }
}

async function handleSlotSpeedtest(slotId: string) {
  pushNotice('info', `正在对 ${slotDisplayLabel(slotId)} 执行智能链路测速（自动识别代理状态）…`)
  try {
    const raw = await v2Api.speedtestSlot(slotId)
    const res = await enrichSpeedtestWithClientLink(raw, slots.value, { slotId, forceRefreshLink: true })
    state.slotSpeedtests[slotId] = res
    pushNotice('success', formatSmartSpeedToast(slotDisplayLabel(slotId), res))
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '测速失败')
  }
}

async function handleBatchSpeedtest() {
  if (batchTesting.value) return
  batchTesting.value = true
  pushNotice('info', '正在逐条智能测速全部活跃出口并自动识别本机链路…')
  try {
    const res = await v2Api.speedtestAllSlots()
    let first = true
    for (const [sid, rec] of Object.entries(res.results ?? {})) {
      state.slotSpeedtests[sid] = await enrichSpeedtestWithClientLink(rec, slots.value, {
        slotId: sid,
        forceRefreshLink: first,
      })
      first = false
    }
    const okCnt = Object.keys(res.results ?? {}).length
    const errCnt = Object.keys(res.errors ?? {}).length
    pushNotice(
      errCnt > 0 ? 'info' : 'success',
      `全量测速完成：${okCnt} 条测速通过${errCnt > 0 ? `，${errCnt} 条异常或离线` : ''}`,
    )
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '全量测速失败')
  } finally {
    batchTesting.value = false
  }
}

async function handleStandbySpeedtest(slotId: string) {
  pushNotice('info', `正在对 ${slotDisplayLabel(slotId)} 的专属热备执行智能测速…`)
  try {
    const raw = await v2Api.speedtestDedicatedStandby(slotId)
    const res = await enrichSpeedtestWithClientLink(raw, slots.value)
    state.standbySpeedtests[slotId] = res
    pushNotice('success', formatSmartSpeedToast(`${slotDisplayLabel(slotId)} 专属热备`, res))
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '专属热备测速失败')
  }
}

async function handleRetryStandby(slotId: string) {
  try {
    const res = await v2Api.retryDedicatedStandby(slotId)
    pushNotice('success', `${slotDisplayLabel(slotId)} 已重补专属热备：${countryLabel(res.country)}`)
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '重补专属热备失败')
  }
}

async function handleStandbyModeSwitch(target: 'shared' | 'dedicated') {
  if (standbyMode.value === target || switchingStandby.value) return
  switchingStandby.value = true
  try {
    await v2Api.updateStandbyAndCapacity({ standby_mode: target })
    pushNotice('success', target === 'shared' ? '已在线切换为「共享热备池」模式' : '已在线切换为「1:1 专属热备」模式')
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '切换热备模式失败')
  } finally {
    switchingStandby.value = false
  }
}

async function handleToggleFavorite(node: CandidateEntry) {
  try {
    const next = !node.favorite
    await v2Api.toggleFavorite(node, next)
    node.favorite = next
    pushNotice('success', next ? `已收藏 ${node.ip} 并置顶保护` : `已取消收藏 ${node.ip}`)
    const [cands] = await Promise.all([v2Api.candidates(), loadFavorites()])
    state.candidates = cands
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '更新收藏状态失败')
  }
}

async function handleSaveFavoriteNote(nodeId: string, note: string) {
  try {
    await v2Api.updateFavoriteNote(nodeId, note)
    pushNotice('success', '收藏备注已保存')
    const [cands] = await Promise.all([v2Api.candidates(), loadFavorites()])
    state.candidates = cands
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '保存备注失败')
  }
}

async function handleRemoveFavorite(fav: FavoriteView) {
  try {
    await v2Api.toggleFavorite({ node_id: fav.node_id, ip: fav.ip, country: fav.country }, false)
    pushNotice('info', `已移除收藏 ${fav.ip}`)
    const [cands] = await Promise.all([v2Api.candidates(), loadFavorites()])
    state.candidates = cands
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '取消收藏失败')
  }
}

async function handleClearCooldown(nodeId = '') {
  try {
    const res = await v2Api.clearCooldown(nodeId)
    state.candidates = Array.isArray(res.candidates) ? res.candidates : state.candidates
    pushNotice('success', nodeId ? `已解除节点 ${nodeId} 的冷却状态` : '已清空全部失败冷却记录')
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '解除冷却失败')
  }
}

async function handleCandidateSpeedtest(nodeId: string) {
  if (testingCandidateIds[nodeId]) return
  testingCandidateIds[nodeId] = true
  pushNotice('info', `正在测速候选节点 ${nodeId} 并结合本机链路评估…`)
  try {
    const raw = await v2Api.speedtestCandidate(nodeId)
    const res = await enrichSpeedtestWithClientLink(raw, slots.value)
    state.candidateSpeedtests[nodeId] = res
    pushNotice('success', formatSmartSpeedToast(`节点 ${nodeId}`, res))
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '单节点测速失败')
  } finally {
    testingCandidateIds[nodeId] = false
  }
}
</script>

<template>
  <CyberShell>
    <div class="flex flex-col gap-3.5">
      <!-- 1. 全宽活跃出口区：宽屏 (>=1360px) 单排 4 列一字铺开，笔记本自动折为 2x2 -->
      <section class="flex flex-col gap-2.5">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex items-center gap-2 whitespace-nowrap">
            <h1 class="text-base font-semibold tracking-wide text-[#EAF6FF]">活跃出口</h1>
            <span class="tabular-nums inline-flex h-6 items-center rounded-full border border-[#00FF9D]/35 bg-[#00FF9D]/10 px-2.5 text-xs font-medium text-[#00FF9D]">
              {{ slots.filter((s) => s.active).length }} / {{ slots.length || 4 }} 在线
            </span>
          </div>

          <div class="flex flex-wrap items-center gap-2">
            <span class="hidden text-xs text-[#8EA9C9] sm:inline">
              每 {{ maxSessionAgeMin }} 分钟自动无感刷新，防上游老化断流
            </span>
            <button
              type="button"
              class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/35 bg-[#00F0FF]/12 px-3 text-xs font-medium leading-none text-[#00F0FF] transition hover:bg-[#00F0FF]/22"
              @click="openIpInspect('', '自定义 / 本机出口')"
            >
              <ShieldCheck class="h-3.5 w-3.5" />
              <span>IP 体检</span>
            </button>
            <button
              type="button"
              :disabled="batchTesting"
              class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/35 bg-[#00FF9D]/12 px-3 text-xs font-medium leading-none text-[#00FF9D] transition hover:bg-[#00FF9D]/22 disabled:opacity-50"
              @click="handleBatchSpeedtest"
            >
              <Gauge class="h-3.5 w-3.5" />
              <span>{{ batchTesting ? '体检中…' : '一键全量测速' }}</span>
            </button>
          </div>
        </div>

        <div :class="slotGridClass">
          <ExitSlotCard
            v-for="slot in slots"
            :key="slot.slot_id"
            :slot="slot"
            :inbound="state.overview?.inbound_by_slot?.[slot.slot_id]"
            :history="state.latencyHistory[slot.slot_id] ?? []"
            :speedtest="state.slotSpeedtests[slot.slot_id]"
            :show-speedtest="isSpeedtestVisible('slot', slot.slot_id, state.slotSpeedtests[slot.slot_id])"
            :standby-speedtest="state.standbySpeedtests[slot.slot_id]"
            :show-standby-speedtest="isSpeedtestVisible('standby', slot.slot_id, state.standbySpeedtests[slot.slot_id])"
            :standby-mode="standbyMode"
            :max-session-age-min="maxSessionAgeMin"
            :max-idle-noise-k-bps="maxIdleNoiseKBps"
            :country-options="availableCountryCodes"
            @swap="handleSwap"
            @open-replace="(id) => openReplaceModal(id, 'active')"
            @open-assign-standby="(id) => openReplaceModal(id, 'standby')"
            @speedtest="handleSlotSpeedtest"
            @dismiss-speedtest="(id, rec) => dismissSpeedtest('slot', id, rec)"
            @speedtest-standby="handleStandbySpeedtest"
            @dismiss-standby-speedtest="(id, rec) => dismissSpeedtest('standby', id, rec)"
            @retry-standby="handleRetryStandby"
            @check="handleSlotCheck"
            @force-refresh="handleSlotForceRefresh"
            @copy-link="handleSlotCopyLink"
            @show-qr="handleSlotShowQr"
            @inspect-ip="(ip, label) => openIpInspect(ip, label)"
            @change-protocol="handleSlotProtocol"
            @change-country="handleSlotCountry"
          />
        </div>
      </section>

      <!-- 1.5. VPS 真实网卡流量实测（1天 / 7天 / 本账期）与月配额已用/剩余条 -->
      <section
        v-if="hostTraffic && hostTraffic.available && selectedTrafficWindow"
        class="hud-card flex flex-col gap-2.5 px-4 py-3 xl:flex-row xl:items-center xl:justify-between"
      >
        <div class="flex flex-wrap items-center gap-2.5">
          <div class="flex items-center gap-1.5 text-xs font-semibold text-[#EAF6FF]">
            <Activity class="h-3.5 w-3.5 text-[#00F0FF]" />
            <span>VPS 真实流量</span>
            <span v-if="hostTraffic.iface" class="rounded border border-[#00F0FF]/20 bg-[#040814]/80 px-1.5 py-0.5 font-mono text-[10px] font-normal text-[#8EA9C9]">
              {{ hostTraffic.iface }}
            </span>
          </div>

          <div class="inline-flex h-7 items-center rounded-lg border border-[#00F0FF]/22 bg-[#040814]/85 p-0.5 text-[11px]">
            <button
              v-for="tab in [
                { k: 'day1', l: '今日 (1天)' },
                { k: 'day7', l: '近 7 天' },
                { k: 'cycle', l: '本账期' },
              ]"
              :key="tab.k"
              type="button"
              class="inline-flex h-full cursor-pointer items-center rounded-md px-2 leading-none transition"
              :class="
                trafficTab === tab.k
                  ? 'bg-[#00F0FF]/20 font-semibold text-[#00F0FF]'
                  : 'text-[#8EA9C9] hover:text-[#EAF6FF]'
              "
              @click="trafficTab = tab.k as 'day1' | 'day7' | 'cycle'"
            >
              {{ tab.l }}
            </button>
          </div>

          <span class="tabular-nums text-[11px] text-[#8EA9C9]">
            实时 ↓ <strong class="text-[#00F0FF]">{{ formatKBps(hostTraffic.rx_kbps) }}</strong>
            · ↑ <strong class="text-[#00FF9D]">{{ formatKBps(hostTraffic.tx_kbps) }}</strong>
          </span>
        </div>

        <div class="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs">
          <div class="flex flex-wrap items-center gap-2.5 text-[11px] text-[#8EA9C9]">
            <span class="tabular-nums">
              入站 <strong class="text-[#EAF6FF]">{{ formatDecimalGB(selectedTrafficWindow.rx) }}</strong>
            </span>
            <span class="tabular-nums">
              出站 <strong class="text-[#EAF6FF]">{{ formatDecimalGB(selectedTrafficWindow.tx) }}</strong>
            </span>
            <span class="tabular-nums">
              双向 <strong class="text-[#00F0FF]">{{ formatDecimalGB(selectedTrafficWindow.total) }}</strong>
            </span>
            <span
              class="tabular-nums inline-flex h-5 items-center rounded border px-1.5 text-[10px] font-semibold"
              :class="
                selectedTrafficWindow.ratio <= 0
                  ? 'border-[#00F0FF]/20 bg-[#040814]/80 text-[#8EA9C9]'
                  : selectedTrafficWindow.ratio <= 1.35
                    ? 'border-[#00FF9D]/35 bg-[#00FF9D]/12 text-[#00FF9D]'
                    : selectedTrafficWindow.ratio <= 1.8
                      ? 'border-[#FFB84D]/35 bg-[#FFB84D]/12 text-[#FFB84D]'
                      : 'border-[#FF4D7D]/45 bg-[#FF4D7D]/14 text-[#FF85A5]'
              "
              title="正常中转代理的入站与出站比例应接近 1.0:1～1.2:1"
            >
              入出比 {{ selectedTrafficWindow.ratio > 0 ? `${selectedTrafficWindow.ratio.toFixed(2)}:1` : '—' }}
            </span>
          </div>

          <!-- 月流量配额已用与剩余（已接入官方 VPS API 时优先展示官方精确计费统计） -->
          <div class="flex min-w-[270px] flex-1 items-center gap-2.5 rounded-lg border border-[#00F0FF]/16 bg-[#040814]/70 px-3 py-1.5 xl:flex-initial">
            <div class="flex min-w-0 flex-1 flex-col gap-1">
              <div class="flex flex-wrap items-center justify-between gap-2 text-[11px]">
                <span v-if="officialTrafficReady && officialTraffic" class="tabular-nums flex flex-wrap items-center gap-1 text-[#EAF6FF]">
                  <span
                    class="inline-flex h-4.5 items-center rounded border border-[#00FF9D]/40 bg-[#00FF9D]/12 px-1.5 text-[10px] font-semibold text-[#00FF9D]"
                    :title="
                      [
                        officialTraffic.server_name,
                        officialTraffic.next_reset_date ? `重置日 ${officialTraffic.next_reset_date}` : '',
                        officialTraffic.fetched_at ? `同步于 ${officialTraffic.fetched_at}` : '',
                      ]
                        .filter(Boolean)
                        .join(' · ')
                    "
                  >
                    {{ officialTraffic.provider_label || '官方流量' }}
                  </span>
                  <span>
                    已用 <strong class="text-[#00F0FF]">{{ formatGBValue(officialTraffic.used_gb) }}</strong>
                  </span>
                  <template v-if="officialTraffic.quota_gb > 0">
                    <span class="text-[#5B7699]">/</span>
                    <span>
                      剩余
                      <strong :class="quotaProgressPct >= 85 ? 'text-[#FF85A5]' : 'text-[#00FF9D]'">
                        {{ formatGBValue(officialTraffic.remaining_gb) }}
                      </strong>
                    </span>
                    <span class="text-[10px] text-[#5B7699]">
                      ({{ formatGBValue(officialTraffic.quota_gb) }}<template v-if="officialTraffic.next_reset_date"> · {{ officialTraffic.next_reset_date }} 重置</template>)
                    </span>
                  </template>
                </span>
                <span v-else class="tabular-nums flex flex-wrap items-center gap-1 text-[#EAF6FF]">
                  <span>
                    已用 <strong class="text-[#00F0FF]">{{ formatDecimalGB(hostTraffic.cycle.used_bytes) }}</strong>
                  </span>
                  <template v-if="hostTraffic.cycle.quota_gb > 0">
                    <span class="text-[#5B7699]">/</span>
                    <span>
                      剩余
                      <strong :class="quotaProgressPct >= 85 ? 'text-[#FF85A5]' : 'text-[#00FF9D]'">
                        {{ formatDecimalGB(hostTraffic.cycle.remaining_bytes) }}
                      </strong>
                    </span>
                    <span class="text-[10px] text-[#5B7699]">
                      ({{ hostTraffic.cycle.quota_gb }} GB · {{ hostTraffic.cycle.billing_mode === 'outbound' ? '单向出站' : '双向' }})
                    </span>
                  </template>
                  <template v-else>
                    <span class="text-[10px] text-[#5B7699]">
                      (不限配额 · {{ hostTraffic.cycle.billing_mode === 'outbound' ? '单向出站' : '双向' }})
                    </span>
                  </template>
                  <span
                    v-if="officialTraffic && officialTraffic.configured && !officialTraffic.available"
                    class="inline-flex h-4.5 items-center rounded border border-[#FFB84D]/40 bg-[#FFB84D]/12 px-1.5 text-[10px] font-medium text-[#FFB84D]"
                    :title="officialTraffic.error || '正在同步官方 VPS 流量数据'"
                  >
                    {{ officialTraffic.error ? `${officialTraffic.provider_label || '官方'} 同步异常` : '官方同步中…' }}
                  </span>
                </span>

                <span class="tabular-nums flex items-center gap-2 text-[10px] text-[#8EA9C9]">
                  <span v-if="officialTrafficReady" title="本机 Linux 网卡在当前账期累计计费字节（供交叉核对）">
                    网卡实测 {{ formatDecimalGB(hostTraffic.cycle.used_bytes) }}
                  </span>
                  <span
                    v-if="hostTraffic.cycle.est_monthly_bytes > 0"
                    title="按近 7 天实际日均速率折算 30 天预计消耗"
                  >
                    月预估 ~{{ formatDecimalGB(hostTraffic.cycle.est_monthly_bytes) }}
                  </span>
                </span>
              </div>
              <div
                v-if="(officialTrafficReady && (officialTraffic?.quota_gb ?? 0) > 0) || (!officialTrafficReady && hostTraffic.cycle.quota_gb > 0)"
                class="h-1.5 w-full overflow-hidden rounded-full bg-[#132342]"
              >
                <div
                  class="h-full rounded-full transition-all duration-500"
                  :class="quotaProgressPct >= 85 ? 'bg-[#FF4D7D]' : quotaProgressPct >= 65 ? 'bg-[#FFB84D]' : 'bg-gradient-to-r from-[#00F0FF] to-[#00FF9D]'"
                  :style="{ width: `${quotaProgressPct}%` }"
                />
              </div>
            </div>
            <button
              v-if="officialTraffic && officialTraffic.configured"
              type="button"
              :disabled="refreshingOfficialTraffic"
              title="立即同步 VPS 官方 API 流量统计"
              class="inline-flex h-6 w-6 shrink-0 cursor-pointer items-center justify-center rounded border border-[#00FF9D]/30 bg-[#071124] text-[#00FF9D] transition hover:border-[#00FF9D]/65 hover:bg-[#00FF9D]/12 disabled:opacity-50"
              @click="handleRefreshOfficialTraffic"
            >
              <RefreshCw class="h-3 w-3" :class="{ 'animate-spin': refreshingOfficialTraffic }" />
            </button>
            <button
              type="button"
              title="前往系统设置调整月流量配额、官方流量 API 与空载降噪阈值"
              class="inline-flex h-6 shrink-0 cursor-pointer items-center gap-1 rounded border border-[#00F0FF]/25 bg-[#071124] px-2 text-[10px] text-[#8EA9C9] transition hover:border-[#00F0FF]/60 hover:text-[#00F0FF]"
              @click="vueRouter.push({ path: '/settings', query: { section: 'quota' } })"
            >
              <SlidersHorizontal class="h-2.5 w-2.5" />
              <span>配额</span>
            </button>
          </div>
        </div>
      </section>

      <!-- 2. 方案 C 紧凑双翼合体状态条：左翼「出口链路健康度」 + 右翼「热备架构与共享池」 -->
      <div class="grid grid-cols-1 items-stretch gap-3 xl:grid-cols-12">
        <!-- 左翼（5 列）：微缩健康环 + 四项横向指标 -->
        <section class="hud-card flex flex-wrap items-center justify-between gap-3 px-4 py-2.5 xl:col-span-5">
          <div class="flex items-center gap-3">
            <div class="relative flex h-12 w-12 shrink-0 items-center justify-center">
              <svg class="h-12 w-12 -rotate-90" viewBox="0 0 52 52" aria-hidden="true">
                <circle cx="26" cy="26" :r="healthSummary.radius" fill="none" stroke="rgba(0, 240, 255, 0.14)" stroke-width="5" />
                <circle
                  cx="26"
                  cy="26"
                  :r="healthSummary.radius"
                  fill="none"
                  stroke="url(#dualWingHealthGrad)"
                  stroke-width="5"
                  stroke-linecap="round"
                  :stroke-dasharray="healthSummary.circumference"
                  :stroke-dashoffset="healthSummary.dashOffset"
                  class="transition-all duration-500"
                />
                <defs>
                  <linearGradient id="dualWingHealthGrad" x1="0%" y1="0%" x2="100%" y2="0%">
                    <stop offset="0%" stop-color="#00F0FF" />
                    <stop offset="100%" stop-color="#00FF9D" />
                  </linearGradient>
                </defs>
              </svg>
              <span class="tabular-nums absolute text-[11px] font-bold text-[#EAF6FF]">{{ healthSummary.pct }}%</span>
            </div>

            <div class="leading-tight">
              <div class="text-xs font-semibold text-[#EAF6FF]">出口链路健康度</div>
              <div class="tabular-nums mt-0.5 text-[11px] text-[#00FF9D]">
                {{ healthSummary.healthy }} / {{ healthSummary.total }} 在线
              </div>
            </div>
          </div>

          <div class="grid min-w-[230px] flex-1 grid-cols-4 gap-1.5">
            <div class="rounded-lg border border-[#00F0FF]/12 bg-[#040814]/60 px-2 py-1.5 text-center">
              <div class="text-[10px] text-[#8EA9C9]">住宅候选</div>
              <div class="tabular-nums text-xs font-semibold text-[#00FF9D]">
                {{ state.overview?.candidate_stats?.residential ?? 0 }}
              </div>
            </div>
            <div class="rounded-lg border border-[#00F0FF]/12 bg-[#040814]/60 px-2 py-1.5 text-center">
              <div class="text-[10px] text-[#8EA9C9]">已收藏</div>
              <div class="tabular-nums text-xs font-semibold text-[#FFB84D]">
                {{ state.overview?.candidate_stats?.favorites ?? 0 }}
              </div>
            </div>
            <div class="rounded-lg border border-[#00F0FF]/12 bg-[#040814]/60 px-2 py-1.5 text-center">
              <div class="text-[10px] text-[#8EA9C9]">已验真</div>
              <div class="tabular-nums text-xs font-semibold text-[#00F0FF]">
                {{ state.overview?.candidate_stats?.verified_l2 ?? 0 }}
              </div>
            </div>
            <div class="rounded-lg border border-[#00F0FF]/12 bg-[#040814]/60 px-2 py-1.5 text-center">
              <div class="text-[10px] text-[#8EA9C9]">活跃连接</div>
              <div class="tabular-nums text-xs font-semibold text-[#EAF6FF]">
                {{ healthSummary.activeConns }}
              </div>
            </div>
          </div>
        </section>

        <!-- 右翼（7 列）：热备架构切换 + 共享热备节点横向快捷操控 -->
        <section class="hud-card flex flex-col justify-center gap-2 px-4 py-2.5 xl:col-span-7">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-2.5">
              <div class="flex items-center gap-1.5 text-xs font-semibold text-[#EAF6FF]">
                <Layers class="h-3.5 w-3.5 text-[#00F0FF]" />
                <span>热备架构</span>
              </div>

              <div class="inline-flex h-7 items-center rounded-lg border border-[#00F0FF]/25 bg-[#040814]/80 p-0.5 text-[11px]">
                <button
                  type="button"
                  :disabled="switchingStandby"
                  class="inline-flex h-full cursor-pointer items-center rounded-md px-2.5 leading-none transition"
                  :class="
                    standbyMode === 'shared'
                      ? 'bg-[#00F0FF]/20 font-semibold text-[#00F0FF]'
                      : 'text-[#8EA9C9] hover:text-[#EAF6FF]'
                  "
                  @click="handleStandbyModeSwitch('shared')"
                >
                  共享热备池（省内存）
                </button>
                <button
                  type="button"
                  :disabled="switchingStandby"
                  class="inline-flex h-full cursor-pointer items-center rounded-md px-2.5 leading-none transition"
                  :class="
                    standbyMode === 'dedicated'
                      ? 'bg-[#00F0FF]/20 font-semibold text-[#00F0FF]'
                      : 'text-[#8EA9C9] hover:text-[#EAF6FF]'
                  "
                  @click="handleStandbyModeSwitch('dedicated')"
                >
                  1:1 专属热备
                </button>
              </div>
            </div>

            <div v-if="standbyMode === 'dedicated'" class="flex items-center gap-1.5 text-[11px] text-[#8EA9C9]">
              <PlusCircle class="h-3.5 w-3.5 text-[#00F0FF]" />
              <span>每个出口卡片内已提供专属热备指定、测速与重试</span>
            </div>
            <div v-else class="text-[11px] text-[#5B7699]">
              共享池预热 {{ sharedStandbys.length }} 条 · 支持直接测速或更换节点
            </div>
          </div>

          <div v-if="standbyMode === 'shared'" class="grid grid-cols-1 gap-2 sm:grid-cols-2">
            <div
              v-for="(st, idx) in sharedStandbys"
              :key="st.node_id"
              class="flex flex-col gap-1 rounded-lg border border-[#00FF9D]/22 bg-[#040814]/65 px-2.5 py-1.5"
            >
              <div class="flex items-center justify-between gap-2">
                <div class="flex min-w-0 items-center gap-1.5 text-xs">
                  <span class="h-1.5 w-1.5 shrink-0 rounded-full bg-[#00FF9D]" />
                  <CountryFlag :code="st.country" />
                  <span class="whitespace-nowrap font-medium text-[#EAF6FF]">
                    热备 {{ idx + 1 }} · {{ countryNameOnly(st.country) }}
                  </span>
                  <span class="tabular-nums truncate text-[11px] text-[#8EA9C9]">{{ st.exit_ip || st.ip }}</span>
                  <span class="tabular-nums shrink-0 text-[11px] text-[#00FF9D]">{{ formatMs(st.ttfb_ms) }}</span>
                  <span
                    v-if="st.official_sessions && st.official_sessions > 0"
                    :title="`VPN Gate 官方当前在线人数：${st.official_sessions} 人（约每 5 分钟同步）`"
                    class="tabular-nums shrink-0 text-[10px]"
                    :class="st.official_sessions >= 100 ? 'text-[#FF85A5]' : 'text-[#8EA9C9]'"
                  >
                    {{ st.official_sessions }}人
                  </span>
                  <span
                    v-if="typeof st.noise_kbps === 'number'"
                    :title="`热备空载背景噪声 ${formatKBps(st.noise_kbps)}`"
                    class="tabular-nums shrink-0 rounded border px-1 py-0.5 text-[10px] leading-none"
                    :class="
                      st.noise_kbps >= maxIdleNoiseKBps
                        ? 'border-[#FF4D7D]/40 bg-[#FF4D7D]/12 text-[#FF85A5]'
                        : st.noise_kbps >= Math.max(10, Math.round(maxIdleNoiseKBps * 0.45))
                          ? 'border-[#FFB84D]/35 bg-[#FFB84D]/12 text-[#FFB84D]'
                          : 'border-[#00FF9D]/30 bg-[#00FF9D]/10 text-[#00FF9D]'
                    "
                  >
                    {{ formatKBps(st.noise_kbps) }}
                  </span>
                </div>

                <div class="flex shrink-0 items-center gap-1">
                  <button
                    type="button"
                    :disabled="testingSharedIds[st.node_id]"
                    class="inline-flex h-6 cursor-pointer items-center gap-1 whitespace-nowrap rounded border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-2 text-[10px] font-medium text-[#00FF9D] transition hover:bg-[#00FF9D]/20 disabled:opacity-50"
                    @click="handleSharedStandbySpeedtest(st.node_id)"
                  >
                    <Gauge class="h-2.5 w-2.5" />
                    <span>{{ testingSharedIds[st.node_id] ? '测速中' : '测速' }}</span>
                  </button>
                  <button
                    type="button"
                    class="inline-flex h-6 cursor-pointer items-center gap-1 whitespace-nowrap rounded border border-[#00F0FF]/30 bg-[#00F0FF]/10 px-2 text-[10px] font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/20"
                    @click="openReplaceSharedModal(st.node_id, st.country)"
                  >
                    <RefreshCw class="h-2.5 w-2.5" />
                    <span>换节点</span>
                  </button>
                </div>
              </div>

              <div
                v-if="
                  state.sharedStandbySpeedtests[st.node_id] &&
                  isSpeedtestVisible('sharedStandby', st.node_id, state.sharedStandbySpeedtests[st.node_id])
                "
                class="flex items-center justify-between gap-1.5 rounded border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-2 py-0.5 text-[10px] text-[#00FF9D]"
              >
                <span class="tabular-nums">
                  ↓ {{ formatMbps(state.sharedStandbySpeedtests[st.node_id].download_mbps) }} ·
                  ↑ {{ state.sharedStandbySpeedtests[st.node_id].upload_mbps ? formatMbps(state.sharedStandbySpeedtests[st.node_id].upload_mbps) : '—' }}
                </span>
                <button
                  type="button"
                  aria-label="关闭共享热备测速结果"
                  class="inline-flex h-3.5 w-3.5 cursor-pointer items-center justify-center rounded hover:bg-[#00FF9D]/20"
                  @click="dismissSpeedtest('sharedStandby', st.node_id, state.sharedStandbySpeedtests[st.node_id])"
                >
                  <X class="h-2.5 w-2.5" />
                </button>
              </div>
            </div>

            <div
              v-if="sharedStandbys.length === 0"
              class="rounded-lg border border-[#00F0FF]/14 bg-[#040814]/55 px-3 py-2 text-xs text-[#8EA9C9] sm:col-span-2"
            >
              后台正在预热共享热备隧道，就绪后可在此直接测速或更换节点…
            </div>
          </div>
        </section>
      </div>

      <!-- 底部全宽单列候选节点池 -->
      <CandidateTable
        :candidates="state.candidates"
        :country-stats="state.countries"
        :slot-ids="slotIds.length ? slotIds : ['slot-1', 'slot-2', 'slot-3', 'slot-4']"
        :node-usage="nodeUsageMap"
        :prefer-open-vpn="preferOpenVPN"
        :favorites-count="state.favorites.length"
        :refreshing="state.refreshingPool"
        :speedtests="state.candidateSpeedtests"
        :is-speed-visible="(nid: string, rec?: SpeedtestResult) => isSpeedtestVisible('candidate', nid, rec)"
        :focus-country="focusPoolCountry"
        :focus-seq="focusPoolSeq"
        @refresh="(country) => handleRefreshPool(country)"
        @toggle-favorite="handleToggleFavorite"
        @open-favorites="favoritesOpen = true"
        @speedtest="handleCandidateSpeedtest"
        @dismiss-speedtest="(nid, rec) => dismissSpeedtest('candidate', nid, rec)"
        @inspect-ip="(ip, label) => openIpInspect(ip, label)"
        @assign-slot="handleAssignFromTable"
        @clear-cooldown="handleClearCooldown"
      />
    </div>

    <!-- 共享热备池互换节点选择弹窗 -->
    <SwapStandbyModal
      v-if="swapModalSlotId"
      :slot-id="swapModalSlotId"
      :desired-country="swapModalSlot?.desired_country"
      :current-active="swapModalSlot?.active"
      :standbys="sharedStandbys"
      :speedtests="state.sharedStandbySpeedtests"
      :busy="swapBusy"
      @close="swapModalSlotId = null"
      @confirm="handleConfirmSharedSwap"
    />

    <!-- 换节点 / 指定专属热备 / 替换共享热备 选择弹窗（内置单节点测速按钮） -->
    <ReplaceNodeModal
      v-if="replaceModal"
      :target-id="replaceModal.targetId"
      :mode="replaceModal.mode"
      :current-node-id="replaceModal.currentNodeId"
      :desired-country="replaceModal.desiredCountry"
      :candidates="state.candidates"
      :node-usage="nodeUsageMap"
      :prefer-open-vpn="preferOpenVPN"
      :speedtests="state.candidateSpeedtests"
      :testing-node-ids="testingCandidateIds"
      :is-speed-visible="(nid: string, rec?: SpeedtestResult) => isSpeedtestVisible('candidate', nid, rec)"
      :busy="modalBusy"
      @close="replaceModal = null"
      @select="handleModalSelect"
      @speedtest="handleCandidateSpeedtest"
      @dismiss-speedtest="(nid, rec) => dismissSpeedtest('candidate', nid, rec)"
    />

    <!-- 收藏管理弹窗 -->
    <FavoritesModal
      v-if="favoritesOpen"
      :favorites="state.favorites"
      :slot-ids="slotIds.length ? slotIds : ['slot-1', 'slot-2', 'slot-3', 'slot-4']"
      @close="favoritesOpen = false"
      @save-note="handleSaveFavoriteNote"
      @remove="handleRemoveFavorite"
      @assign-slot="(sid, nid) => { favoritesOpen = false; void handleAssignFromTable(sid, nid) }"
    />

    <!-- 单出口节点二维码弹窗 -->
    <QrCodeModal
      v-if="qrModal"
      :title="qrModal.title"
      :subtitle="qrModal.subtitle"
      :uri="qrModal.uri"
      @close="qrModal = null"
    />

    <!-- 五源交叉代理 IP 深度体检弹窗 -->
    <IpInspectModal
      v-if="ipInspectModal"
      :initial-ip="ipInspectModal.ip"
      :initial-label="ipInspectModal.label"
      :slots="slots"
      @close="ipInspectModal = null"
    />
  </CyberShell>
</template>
