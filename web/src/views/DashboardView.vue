<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { Gauge, Layers, PlusCircle, RefreshCw, ShieldCheck, X } from 'lucide-vue-next'
import CyberShell from '../components/CyberShell.vue'
import ExitSlotCard from '../components/ExitSlotCard.vue'
import SubscribeCard from '../components/SubscribeCard.vue'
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

const switchingStandby = ref(false)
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

onMounted(() => {
  if (!state.overview) {
    void loadAll()
  }
})

const slots = computed(() => state.overview?.router?.slots ?? [])
const slotIds = computed(() => slots.value.map((s) => s.slot_id))
const standbyMode = computed<'shared' | 'dedicated'>(() => state.overview?.router?.standby_mode ?? 'shared')
const sharedStandbys = computed(() => state.overview?.router?.shared_standbys ?? [])
const maxSessionAgeMin = computed(() => state.overview?.router?.max_session_age_min ?? 45)
const swapModalSlot = computed(() => slots.value.find((s) => s.slot_id === swapModalSlotId.value) ?? null)

const nodeUsageMap = computed<
  Record<string, { kind: 'active' | 'shared_standby' | 'dedicated_standby'; label: string }>
>(() => {
  const map: Record<string, { kind: 'active' | 'shared_standby' | 'dedicated_standby'; label: string }> = {}
  for (const sl of slots.value) {
    if (sl.active?.node_id) {
      map[sl.active.node_id] = { kind: 'active', label: slotDisplayLabel(sl.slot_id) }
    }
    if (sl.dedicated_standby?.node_id && !map[sl.dedicated_standby.node_id]) {
      map[sl.dedicated_standby.node_id] = {
        kind: 'dedicated_standby',
        label: `${slotDisplayLabel(sl.slot_id)}热备`,
      }
    }
  }
  sharedStandbys.value.forEach((st, idx) => {
    if (st.node_id && !map[st.node_id]) {
      map[st.node_id] = { kind: 'shared_standby', label: `热备 ${idx + 1}` }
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
      <!-- 主控区：宽屏 (>=1200px) 左 9 右 3 紧凑齐平；中窄屏 (<1200px) 订阅与健康自动横排，最大限度释放候选节点池可视面积 -->
      <div class="grid grid-cols-1 items-stretch gap-3.5 min-[1200px]:grid-cols-12">
        <!-- 左侧 9 列：标题行 + 2x2 紧凑等高活跃出口 + 紧凑热备架构条 -->
        <div class="flex flex-col gap-3 min-[1200px]:col-span-9">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 whitespace-nowrap">
              <h1 class="text-base font-semibold tracking-wide text-[#EAF6FF]">活跃出口</h1>
              <span class="tabular-nums inline-flex h-6 items-center rounded-full border border-[#00FF9D]/35 bg-[#00FF9D]/10 px-2.5 text-xs font-medium text-[#00FF9D]">
                {{ slots.filter((s) => s.active).length }} / {{ slots.length || 4 }} 在线
              </span>
            </div>

            <div class="flex flex-wrap items-center gap-2.5">
              <span class="text-xs text-[#8EA9C9]">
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

          <!-- 2x2 活跃出口卡片网格 -->
          <div class="grid flex-1 auto-rows-fr grid-cols-1 gap-3 md:grid-cols-2">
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

          <!-- 共享热备池 / 1:1 专属热备在线切换与操控区 -->
          <section class="hud-card flex flex-col gap-2.5 px-3.5 py-2.5">
            <div class="flex flex-wrap items-center justify-between gap-3">
              <div class="flex flex-wrap items-center gap-3">
                <div class="flex items-center gap-1.5 text-xs font-semibold text-[#EAF6FF]">
                  <Layers class="h-4 w-4 text-[#00F0FF]" />
                  <span>热备架构</span>
                </div>

                <!-- 模式切换开关胶囊（h-8） -->
                <div class="inline-flex h-8 items-center rounded-lg border border-[#00F0FF]/25 bg-[#040814]/80 p-0.5 text-xs">
                  <button
                    type="button"
                    :disabled="switchingStandby"
                    class="inline-flex h-full cursor-pointer items-center rounded-md px-3 leading-none transition"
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
                    class="inline-flex h-full cursor-pointer items-center rounded-md px-3 leading-none transition"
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
              <div v-else class="text-[11px] text-[#8EA9C9]">
                共享池预热 {{ sharedStandbys.length }} 条 · 支持直接测速或更换节点
              </div>
            </div>

            <!-- 共享池预热节点可操作卡片列表 -->
            <div v-if="standbyMode === 'shared'" class="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
              <div
                v-for="(st, idx) in sharedStandbys"
                :key="st.node_id"
                class="flex flex-col gap-1.5 rounded-xl border border-[#00FF9D]/25 bg-[#040814]/65 px-3 py-2.5"
              >
                <div class="flex items-center justify-between gap-2">
                  <div class="flex min-w-0 items-center gap-1.5 text-xs">
                    <span class="h-1.5 w-1.5 shrink-0 rounded-full bg-[#00FF9D]" />
                    <CountryFlag :code="st.country" />
                    <span class="whitespace-nowrap font-medium text-[#EAF6FF]">
                      热备 {{ idx + 1 }} · {{ countryNameOnly(st.country) }}
                    </span>
                    <span class="tabular-nums shrink-0 text-[11px] text-[#00FF9D]">{{ formatMs(st.ttfb_ms) }}</span>
                  </div>

                  <div class="flex shrink-0 items-center gap-1.5">
                    <button
                      type="button"
                      :disabled="testingSharedIds[st.node_id]"
                      class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-2 text-[11px] font-medium text-[#00FF9D] transition hover:bg-[#00FF9D]/20 disabled:opacity-50"
                      @click="handleSharedStandbySpeedtest(st.node_id)"
                    >
                      <Gauge class="h-3 w-3" />
                      <span>{{ testingSharedIds[st.node_id] ? '测速中' : '测速' }}</span>
                    </button>
                    <button
                      type="button"
                      class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border border-[#00F0FF]/30 bg-[#00F0FF]/10 px-2 text-[11px] font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/20"
                      @click="openReplaceSharedModal(st.node_id, st.country)"
                    >
                      <RefreshCw class="h-3 w-3" />
                      <span>换节点</span>
                    </button>
                  </div>
                </div>

                <div class="flex flex-wrap items-center justify-between gap-2 text-[11px] text-[#5B7699]">
                  <span class="tabular-nums truncate">出口 IP {{ st.exit_ip || st.ip }}</span>
                  <div
                    v-if="
                      state.sharedStandbySpeedtests[st.node_id] &&
                      isSpeedtestVisible('sharedStandby', st.node_id, state.sharedStandbySpeedtests[st.node_id])
                    "
                    class="inline-flex items-center gap-1.5 rounded border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-1.5 py-0.5 text-[10px] text-[#00FF9D]"
                  >
                    <span class="tabular-nums">
                      ↓ {{ formatMbps(state.sharedStandbySpeedtests[st.node_id].download_mbps) }}
                    </span>
                    <span class="tabular-nums text-[#00F0FF]">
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
              </div>

              <div
                v-if="sharedStandbys.length === 0"
                class="rounded-xl border border-[#00F0FF]/14 bg-[#040814]/55 px-3.5 py-3 text-xs text-[#8EA9C9] sm:col-span-2"
              >
                后台正在预热共享热备隧道，就绪后可在此直接测速或更换节点…
              </div>
            </div>
          </section>
        </div>

        <!-- 右侧 3 列：紧凑版一键三端订阅 + 健康度环形图（中窄屏自动并列横排） -->
        <aside class="flex flex-col min-[1200px]:col-span-3">
          <SubscribeCard
            :sub-info="state.subInfo"
            :router-snap="state.overview?.router ?? null"
            :candidate-stats="state.overview?.candidate_stats ?? null"
            @zoom-qr="(title, subtitle, uri) => (qrModal = { title, subtitle, uri })"
          />
        </aside>
      </div>

      <!-- 底部全宽单列候选节点池 -->
      <CandidateTable
        :candidates="state.candidates"
        :country-stats="state.countries"
        :slot-ids="slotIds.length ? slotIds : ['slot-1', 'slot-2', 'slot-3', 'slot-4']"
        :node-usage="nodeUsageMap"
        :favorites-count="state.favorites.length"
        :refreshing="state.refreshingPool"
        :speedtests="state.candidateSpeedtests"
        :is-speed-visible="(nid: string, rec?: SpeedtestResult) => isSpeedtestVisible('candidate', nid, rec)"
        @refresh="(country) => refreshPool(country)"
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
