<script setup lang="ts">
import { computed, onMounted } from 'vue'
import { Activity, Cpu, HardDrive, Radio } from 'lucide-vue-next'
import CyberShell from '../components/CyberShell.vue'
import { useGateway } from '../composables/useGateway'
import { countryLabel, formatDurationCN, formatMiB, formatMs, protocolLabel } from '../api/v2'

const { state, loadAll } = useGateway()

onMounted(() => {
  if (!state.overview) {
    void loadAll()
  }
})

const host = computed(() => state.overview?.host)
const memPercent = computed(() => {
  const h = host.value
  if (!h || !h.available || h.mem_total_mib <= 0) return 0
  return Math.min(100, Math.round((h.mem_used_mib / h.mem_total_mib) * 100))
})
const swapPercent = computed(() => {
  const h = host.value
  if (!h || !h.available || h.swap_total_mib <= 0) return 0
  return Math.min(100, Math.round((h.swap_used_mib / h.swap_total_mib) * 100))
})
</script>

<template>
  <CyberShell>
    <div class="flex flex-col gap-5">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h1 class="text-base font-semibold text-[#EAF6FF]">运行监控与低内存围栏</h1>
          <p class="mt-0.5 text-xs text-[#8EA9C9]">
            单条 3 秒低频 SSE 增量遥测（切后台标签页自动暂停监听，零 VPS 负担）
          </p>
        </div>
        <span
          class="inline-flex items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium"
          :class="
            state.sseConnected
              ? 'border-[#00FF9D]/40 bg-[#00FF9D]/10 text-[#00FF9D]'
              : 'border-[#FFB84D]/40 bg-[#FFB84D]/10 text-[#FFB84D]'
          "
        >
          <Radio class="h-3.5 w-3.5" />
          {{ state.sseConnected ? 'SSE 实时通道已连接' : 'SSE 重连中' }}
        </span>
      </div>

      <!-- 4 项核心资源指标卡 -->
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <div class="hud-card p-4">
          <div class="flex items-center justify-between text-xs text-[#8EA9C9]">
            <span>网关进程 RSS</span>
            <Activity class="h-4 w-4 text-[#00F0FF]" />
          </div>
          <div class="tabular-nums mt-2 text-2xl font-bold text-[#00FF9D]">
            {{ formatMiB(host?.available ? host.process_rss_mib : host?.heap_inuse_mib) }}
          </div>
          <p class="tabular-nums mt-1 text-[11px] text-[#5B7699]">
            Go 堆占用 {{ formatMiB(host?.heap_inuse_mib) }} · 协程 {{ host?.goroutines ?? 0 }}
          </p>
        </div>

        <div class="hud-card p-4">
          <div class="flex items-center justify-between text-xs text-[#8EA9C9]">
            <span>VPS 物理内存</span>
            <HardDrive class="h-4 w-4 text-[#00F0FF]" />
          </div>
          <div class="tabular-nums mt-2 text-2xl font-bold text-[#EAF6FF]">
            {{ host?.available ? `${Math.round(host.mem_used_mib)} / ${Math.round(host.mem_total_mib)} MiB` : '非 Linux 环境' }}
          </div>
          <div class="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-[#0E1E3B]">
            <div class="h-full rounded-full bg-gradient-to-r from-[#00F0FF] to-[#00FF9D]" :style="{ width: `${memPercent}%` }" />
          </div>
        </div>

        <div class="hud-card p-4">
          <div class="flex items-center justify-between text-xs text-[#8EA9C9]">
            <span>zswap / Swap 水位</span>
            <HardDrive class="h-4 w-4 text-[#00FF9D]" />
          </div>
          <div class="tabular-nums mt-2 text-2xl font-bold text-[#00F0FF]">
            {{ host?.available ? `${Math.round(host.swap_used_mib)} / ${Math.round(host.swap_total_mib)} MiB` : '—' }}
          </div>
          <div class="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-[#0E1E3B]">
            <div class="h-full rounded-full bg-[#00F0FF]" :style="{ width: `${swapPercent}%` }" />
          </div>
        </div>

        <div class="hud-card p-4">
          <div class="flex items-center justify-between text-xs text-[#8EA9C9]">
            <span>1 分钟负载 / 运行时长</span>
            <Cpu class="h-4 w-4 text-[#00F0FF]" />
          </div>
          <div class="tabular-nums mt-2 text-2xl font-bold text-[#EAF6FF]">
            {{ host?.available ? host.load1.toFixed(2) : '—' }}
          </div>
          <p class="tabular-nums mt-1 text-[11px] text-[#5B7699]">
            已连续运行 {{ formatDurationCN(host?.uptime_seconds) }} · 排空旧代际 {{ state.overview?.router?.draining_count ?? 0 }}
          </p>
        </div>
      </div>

      <!-- 各出口代际与防老化详表 -->
      <section class="hud-card overflow-hidden">
        <div class="border-b border-[#00F0FF]/18 px-5 py-3.5">
          <h2 class="text-sm font-semibold text-[#EAF6FF]">活跃出口代际与 45 分钟主动刷新状态</h2>
        </div>
        <div class="overflow-x-auto">
          <table class="w-full min-w-[700px] border-collapse text-left text-xs">
            <thead>
              <tr class="border-b border-[#00F0FF]/14 bg-[#040814]/60 text-[11px] text-[#8EA9C9]">
                <th class="px-4 py-2.5">出口槽位</th>
                <th class="px-3 py-2.5">代际</th>
                <th class="px-3 py-2.5">地区与出口 IP</th>
                <th class="px-3 py-2.5">出口协议</th>
                <th class="px-3 py-2.5">实时延迟</th>
                <th class="px-3 py-2.5">在线时长</th>
                <th class="px-4 py-2.5">当前连接数</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-[#00F0FF]/10">
              <tr v-for="slot in state.overview?.router?.slots ?? []" :key="slot.slot_id">
                <td class="px-4 py-2.5 font-medium text-[#EAF6FF]">{{ slot.slot_id.replace('slot-', '出口 #') }}</td>
                <td class="tabular-nums px-3 py-2.5 text-[#00F0FF]">
                  {{ slot.active ? `#${slot.active.generation}` : '—' }}
                </td>
                <td class="px-3 py-2.5 text-[#EAF6FF]">
                  <template v-if="slot.active">
                    {{ countryLabel(slot.active.country) }} · <span class="tabular-nums text-[#8EA9C9]">{{ slot.active.exit_ip || slot.active.ip }}</span>
                  </template>
                  <template v-else>离线</template>
                </td>
                <td class="px-3 py-2.5 text-[#00F0FF]">{{ slot.active ? protocolLabel(slot.active.protocol) : '—' }}</td>
                <td class="tabular-nums px-3 py-2.5 text-[#00FF9D]">{{ formatMs(slot.active?.ttfb_ms) }}</td>
                <td class="tabular-nums px-3 py-2.5 text-[#8EA9C9]">{{ slot.active ? formatDurationCN(slot.active.age_seconds) : '—' }}</td>
                <td class="tabular-nums px-4 py-2.5 text-[#EAF6FF]">{{ slot.active?.active_conns ?? 0 }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
    </div>
  </CyberShell>
</template>
