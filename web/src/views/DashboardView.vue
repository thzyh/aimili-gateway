<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { Layers, PlusCircle } from 'lucide-vue-next'
import CyberShell from '../components/CyberShell.vue'
import ExitSlotCard from '../components/ExitSlotCard.vue'
import SubscribeCard from '../components/SubscribeCard.vue'
import CandidateTable from '../components/CandidateTable.vue'
import { useGateway } from '../composables/useGateway'
import { countryLabel, formatMs, v2Api, type CandidateEntry } from '../api/v2'

const { state, loadAll, refreshPool, pushNotice, recordOverview } = useGateway()
const switchingStandby = ref(false)

onMounted(() => {
  if (!state.overview) {
    void loadAll()
  }
})

const slots = computed(() => state.overview?.router?.slots ?? [])
const slotIds = computed(() => slots.value.map((s) => s.slot_id))
const standbyMode = computed<'shared' | 'dedicated'>(() => state.overview?.router?.standby_mode ?? 'shared')
const sharedStandbys = computed(() => state.overview?.router?.shared_standbys ?? [])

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
    pushNotice('success', `${slotId.replace('slot-', '出口 #')} 已零拨号互换至 ${countryLabel(res.country)}`)
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '互换热备失败')
  }
}

async function handleReplace(slotId: string, nodeId?: string) {
  try {
    const res = await v2Api.replaceSlot(slotId, nodeId ? { node_id: nodeId } : {})
    pushNotice('success', `${slotId.replace('slot-', '出口 #')} 已先建后拆切换至 ${res.exit_ip || res.ip}`)
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '换节点失败，已保留原健康出口')
  }
}

async function handleSlotProtocol(slotId: string, proto: 'vless_reality' | 'hysteria2' | 'socks5') {
  try {
    await v2Api.setSlotProtocol(slotId, proto)
    pushNotice('success', `${slotId.replace('slot-', '出口 #')} 公网入站已热切换，其他出口零中断`)
    await syncOverview()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '切换入站协议失败')
  }
}

async function handleSlotSpeedtest(slotId: string) {
  pushNotice('info', `正在对 ${slotId.replace('slot-', '出口 #')} 执行单并发下载测速…`)
  try {
    const res = await v2Api.speedtestSlot(slotId)
    state.slotSpeedtests[slotId] = res
    pushNotice('success', `${slotId.replace('slot-', '出口 #')} 测速完成：${res.download_mbps.toFixed(2)} Mbps`)
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '测速失败')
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
    const cands = await v2Api.candidates()
    state.candidates = cands
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '更新收藏状态失败')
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
      <!-- 方案三非对称 Bento 主控区：左侧 70%（2x2 活跃出口 + 共享/专属热备切换条），右侧 30%（一键三端订阅 + 健康环） -->
      <div class="grid grid-cols-1 gap-5 min-[960px]:grid-cols-12">
        <!-- 左侧 8 列 -->
        <div class="flex flex-col gap-4 min-[960px]:col-span-8">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 whitespace-nowrap">
              <h1 class="text-base font-semibold tracking-wide text-[#EAF6FF]">活跃住宅出口</h1>
              <span class="tabular-nums rounded-full border border-[#00FF9D]/35 bg-[#00FF9D]/10 px-2.5 py-0.5 text-xs font-medium text-[#00FF9D]">
                {{ slots.filter((s) => s.active).length }} / {{ slots.length || 4 }} 在线
              </span>
            </div>
            <span class="text-xs text-[#8EA9C9]">
              每 45 分钟自动先建后拆无感刷新，防上游老化断流
            </span>
          </div>

          <!-- 2x2 活跃出口卡片网格 -->
          <div class="grid grid-cols-1 gap-4 md:grid-cols-2">
            <ExitSlotCard
              v-for="slot in slots"
              :key="slot.slot_id"
              :slot="slot"
              :inbound="state.overview?.inbound_by_slot?.[slot.slot_id]"
              :history="state.latencyHistory[slot.slot_id] ?? []"
              :speedtest="state.slotSpeedtests[slot.slot_id]"
              :standby-mode="standbyMode"
              @swap="handleSwap"
              @replace="(id) => handleReplace(id)"
              @speedtest="handleSlotSpeedtest"
              @change-protocol="handleSlotProtocol"
            />
          </div>

          <!-- 共享热备池 / 1:1 专属热备在线切换条 -->
          <section class="hud-card flex flex-wrap items-center justify-between gap-3 px-4 py-3">
            <div class="flex flex-wrap items-center gap-3">
              <div class="flex items-center gap-1.5 text-xs font-semibold text-[#EAF6FF]">
                <Layers class="h-4 w-4 text-[#00F0FF]" />
                <span>热备架构</span>
              </div>

              <!-- 模式切换开关胶囊 -->
              <div class="flex rounded-lg border border-[#00F0FF]/25 bg-[#040814]/80 p-0.5 text-xs">
                <button
                  type="button"
                  :disabled="switchingStandby"
                  class="cursor-pointer rounded-md px-3 py-1 transition"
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
                  class="cursor-pointer rounded-md px-3 py-1 transition"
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

            <!-- 共享池预热节点状态点 -->
            <div v-if="standbyMode === 'shared'" class="flex flex-wrap items-center gap-2 text-xs">
              <span
                v-for="st in sharedStandbys"
                :key="st.node_id"
                class="inline-flex items-center gap-1.5 rounded-full border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-2.5 py-1 text-[11px] text-[#00FF9D]"
              >
                <span class="h-1.5 w-1.5 rounded-full bg-[#00FF9D]" />
                <span>{{ countryLabel(st.country) }}</span>
                <span class="tabular-nums text-[#EAF6FF]">{{ formatMs(st.ttfb_ms) }}</span>
              </span>
              <span v-if="sharedStandbys.length === 0" class="text-[11px] text-[#8EA9C9]">
                后台正在预热共享热备隧道…
              </span>
            </div>

            <div v-else class="flex items-center gap-1.5 text-[11px] text-[#8EA9C9]">
              <PlusCircle class="h-3.5 w-3.5 text-[#00F0FF]" />
              <span>每个出口卡片内已显示独立专属热备，支持零拨号即时互换</span>
            </div>
          </section>
        </div>

        <!-- 右侧 4 列：一键三端订阅 + 健康度环形图 -->
        <aside class="min-[960px]:col-span-4">
          <SubscribeCard
            :sub-info="state.subInfo"
            :router-snap="state.overview?.router ?? null"
            :candidate-stats="state.overview?.candidate_stats ?? null"
          />
        </aside>
      </div>

      <!-- 方案一：底部全宽单列住宅候选节点池（不使用双列展示） -->
      <CandidateTable
        :candidates="state.candidates"
        :slot-ids="slotIds.length ? slotIds : ['slot-1', 'slot-2', 'slot-3', 'slot-4']"
        :refreshing="state.refreshingPool"
        :speedtests="state.candidateSpeedtests"
        @refresh="refreshPool"
        @toggle-favorite="handleToggleFavorite"
        @speedtest="handleCandidateSpeedtest"
        @assign-slot="(sid, nid) => handleReplace(sid, nid)"
      />
    </div>
  </CyberShell>
</template>
