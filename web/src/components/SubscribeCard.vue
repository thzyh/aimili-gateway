<script setup lang="ts">
import { computed, ref } from 'vue'
import { Check, Copy, Maximize2, QrCode, ShieldCheck } from 'lucide-vue-next'
import LocalQrCode from './LocalQrCode.vue'
import type { CandidateStats, RouterSnapshot, SubscriptionInfo } from '../api/v2'

const props = defineProps<{
  subInfo: SubscriptionInfo | null
  routerSnap: RouterSnapshot | null
  candidateStats: CandidateStats | null
}>()

const emit = defineEmits<{
  zoomQr: [title: string, subtitle: string, uri: string]
}>()

type ClientTab = 'v2ray' | 'clash' | 'shadowrocket'
const activeTab = ref<ClientTab>('v2ray')
const copied = ref(false)

const tabs: { key: ClientTab; label: string }[] = [
  { key: 'v2ray', label: 'v2rayN' },
  { key: 'clash', label: 'Clash' },
  { key: 'shadowrocket', label: 'Shadowrocket' },
]

const activeTabLabel = computed(() => tabs.find((t) => t.key === activeTab.value)?.label ?? '订阅')

const currentUrl = computed(() => {
  if (!props.subInfo?.urls) return ''
  return props.subInfo.urls[activeTab.value] || ''
})

async function copyUrl() {
  if (!currentUrl.value) return
  try {
    await navigator.clipboard.writeText(currentUrl.value)
    copied.value = true
    setTimeout(() => {
      copied.value = false
    }, 1800)
  } catch {
    // ignore
  }
}

function openZoomQr() {
  if (!currentUrl.value) return
  emit(
    'zoomQr',
    `一键三端订阅 · ${activeTabLabel.value}`,
    `覆盖 ${props.subInfo?.node_count ?? 0} 条活跃入站 · 本地实时渲染`,
    currentUrl.value,
  )
}

const healthSummary = computed(() => {
  const slots = props.routerSnap?.slots ?? []
  const total = slots.length
  const healthy = slots.filter((s) => s.health === 'healthy' && s.active).length
  const pct = total > 0 ? Math.round((healthy / total) * 100) : 0
  const activeConns = slots.reduce((sum, s) => sum + (s.active?.active_conns ?? 0), 0)
  const radius = 27
  const circumference = 2 * Math.PI * radius
  const dashOffset = circumference * (1 - pct / 100)
  return { total, healthy, pct, activeConns, radius, circumference, dashOffset }
})
</script>

<template>
  <!-- 宽屏 (>=1200px) 竖排紧贴右侧，中窄屏 (<1200px) 横排两列并置，大幅释放下方候选节点池空间 -->
  <div class="grid h-full grid-cols-1 gap-3 sm:grid-cols-2 min-[1200px]:flex min-[1200px]:flex-col">
    <!-- 紧凑版一键三端订阅卡片（点击二维码即可高清放大） -->
    <section class="hud-card flex flex-1 flex-col justify-between p-3.5">
      <div>
        <div class="mb-2.5 flex items-center justify-between gap-2">
          <div class="flex items-center gap-1.5">
            <QrCode class="h-3.5 w-3.5 text-[#00F0FF]" />
            <h2 class="text-xs font-semibold tracking-wide text-[#EAF6FF]">一键三端订阅</h2>
          </div>
          <span
            v-if="subInfo?.has_acme"
            class="inline-flex h-5 items-center gap-1 rounded-full border border-[#00FF9D]/35 bg-[#00FF9D]/10 px-2 text-[10px] font-medium text-[#00FF9D]"
          >
            <ShieldCheck class="h-2.5 w-2.5" />
            ACME 复用
          </span>
          <span
            v-else
            class="inline-flex h-5 items-center rounded-full border border-[#00F0FF]/25 bg-[#00F0FF]/10 px-2 text-[10px] text-[#8EA9C9]"
          >
            原生订阅
          </span>
        </div>

        <!-- 三端格式切换胶囊（紧凑 h-8） -->
        <div class="mb-2.5 grid h-8 grid-cols-3 gap-1 rounded-lg border border-[#00F0FF]/18 bg-[#040814]/70 p-0.5">
          <button
            v-for="tab in tabs"
            :key="tab.key"
            type="button"
            class="inline-flex h-full cursor-pointer items-center justify-center rounded-md px-1.5 text-[11px] font-medium transition-colors"
            :class="
              activeTab === tab.key
                ? 'bg-[#00F0FF]/18 text-[#00F0FF] shadow-inner'
                : 'text-[#8EA9C9] hover:text-[#EAF6FF]'
            "
            @click="activeTab = tab.key"
          >
            {{ tab.label }}
          </button>
        </div>

        <!-- 紧凑二维码 + 快捷放大（宽屏居中紧凑 138px，点击直接弹高清大图） -->
        <div class="mb-2.5 flex items-center justify-center gap-3 rounded-xl border border-[#00F0FF]/15 bg-[#040814]/60 px-3 py-2.5 min-[1200px]:flex-col min-[1200px]:gap-2">
          <button
            type="button"
            :disabled="!currentUrl"
            title="点击放大高清二维码"
            class="group relative shrink-0 cursor-pointer rounded-lg transition hover:ring-2 hover:ring-[#00F0FF]/60 disabled:cursor-default"
            @click="openZoomQr"
          >
            <LocalQrCode :value="currentUrl" :size="136" />
          </button>
          <div class="flex flex-col items-start gap-1 text-[11px] text-[#8EA9C9] min-[1200px]:items-center min-[1200px]:text-center">
            <span>覆盖 <strong class="tabular-nums text-[#EAF6FF]">{{ subInfo?.node_count ?? 0 }}</strong> 条活跃入站</span>
            <button
              type="button"
              :disabled="!currentUrl"
              class="inline-flex h-6 cursor-pointer items-center gap-1 rounded border border-[#00F0FF]/25 bg-[#00F0FF]/10 px-2 text-[10px] font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/20 disabled:opacity-40"
              @click="openZoomQr"
            >
              <Maximize2 class="h-2.5 w-2.5" />
              <span>放大扫码</span>
            </button>
          </div>
        </div>
      </div>

      <!-- 订阅地址与一键复制（紧凑 h-8） -->
      <div class="flex items-center gap-1.5">
        <input
          type="text"
          readonly
          :value="currentUrl || '请先在系统设置中保存公网主机或域名'"
          class="tabular-nums h-8 w-full min-w-0 truncate rounded-lg border border-[#00F0FF]/20 bg-[#040814]/80 px-2.5 text-[11px] text-[#8EA9C9] outline-none"
          aria-label="订阅地址"
        />
        <button
          type="button"
          :disabled="!currentUrl"
          class="inline-flex h-8 shrink-0 cursor-pointer items-center justify-center gap-1 whitespace-nowrap rounded-lg border border-[#00F0FF]/40 bg-[#00F0FF]/15 px-3 text-[11px] font-medium leading-none text-[#00F0FF] transition hover:bg-[#00F0FF]/25 disabled:cursor-not-allowed disabled:opacity-40"
          @click="copyUrl"
        >
          <Check v-if="copied" class="h-3 w-3 text-[#00FF9D]" />
          <Copy v-else class="h-3 w-3" />
          <span>{{ copied ? '已复制' : '复制' }}</span>
        </button>
      </div>
    </section>

    <!-- 紧凑版出口链路健康度卡片 -->
    <section class="hud-card flex flex-col justify-center p-3.5">
      <div class="mb-2 flex items-center justify-between">
        <h2 class="text-xs font-semibold tracking-wide text-[#EAF6FF]">出口链路健康度</h2>
        <span class="tabular-nums text-[11px] text-[#8EA9C9]">
          {{ healthSummary.healthy }} / {{ healthSummary.total }} 在线
        </span>
      </div>

      <div class="flex items-center gap-3">
        <div class="relative flex h-16 w-16 shrink-0 items-center justify-center">
          <svg class="h-16 w-16 -rotate-90" viewBox="0 0 68 68" aria-hidden="true">
            <circle
              cx="34"
              cy="34"
              :r="healthSummary.radius"
              fill="none"
              stroke="rgba(0, 240, 255, 0.14)"
              stroke-width="6"
            />
            <circle
              cx="34"
              cy="34"
              :r="healthSummary.radius"
              fill="none"
              stroke="url(#healthRingGrad)"
              stroke-width="6"
              stroke-linecap="round"
              :stroke-dasharray="healthSummary.circumference"
              :stroke-dashoffset="healthSummary.dashOffset"
              class="transition-all duration-500"
            />
            <defs>
              <linearGradient id="healthRingGrad" x1="0%" y1="0%" x2="100%" y2="0%">
                <stop offset="0%" stop-color="#00F0FF" />
                <stop offset="100%" stop-color="#00FF9D" />
              </linearGradient>
            </defs>
          </svg>
          <span class="tabular-nums absolute text-xs font-bold text-[#EAF6FF]">
            {{ healthSummary.pct }}%
          </span>
        </div>

        <div class="grid flex-1 grid-cols-2 gap-1.5 text-xs">
          <div class="rounded-lg border border-[#00F0FF]/12 bg-[#040814]/55 px-2.5 py-1.5">
            <div class="text-[10px] text-[#8EA9C9]">住宅候选</div>
            <div class="tabular-nums text-xs font-semibold text-[#00FF9D]">
              {{ candidateStats?.residential ?? 0 }}
            </div>
          </div>
          <div class="rounded-lg border border-[#00F0FF]/12 bg-[#040814]/55 px-2.5 py-1.5">
            <div class="text-[10px] text-[#8EA9C9]">已收藏</div>
            <div class="tabular-nums text-xs font-semibold text-[#FFB84D]">
              {{ candidateStats?.favorites ?? 0 }}
            </div>
          </div>
          <div class="rounded-lg border border-[#00F0FF]/12 bg-[#040814]/55 px-2.5 py-1.5">
            <div class="text-[10px] text-[#8EA9C9]">已验真</div>
            <div class="tabular-nums text-xs font-semibold text-[#00F0FF]">
              {{ candidateStats?.verified_l2 ?? 0 }}
            </div>
          </div>
          <div class="rounded-lg border border-[#00F0FF]/12 bg-[#040814]/55 px-2.5 py-1.5">
            <div class="text-[10px] text-[#8EA9C9]">活跃连接</div>
            <div class="tabular-nums text-xs font-semibold text-[#EAF6FF]">
              {{ healthSummary.activeConns }}
            </div>
          </div>
        </div>
      </div>
    </section>
  </div>
</template>
