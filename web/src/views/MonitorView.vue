<script setup lang="ts">
import { computed, onMounted } from 'vue'
import { Activity, Cpu, HardDrive, History, Radio } from 'lucide-vue-next'
import CyberShell from '../components/CyberShell.vue'
import CountryFlag from '../components/CountryFlag.vue'
import { useGateway } from '../composables/useGateway'
import {
  countryLabel,
  formatBytes,
  formatDurationCN,
  formatMiB,
  formatMs,
  protocolLabel,
  slotDisplayLabel,
} from '../api/v2'

const { state, loadAll } = useGateway()

onMounted(() => {
  if (!state.overview) {
    void loadAll()
  }
})

const host = computed(() => state.overview?.host)
const events = computed(() => state.overview?.events ?? [])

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

function formatEventTime(ts: string): string {
  if (!ts) return '—'
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ts
  return d.toLocaleTimeString('zh-CN', { hour12: false })
}
</script>

<template>
  <CyberShell>
    <div class="flex flex-col gap-5">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h1 class="text-base font-semibold text-[#EAF6FF]">运行监控与事件时间线</h1>
          <p class="mt-0.5 text-xs text-[#8EA9C9]">
            单条 3 秒低频 SSE 增量遥测（切后台标签页自动暂停监听，零 VPS 负担）
          </p>
        </div>
        <span
          class="inline-flex h-8 items-center gap-1.5 rounded-full border px-3 text-xs font-medium"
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

      <!-- 4 项核心资源指标卡（flex-col justify-between 严格等高对齐） -->
      <div class="grid auto-rows-fr grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <div class="hud-card flex flex-col justify-between p-4">
          <div class="flex items-center justify-between text-xs text-[#8EA9C9]">
            <span>网关进程 RSS</span>
            <Activity class="h-4 w-4 text-[#00F0FF]" />
          </div>
          <div class="tabular-nums my-2 text-2xl font-bold text-[#00FF9D]">
            {{ formatMiB(host?.available ? host.process_rss_mib : host?.heap_inuse_mib) }}
          </div>
          <p class="tabular-nums text-[11px] text-[#5B7699]">
            Go 堆占用 {{ formatMiB(host?.heap_inuse_mib) }} · 协程 {{ host?.goroutines ?? 0 }}
          </p>
        </div>

        <div class="hud-card flex flex-col justify-between p-4">
          <div class="flex items-center justify-between text-xs text-[#8EA9C9]">
            <span>VPS 物理内存</span>
            <HardDrive class="h-4 w-4 text-[#00F0FF]" />
          </div>
          <div class="tabular-nums my-2 text-2xl font-bold text-[#EAF6FF]">
            {{ host?.available ? `${Math.round(host.mem_used_mib)} / ${Math.round(host.mem_total_mib)} MiB` : '非 Linux 环境' }}
          </div>
          <div class="h-1.5 w-full overflow-hidden rounded-full bg-[#0E1E3B]">
            <div class="h-full rounded-full bg-gradient-to-r from-[#00F0FF] to-[#00FF9D]" :style="{ width: `${memPercent}%` }" />
          </div>
        </div>

        <div class="hud-card flex flex-col justify-between p-4">
          <div class="flex items-center justify-between text-xs text-[#8EA9C9]">
            <span>zswap / Swap 水位</span>
            <HardDrive class="h-4 w-4 text-[#00FF9D]" />
          </div>
          <div class="tabular-nums my-2 text-2xl font-bold text-[#00F0FF]">
            {{ host?.available ? `${Math.round(host.swap_used_mib)} / ${Math.round(host.swap_total_mib)} MiB` : '—' }}
          </div>
          <div class="h-1.5 w-full overflow-hidden rounded-full bg-[#0E1E3B]">
            <div class="h-full rounded-full bg-[#00F0FF]" :style="{ width: `${swapPercent}%` }" />
          </div>
        </div>

        <div class="hud-card flex flex-col justify-between p-4">
          <div class="flex items-center justify-between text-xs text-[#8EA9C9]">
            <span>1 分钟负载 / 运行时长</span>
            <Cpu class="h-4 w-4 text-[#00F0FF]" />
          </div>
          <div class="tabular-nums my-2 text-2xl font-bold text-[#EAF6FF]">
            {{ host?.available ? host.load1.toFixed(2) : '—' }}
          </div>
          <p class="tabular-nums text-[11px] text-[#5B7699]">
            已连续运行 {{ formatDurationCN(host?.uptime_seconds) }} · 排空旧代际 {{ state.overview?.router?.draining_count ?? 0 }}
          </p>
        </div>
      </div>

      <!-- 各出口代际、实时流量与防老化详表 -->
      <section class="hud-card overflow-hidden">
        <div class="border-b border-[#00F0FF]/18 px-5 py-3.5">
          <h2 class="text-sm font-semibold text-[#EAF6FF]">活跃出口代际、流量统计与主动刷新状态</h2>
        </div>
        <div class="overflow-x-auto">
          <table class="w-full min-w-[760px] border-collapse text-left text-xs">
            <thead>
              <tr class="border-b border-[#00F0FF]/14 bg-[#040814]/60 text-[11px] text-[#8EA9C9]">
                <th class="px-4 py-2.5">出口</th>
                <th class="px-3 py-2.5">代际</th>
                <th class="px-3 py-2.5">地区与出口 IP</th>
                <th class="px-3 py-2.5">出口协议</th>
                <th class="px-3 py-2.5">实时延迟</th>
                <th class="px-3 py-2.5">累计流量（↑ / ↓）</th>
                <th class="px-3 py-2.5">在线时长</th>
                <th class="px-4 py-2.5">活跃连接</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-[#00F0FF]/10">
              <tr v-for="slot in state.overview?.router?.slots ?? []" :key="slot.slot_id">
                <td class="px-4 py-2.5 font-medium text-[#EAF6FF]">{{ slotDisplayLabel(slot.slot_id) }}</td>
                <td class="tabular-nums px-3 py-2.5 text-[#00F0FF]">
                  {{ slot.active ? `第 ${slot.active.generation} 代` : '—' }}
                </td>
                <td class="px-3 py-2.5 text-[#EAF6FF]">
                  <div v-if="slot.active" class="flex items-center gap-2">
                    <CountryFlag :code="slot.active.country" />
                    <span>{{ countryLabel(slot.active.country) }}</span>
                    <span class="tabular-nums text-[#8EA9C9]">{{ slot.active.exit_ip || slot.active.ip }}</span>
                  </div>
                  <span v-else class="text-[#5B7699]">离线</span>
                </td>
                <td class="px-3 py-2.5 text-[#00F0FF]">{{ slot.active ? protocolLabel(slot.active.protocol) : '—' }}</td>
                <td class="tabular-nums px-3 py-2.5 text-[#00FF9D]">{{ formatMs(slot.active?.ttfb_ms) }}</td>
                <td class="tabular-nums px-3 py-2.5 text-[#8EA9C9]">
                  ↑ {{ formatBytes(slot.tx_bytes) }} / ↓ {{ formatBytes(slot.rx_bytes) }}
                </td>
                <td class="tabular-nums px-3 py-2.5 text-[#8EA9C9]">{{ slot.active ? formatDurationCN(slot.active.age_seconds) : '—' }}</td>
                <td class="tabular-nums px-4 py-2.5 text-[#EAF6FF]">{{ slot.active?.active_conns ?? 0 }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <!-- 近期切换与运行事件时间线 -->
      <section class="hud-card overflow-hidden">
        <div class="flex items-center justify-between border-b border-[#00F0FF]/18 px-5 py-3.5">
          <div class="flex items-center gap-2">
            <History class="h-4 w-4 text-[#00F0FF]" />
            <h2 class="text-sm font-semibold text-[#EAF6FF]">近期切换与运行事件</h2>
          </div>
          <span class="tabular-nums text-xs text-[#8EA9C9]">最近 {{ events.length }} 条</span>
        </div>

        <div v-if="events.length === 0" class="px-5 py-8 text-center text-xs text-[#8EA9C9]">
          暂无后台事件记录，发生切换、防老化刷新、测速或系统更新时会实时记录在此。
        </div>

        <div v-else class="max-h-80 divide-y divide-[#00F0FF]/10 overflow-y-auto">
          <div
            v-for="(ev, idx) in events"
            :key="`${ev.timestamp}-${idx}`"
            class="flex flex-wrap items-center gap-3 px-5 py-2.5 text-xs hover:bg-[#00F0FF]/[0.03]"
          >
            <span class="tabular-nums w-16 shrink-0 text-[11px] text-[#5B7699]">{{ formatEventTime(ev.timestamp) }}</span>
            <span
              class="inline-flex h-5 shrink-0 items-center rounded border px-2 text-[10px] font-medium"
              :class="
                ev.severity === 'error'
                  ? 'border-[#FF4D7D]/40 bg-[#FF4D7D]/12 text-[#FF4D7D]'
                  : ev.severity === 'warning'
                    ? 'border-[#FFB84D]/40 bg-[#FFB84D]/12 text-[#FFB84D]'
                    : ev.severity === 'success'
                      ? 'border-[#00FF9D]/35 bg-[#00FF9D]/10 text-[#00FF9D]'
                      : 'border-[#00F0FF]/30 bg-[#00F0FF]/10 text-[#00F0FF]'
              "
            >
              {{ ev.phase }}
            </span>
            <span class="shrink-0 font-medium text-[#EAF6FF]">{{ ev.target }}</span>
            <span class="min-w-0 flex-1 text-[#8EA9C9]">{{ ev.message }}</span>
          </div>
        </div>
      </section>
    </div>
  </CyberShell>
</template>
