<script setup lang="ts">
import { computed, onMounted } from 'vue'
import CyberShell from '../components/CyberShell.vue'
import CandidateTable from '../components/CandidateTable.vue'
import { useGateway } from '../composables/useGateway'
import { v2Api, type CandidateEntry } from '../api/v2'

const { state, loadAll, refreshPool, pushNotice, recordOverview } = useGateway()

onMounted(() => {
  if (!state.overview) {
    void loadAll()
  }
})

const slotIds = computed(() => {
  const list = state.overview?.router?.slots?.map((s) => s.slot_id) ?? []
  return list.length ? list : ['slot-1', 'slot-2', 'slot-3', 'slot-4']
})

async function handleToggleFavorite(node: CandidateEntry) {
  try {
    const next = !node.favorite
    await v2Api.toggleFavorite(node, next)
    node.favorite = next
    pushNotice('success', next ? `已收藏 ${node.ip} 并置顶保护` : `已取消收藏 ${node.ip}`)
    state.candidates = await v2Api.candidates()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '更新收藏失败')
  }
}

async function handleCandidateSpeedtest(nodeId: string) {
  pushNotice('info', `正在为候选节点 ${nodeId} 拉起临时隧道测速…`)
  try {
    const res = await v2Api.speedtestCandidate(nodeId)
    state.candidateSpeedtests[nodeId] = res
    pushNotice('success', `节点 ${nodeId} 测速完成：${res.download_mbps.toFixed(2)} Mbps`)
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '单节点测速失败')
  }
}

async function handleAssign(slotId: string, nodeId: string) {
  try {
    const res = await v2Api.replaceSlot(slotId, { node_id: nodeId })
    pushNotice('success', `${slotId.replace('slot-', '出口 #')} 已切换至 ${res.exit_ip || res.ip}`)
    recordOverview(await v2Api.overview())
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '分配节点失败，原出口未受影响')
  }
}
</script>

<template>
  <CyberShell>
    <div class="flex flex-col gap-4">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h1 class="text-base font-semibold text-[#EAF6FF]">全量住宅候选节点池</h1>
          <p class="mt-0.5 text-xs text-[#8EA9C9]">
            L0 多源采集 + 48 小时稳态家宽召回 → L1 轻量端口探活 → L2 内存围栏按需验真
          </p>
        </div>
      </div>

      <CandidateTable
        :candidates="state.candidates"
        :slot-ids="slotIds"
        :refreshing="state.refreshingPool"
        :speedtests="state.candidateSpeedtests"
        @refresh="refreshPool"
        @toggle-favorite="handleToggleFavorite"
        @speedtest="handleCandidateSpeedtest"
        @assign-slot="handleAssign"
      />
    </div>
  </CyberShell>
</template>
