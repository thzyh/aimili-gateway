<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { Gauge, Layers, PlusCircle } from 'lucide-vue-next'
import CyberShell from '../components/CyberShell.vue'
import ExitSlotCard from '../components/ExitSlotCard.vue'
import SubscribeCard from '../components/SubscribeCard.vue'
import CandidateTable from '../components/CandidateTable.vue'
import CountryFlag from '../components/CountryFlag.vue'
import ReplaceNodeModal from '../components/ReplaceNodeModal.vue'
import FavoritesModal from '../components/FavoritesModal.vue'
import QrCodeModal from '../components/QrCodeModal.vue'
import { useGateway } from '../composables/useGateway'
import {
  countryLabel,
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

const replaceModal = ref<{ slotId: string; mode: 'active' | 'standby'; currentNodeId?: string; desiredCountry?: string } | null>(null)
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
  try {
    const res = await v2Api.swapSlot(slotId)
    pushNotice('success', `${slotDisplayLabel(slotId)} 已零拨号互换至 ${countryLabel(res.country)}`)
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '互换热备失败')
  }
}

function openReplaceModal(slotId: string, mode: 'active' | 'standby') {
  const sl = slots.value.find((s) => s.slot_id === slotId)
  replaceModal.value = {
    slotId,
    mode,
    currentNodeId: mode === 'standby' ? sl?.dedicated_standby?.node_id : sl?.active?.node_id,
    desiredCountry: sl?.desired_country || undefined,
  }
}

async function handleModalSelect(nodeId?: string, country?: string) {
  const modal = replaceModal.value
  if (!modal) return
  modalBusy.value = true
  try {
    if (modal.mode === 'standby') {
      const res = await v2Api.assignDedicatedStandby(modal.slotId, { node_id: nodeId, country })
      pushNotice('success', `${slotDisplayLabel(modal.slotId)} 专属热备已更新为 ${countryLabel(res.country)}（${res.exit_ip || res.ip}）`)
    } else {
      const res = await v2Api.replaceSlot(modal.slotId, { node_id: nodeId, country })
      pushNotice('success', `${slotDisplayLabel(modal.slotId)} 已先建后拆切换至 ${countryLabel(res.country)}（${res.exit_ip || res.ip}）`)
    }
    replaceModal.value = null
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '节点切换失败，原健康隧道已保留')
  } finally {
    modalBusy.value = false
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

async function handleSlotProtocol(slotId: string, proto: 'vless_reality' | 'hysteria2' | 'socks5') {
  try {
    await v2Api.setSlotProtocol(slotId, proto)
    pushNotice('success', `${slotDisplayLabel(slotId)} 公网入站已热切换，其他出口零中断`)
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
  pushNotice('info', `正在对 ${slotDisplayLabel(slotId)} 执行单并发下载测速…`)
  try {
    const res = await v2Api.speedtestSlot(slotId)
    state.slotSpeedtests[slotId] = res
    pushNotice('success', `${slotDisplayLabel(slotId)} 测速完成：${res.download_mbps.toFixed(2)} Mbps（${res.diagnosis || '可用'}）`)
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '测速失败')
  }
}

async function handleBatchSpeedtest() {
  if (batchTesting.value) return
  batchTesting.value = true
  pushNotice('info', '正在按顺序逐条体检全部活跃出口（单并发串行保护内存）…')
  try {
    const res = await v2Api.speedtestAllSlots()
    for (const [sid, rec] of Object.entries(res.results ?? {})) {
      state.slotSpeedtests[sid] = rec
    }
    const okCnt = Object.keys(res.results ?? {}).length
    const errCnt = Object.keys(res.errors ?? {}).length
    pushNotice(
      errCnt > 0 ? 'info' : 'success',
      `全量体检完成：${okCnt} 条测速通过${errCnt > 0 ? `，${errCnt} 条异常或离线` : ''}`,
    )
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '全量体检失败')
  } finally {
    batchTesting.value = false
  }
}

async function handleStandbySpeedtest(slotId: string) {
  pushNotice('info', `正在对 ${slotDisplayLabel(slotId)} 的专属热备执行测速…`)
  try {
    const res = await v2Api.speedtestDedicatedStandby(slotId)
    state.standbySpeedtests[slotId] = res
    pushNotice('success', `${slotDisplayLabel(slotId)} 专属热备测速：${res.download_mbps.toFixed(2)} Mbps`)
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
  pushNotice('info', `正在为候选节点 ${nodeId} 拉起临时隧道测速…`)
  try {
    const res = await v2Api.speedtestCandidate(nodeId)
    state.candidateSpeedtests[nodeId] = res
    pushNotice('success', `节点 ${nodeId} 测速完成：${res.download_mbps.toFixed(2)} Mbps（临时隧道已回收）`)
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '单节点测速失败')
  }
}
</script>

<template>
  <CyberShell>
    <div class="flex flex-col gap-5">
      <!-- 主控区：items-stretch 保证左右两栏顶边和底边严格齐平，彻底消除左下方空白 -->
      <div class="grid grid-cols-1 items-stretch gap-5 min-[960px]:grid-cols-12">
        <!-- 左侧 8 列：标题行 + 2x2 等高活跃出口 + 热备架构条（底边与右侧健康度卡平齐） -->
        <div class="flex flex-col gap-4 min-[960px]:col-span-8">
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
                :disabled="batchTesting"
                class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/35 bg-[#00FF9D]/12 px-3 text-xs font-medium leading-none text-[#00FF9D] transition hover:bg-[#00FF9D]/22 disabled:opacity-50"
                @click="handleBatchSpeedtest"
              >
                <Gauge class="h-3.5 w-3.5" />
                <span>{{ batchTesting ? '体检中…' : '一键全量测速' }}</span>
              </button>
            </div>
          </div>

          <!-- 2x2 活跃出口卡片网格（flex-1 + auto-rows-fr 撑满剩余高度并使卡片严格等高） -->
          <div class="grid flex-1 auto-rows-fr grid-cols-1 gap-4 md:grid-cols-2">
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
              @change-protocol="handleSlotProtocol"
              @change-country="handleSlotCountry"
            />
          </div>

          <!-- 共享热备池 / 1:1 专属热备在线切换条（所有同排控件统一 h-8） -->
          <section class="hud-card flex flex-wrap items-center justify-between gap-3 px-4 py-3">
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

            <!-- 共享池预热节点状态点（带彩色国旗） -->
            <div v-if="standbyMode === 'shared'" class="flex flex-wrap items-center gap-2 text-xs">
              <span
                v-for="st in sharedStandbys"
                :key="st.node_id"
                class="inline-flex h-7 items-center gap-1.5 rounded-full border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-2.5 text-[11px] text-[#00FF9D]"
              >
                <CountryFlag :code="st.country" />
                <span>{{ countryLabel(st.country) }}</span>
                <span class="tabular-nums text-[#EAF6FF]">{{ formatMs(st.ttfb_ms) }}</span>
              </span>
              <span v-if="sharedStandbys.length === 0" class="text-[11px] text-[#8EA9C9]">
                后台正在预热共享热备隧道…
              </span>
            </div>

            <div v-else class="flex items-center gap-1.5 text-[11px] text-[#8EA9C9]">
              <PlusCircle class="h-3.5 w-3.5 text-[#00F0FF]" />
              <span>每个出口卡片内已提供专属热备指定、测速与重试</span>
            </div>
          </section>
        </div>

        <!-- 右侧 4 列：一键三端订阅 + 健康度环形图（与左侧等高） -->
        <aside class="flex flex-col min-[960px]:col-span-4">
          <SubscribeCard
            :sub-info="state.subInfo"
            :router-snap="state.overview?.router ?? null"
            :candidate-stats="state.overview?.candidate_stats ?? null"
          />
        </aside>
      </div>

      <!-- 底部全宽单列候选节点池 -->
      <CandidateTable
        :candidates="state.candidates"
        :country-stats="state.countries"
        :slot-ids="slotIds.length ? slotIds : ['slot-1', 'slot-2', 'slot-3', 'slot-4']"
        :favorites-count="state.favorites.length"
        :refreshing="state.refreshingPool"
        :speedtests="state.candidateSpeedtests"
        :is-speed-visible="(nid: string, rec?: SpeedtestResult) => isSpeedtestVisible('candidate', nid, rec)"
        @refresh="(country) => refreshPool(country)"
        @toggle-favorite="handleToggleFavorite"
        @open-favorites="favoritesOpen = true"
        @speedtest="handleCandidateSpeedtest"
        @dismiss-speedtest="(nid, rec) => dismissSpeedtest('candidate', nid, rec)"
        @assign-slot="handleAssignFromTable"
        @clear-cooldown="handleClearCooldown"
      />
    </div>

    <!-- 换节点 / 指定专属热备选择弹窗 -->
    <ReplaceNodeModal
      v-if="replaceModal"
      :slot-id="replaceModal.slotId"
      :mode="replaceModal.mode"
      :current-node-id="replaceModal.currentNodeId"
      :desired-country="replaceModal.desiredCountry"
      :candidates="state.candidates"
      :busy="modalBusy"
      @close="replaceModal = null"
      @select="handleModalSelect"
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
  </CyberShell>
</template>
