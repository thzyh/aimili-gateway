<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowLeftRight, Gauge, RefreshCw, Shield } from 'lucide-vue-next'
import LatencySparkline from './LatencySparkline.vue'
import {
  countryLabel,
  formatDurationCN,
  formatMbps,
  formatMs,
  protocolLabel,
  type InboundPublic,
  type SlotSnapshot,
  type SpeedtestResult,
} from '../api/v2'

const props = defineProps<{
  slot: SlotSnapshot
  inbound?: InboundPublic
  history: number[]
  speedtest?: SpeedtestResult
  standbyMode: 'shared' | 'dedicated'
}>()

const emit = defineEmits<{
  swap: [slotId: string]
  replace: [slotId: string]
  speedtest: [slotId: string]
  changeProtocol: [slotId: string, protocol: 'vless_reality' | 'hysteria2' | 'socks5']
}>()

const busy = ref<'swap' | 'replace' | 'speedtest' | 'proto' | null>(null)

const slotTitle = computed(() => props.slot.slot_id.replace('slot-', '出口 #'))

const healthMeta = computed(() => {
  if (props.slot.health === 'healthy' && props.slot.active) {
    return { label: '运行正常', dot: 'status-pulse-emerald', text: 'text-[#00FF9D]' }
  }
  if (props.slot.health === 'degraded') {
    return { label: '质量波动', dot: 'bg-[#FFB84D]', text: 'text-[#FFB84D]' }
  }
  return { label: '等待拨号', dot: 'bg-[#FF4D7D]', text: 'text-[#FF4D7D]' }
})

const refreshCountdown = computed(() => {
  const age = props.slot.active?.age_seconds ?? 0
  if (!props.slot.active) return '—'
  const remain = Math.max(45 * 60 - age, 0)
  return formatDurationCN(remain)
})

function onProtoChange(evt: Event) {
  const val = (evt.target as HTMLSelectElement).value as 'vless_reality' | 'hysteria2' | 'socks5'
  busy.value = 'proto'
  emit('changeProtocol', props.slot.slot_id, val)
  setTimeout(() => {
    busy.value = null
  }, 600)
}
</script>

<template>
  <article class="hud-card hud-card-interactive flex flex-col justify-between p-4">
    <!-- 顶部：出口编号、状态、底层协议与大号延迟 -->
    <div class="flex items-start justify-between gap-2">
      <div class="min-w-0">
        <div class="flex items-center gap-2">
          <span class="h-2 w-2 rounded-full" :class="healthMeta.dot" />
          <h3 class="text-sm font-semibold text-[#EAF6FF]">{{ slotTitle }}</h3>
          <span class="rounded-md border border-[#00F0FF]/25 bg-[#00F0FF]/10 px-1.5 py-0.5 text-[11px] font-medium text-[#00F0FF]">
            {{ slot.active ? protocolLabel(slot.active.protocol) : '待分配' }}
          </span>
        </div>
        <p class="mt-1 truncate text-xs text-[#8EA9C9]">
          <template v-if="slot.active">
            {{ countryLabel(slot.active.country) }} · 出口 IP
            <span class="tabular-nums text-[#EAF6FF]">{{ slot.active.exit_ip || slot.active.ip }}</span>
          </template>
          <template v-else>
            尚未绑定活跃住宅隧道
          </template>
        </p>
      </div>

      <div class="shrink-0 text-right">
        <div
          class="tabular-nums text-xl font-bold leading-none"
          :class="slot.health === 'healthy' ? 'text-[#00FF9D]' : 'text-[#FFB84D]'"
        >
          {{ formatMs(slot.active?.ttfb_ms) }}
        </div>
        <div class="mt-1 text-[11px]" :class="healthMeta.text">
          {{ healthMeta.label }}
        </div>
      </div>
    </div>

    <!-- 中部：实时延迟波形面积图 -->
    <div class="my-3 rounded-lg border border-[#00F0FF]/10 bg-[#040814]/50 px-2 pt-2">
      <LatencySparkline :points="history" :healthy="slot.health === 'healthy'" :height="42" />
    </div>

    <!-- 公网入站协议切换 + 45m 防老化提示 + 测速回显 -->
    <div class="mb-3 flex flex-wrap items-center justify-between gap-2 text-[11px] text-[#8EA9C9]">
      <div class="flex items-center gap-1.5">
        <Shield class="h-3.5 w-3.5 text-[#00F0FF]" />
        <span>入站</span>
        <select
          :value="inbound?.protocol || 'vless_reality'"
          :disabled="busy === 'proto'"
          aria-label="切换公网入站协议"
          class="cursor-pointer rounded border border-[#00F0FF]/30 bg-[#040814]/90 px-1.5 py-0.5 text-[11px] font-medium text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
          @change="onProtoChange"
        >
          <option value="vless_reality">VLESS REALITY</option>
          <option value="hysteria2">Hysteria2</option>
          <option value="socks5">SOCKS5H</option>
        </select>
        <span class="tabular-nums text-[#00F0FF]">:{{ inbound?.public_port ?? '—' }}</span>
      </div>

      <div class="tabular-nums">
        距自动刷新 {{ refreshCountdown }}
      </div>
    </div>

    <!-- 测速结果内联条（如有） -->
    <div
      v-if="speedtest"
      class="mb-3 flex items-center justify-between rounded-lg border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-2.5 py-1.5 text-[11px] text-[#00FF9D]"
    >
      <span>最新测速</span>
      <span class="tabular-nums font-semibold">
        {{ formatMbps(speedtest.download_mbps) }} · 出口 {{ speedtest.exit_ip }}
      </span>
    </div>

    <!-- 专属热备模式下的内联热备状态条 -->
    <div
      v-if="standbyMode === 'dedicated'"
      class="mb-3 flex items-center justify-between rounded-lg border border-[#00F0FF]/18 bg-[#040814]/65 px-2.5 py-1.5 text-[11px]"
    >
      <span class="text-[#8EA9C9]">专属热备</span>
      <span v-if="slot.dedicated_standby" class="tabular-nums text-[#00F0FF]">
        {{ countryLabel(slot.dedicated_standby.country) }} · {{ formatMs(slot.dedicated_standby.ttfb_ms) }}
      </span>
      <span v-else class="text-[#5B7699]">后台补位中…</span>
    </div>

    <!-- 底部：三项核心快捷操作 -->
    <div class="grid grid-cols-3 gap-2">
      <button
        type="button"
        class="inline-flex cursor-pointer items-center justify-center gap-1 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/75 px-2 py-1.5 text-xs font-medium text-[#EAF6FF] transition hover:border-[#00F0FF]/60 hover:text-[#00F0FF]"
        @click="emit('swap', slot.slot_id)"
      >
        <ArrowLeftRight class="h-3.5 w-3.5" />
        互换热备
      </button>
      <button
        type="button"
        class="inline-flex cursor-pointer items-center justify-center gap-1 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/75 px-2 py-1.5 text-xs font-medium text-[#EAF6FF] transition hover:border-[#00F0FF]/60 hover:text-[#00F0FF]"
        @click="emit('replace', slot.slot_id)"
      >
        <RefreshCw class="h-3.5 w-3.5" />
        换节点
      </button>
      <button
        type="button"
        class="inline-flex cursor-pointer items-center justify-center gap-1 rounded-lg border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-2 py-1.5 text-xs font-medium text-[#00FF9D] transition hover:bg-[#00FF9D]/20"
        @click="emit('speedtest', slot.slot_id)"
      >
        <Gauge class="h-3.5 w-3.5" />
        测速
      </button>
    </div>
  </article>
</template>
