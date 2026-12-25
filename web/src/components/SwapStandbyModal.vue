<script setup lang="ts">
import { onBeforeUnmount, onMounted } from 'vue'
import { ArrowLeftRight, Gauge, X } from 'lucide-vue-next'
import CountryFlag from './CountryFlag.vue'
import {
  countryLabel,
  formatMbps,
  formatMs,
  slotDisplayLabel,
  type SpeedtestResult,
  type TunnelSnapshot,
} from '../api/v2'

const props = withDefaults(
  defineProps<{
    slotId: string
    desiredCountry?: string
    currentActive?: TunnelSnapshot | null
    standbys: TunnelSnapshot[]
    speedtests?: Record<string, SpeedtestResult>
    busy?: boolean
  }>(),
  {
    speedtests: () => ({}),
    busy: false,
  },
)

const emit = defineEmits<{
  close: []
  confirm: [standbyNodeId: string]
}>()

function isCountryMatch(country: string): boolean {
  if (!props.desiredCountry) return false
  return country.toUpperCase() === props.desiredCountry.toUpperCase()
}

function onKeydown(evt: KeyboardEvent) {
  if (evt.key === 'Escape' && !props.busy) emit('close')
}

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-[#020612]/80 p-4 backdrop-blur-sm"
    role="dialog"
    aria-modal="true"
    aria-label="选择要互换的共享热备节点"
    @click.self="!busy && emit('close')"
  >
    <div class="hud-card flex w-full max-w-xl flex-col overflow-hidden shadow-2xl">
      <!-- 顶部栏：关闭按钮固定在绝对右上角 -->
      <div class="flex items-start justify-between gap-3 border-b border-[#00F0FF]/18 px-5 py-4">
        <div class="min-w-0">
          <h3 class="text-sm font-semibold text-[#EAF6FF]">
            为 {{ slotDisplayLabel(slotId) }} 选择互换的共享热备节点
          </h3>
          <p class="mt-0.5 text-xs text-[#8EA9C9]">
            零拨号毫秒级互换：选定热备立即升为主出口，原健康出口自动回流至共享热备池
          </p>
        </div>

        <button
          type="button"
          :disabled="busy"
          aria-label="关闭互换弹窗"
          title="关闭"
          class="inline-flex h-8 w-8 shrink-0 cursor-pointer items-center justify-center rounded-lg border border-[#00F0FF]/20 bg-[#040814]/80 text-[#8EA9C9] transition hover:border-[#00F0FF]/60 hover:text-[#EAF6FF] disabled:opacity-50"
          @click="emit('close')"
        >
          <X class="h-4 w-4" />
        </button>
      </div>

      <!-- 当前现役出口对照提示 -->
      <div
        v-if="currentActive"
        class="flex flex-wrap items-center justify-between gap-2 border-b border-[#00F0FF]/12 bg-[#040814]/55 px-5 py-2.5 text-xs text-[#8EA9C9]"
      >
        <div class="flex items-center gap-2">
          <span>当前现役：</span>
          <CountryFlag :code="currentActive.country" />
          <span class="font-medium text-[#EAF6FF]">{{ countryLabel(currentActive.country) }}</span>
          <span class="tabular-nums text-[#8EA9C9]">{{ currentActive.exit_ip || currentActive.ip }}</span>
        </div>
        <span v-if="desiredCountry" class="rounded border border-[#00F0FF]/25 bg-[#00F0FF]/10 px-2 py-0.5 text-[11px] text-[#00F0FF]">
          本出口偏好：{{ countryLabel(desiredCountry) }}
        </span>
      </div>

      <!-- 共享热备候选列表 -->
      <div class="max-h-[60vh] overflow-y-auto px-5 py-3.5">
        <div v-if="standbys.length === 0" class="py-8 text-center text-xs text-[#8EA9C9]">
          共享热备池当前暂无已预热节点，请稍候后台补位完成。
        </div>

        <div v-else class="flex flex-col gap-2.5">
          <div
            v-for="(st, idx) in standbys"
            :key="st.node_id"
            class="flex flex-wrap items-center justify-between gap-3 rounded-xl border bg-[#040814]/70 px-3.5 py-3 transition hover:border-[#00FF9D]/55"
            :class="isCountryMatch(st.country) ? 'border-[#00FF9D]/40' : 'border-[#00F0FF]/18'"
          >
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <span class="h-2 w-2 shrink-0 rounded-full bg-[#00FF9D]" />
                <span class="text-xs font-semibold text-[#EAF6FF]">热备 {{ idx + 1 }}</span>
                <CountryFlag :code="st.country" />
                <span class="text-xs font-medium text-[#EAF6FF]">{{ countryLabel(st.country) }}</span>
                <span
                  v-if="isCountryMatch(st.country)"
                  class="rounded border border-[#00FF9D]/40 bg-[#00FF9D]/14 px-1.5 py-0.5 text-[10px] font-medium text-[#00FF9D]"
                >
                  符合偏好
                </span>
              </div>
              <div class="mt-1 flex flex-wrap items-center gap-3 text-[11px] text-[#8EA9C9]">
                <span class="tabular-nums">出口 IP {{ st.exit_ip || st.ip }}</span>
                <span class="tabular-nums text-[#00FF9D]">延迟 {{ formatMs(st.ttfb_ms) }}</span>
                <span
                  v-if="speedtests[st.node_id]"
                  class="inline-flex items-center gap-1 rounded border border-[#00FF9D]/25 bg-[#00FF9D]/10 px-1.5 py-0.5 text-[10px] text-[#00FF9D]"
                >
                  <Gauge class="h-2.5 w-2.5" />
                  <span class="tabular-nums">↓ {{ formatMbps(speedtests[st.node_id].download_mbps) }}</span>
                </span>
              </div>
            </div>

            <button
              type="button"
              :disabled="busy"
              class="inline-flex h-8 shrink-0 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/40 bg-[#00FF9D]/14 px-3 text-xs font-medium text-[#00FF9D] transition hover:bg-[#00FF9D]/26 disabled:opacity-50"
              @click="emit('confirm', st.node_id)"
            >
              <ArrowLeftRight class="h-3.5 w-3.5" />
              <span>{{ busy ? '互换中…' : '互换此热备' }}</span>
            </button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
