<script setup lang="ts">
import { computed, ref } from 'vue'
import { Check, Copy, QrCode, ShieldCheck } from 'lucide-vue-next'
import LocalQrCode from './LocalQrCode.vue'
import type { CandidateStats, RouterSnapshot, SubscriptionInfo } from '../api/v2'

const props = defineProps<{
  subInfo: SubscriptionInfo | null
  routerSnap: RouterSnapshot | null
  candidateStats: CandidateStats | null
}>()

type ClientTab = 'v2ray' | 'clash' | 'shadowrocket'
const activeTab = ref<ClientTab>('v2ray')
const copied = ref(false)

const tabs: { key: ClientTab; label: string }[] = [
  { key: 'v2ray', label: 'v2rayN' },
  { key: 'clash', label: 'Clash' },
  { key: 'shadowrocket', label: 'Shadowrocket' },
]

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

const healthSummary = computed(() => {
  const slots = props.routerSnap?.slots ?? []
  const total = slots.length
  const healthy = slots.filter((s) => s.health === 'healthy' && s.active).length
  const pct = total > 0 ? Math.round((healthy / total) * 100) : 0
  const activeConns = slots.reduce((sum, s) => sum + (s.active?.active_conns ?? 0), 0)
  const radius = 38
  const circumference = 2 * Math.PI * radius
  const dashOffset = circumference * (1 - pct / 100)
  return { total, healthy, pct, activeConns, radius, circumference, dashOffset }
})
</script>

<template>
  <!-- h-full flex-col 保证右侧双卡总高度与左侧 2x2 出口 + 热备条底边严格齐平 -->
  <div class="flex h-full flex-col gap-4">
    <!-- 一键三端订阅卡片：二维码容器 flex-1 居中铺满并放大至 212px，消除下方空位 -->
    <section class="hud-card flex flex-1 flex-col justify-between p-5">
      <div class="flex flex-1 flex-col">
        <div class="mb-3 flex items-center justify-between gap-2">
          <div class="flex items-center gap-2">
            <QrCode class="h-4 w-4 text-[#00F0FF]" />
            <h2 class="text-sm font-semibold tracking-wide text-[#EAF6FF]">一键三端订阅</h2>
          </div>
          <span
            v-if="subInfo?.has_acme"
            class="inline-flex h-6 items-center gap-1 rounded-full border border-[#00FF9D]/35 bg-[#00FF9D]/10 px-2.5 text-[11px] font-medium text-[#00FF9D]"
          >
            <ShieldCheck class="h-3 w-3" />
            ACME 证书复用
          </span>
          <span
            v-else
            class="inline-flex h-6 items-center rounded-full border border-[#00F0FF]/25 bg-[#00F0FF]/10 px-2.5 text-[11px] text-[#8EA9C9]"
          >
            原生订阅
          </span>
        </div>

        <!-- 三端格式切换胶囊（统一 h-9） -->
        <div class="mb-3.5 grid h-9 grid-cols-3 gap-1 rounded-lg border border-[#00F0FF]/18 bg-[#040814]/70 p-1">
          <button
            v-for="tab in tabs"
            :key="tab.key"
            type="button"
            class="inline-flex h-full cursor-pointer items-center justify-center rounded-md px-2 text-xs font-medium transition-colors"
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

        <!-- 本地零外网大号二维码（自适应撑满空余区域） -->
        <div class="mb-3.5 flex flex-1 flex-col items-center justify-center rounded-xl border border-[#00F0FF]/15 bg-[#040814]/60 px-4 py-4">
          <LocalQrCode :value="currentUrl" :size="256" />
          <p class="mt-3 text-[11px] text-[#8EA9C9]">
            本地实时渲染 · 覆盖 {{ subInfo?.node_count ?? 0 }} 条活跃入站
          </p>
        </div>
      </div>

      <!-- 订阅地址与一键复制（统一 h-9 严格对称对齐） -->
      <div class="flex items-center gap-2">
        <input
          type="text"
          readonly
          :value="currentUrl || '请先在系统设置中保存公网主机或域名'"
          class="tabular-nums h-9 w-full min-w-0 truncate rounded-lg border border-[#00F0FF]/20 bg-[#040814]/80 px-3 text-xs text-[#8EA9C9] outline-none"
          aria-label="订阅地址"
        />
        <button
          type="button"
          :disabled="!currentUrl"
          class="inline-flex h-9 shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-lg border border-[#00F0FF]/40 bg-[#00F0FF]/15 px-3.5 text-xs font-medium leading-none text-[#00F0FF] transition hover:bg-[#00F0FF]/25 disabled:cursor-not-allowed disabled:opacity-40"
          @click="copyUrl"
        >
          <Check v-if="copied" class="h-3.5 w-3.5 text-[#00FF9D]" />
          <Copy v-else class="h-3.5 w-3.5" />
          <span>{{ copied ? '已复制' : '复制' }}</span>
        </button>
      </div>
    </section>

    <!-- 实时节点健康度环形遥测卡片 -->
    <section class="hud-card p-5">
      <div class="mb-3 flex items-center justify-between">
        <h2 class="text-sm font-semibold tracking-wide text-[#EAF6FF]">出口链路健康度</h2>
        <span class="tabular-nums text-xs text-[#8EA9C9]">
          {{ healthSummary.healthy }} / {{ healthSummary.total }} 在线
        </span>
      </div>

      <div class="flex items-center gap-5">
        <div class="relative flex h-24 w-24 shrink-0 items-center justify-center">
          <svg class="h-24 w-24 -rotate-90" viewBox="0 0 96 96" aria-hidden="true">
            <circle
              cx="48"
              cy="48"
              :r="healthSummary.radius"
              fill="none"
              stroke="rgba(0, 240, 255, 0.14)"
              stroke-width="8"
            />
            <circle
              cx="48"
              cy="48"
              :r="healthSummary.radius"
              fill="none"
              stroke="url(#healthRingGrad)"
              stroke-width="8"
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
          <span class="tabular-nums absolute text-lg font-bold text-[#EAF6FF]">
            {{ healthSummary.pct }}%
          </span>
        </div>

        <div class="grid flex-1 grid-cols-2 gap-2.5 text-xs">
          <div class="rounded-lg border border-[#00F0FF]/12 bg-[#040814]/55 p-2.5">
            <div class="text-[11px] text-[#8EA9C9]">住宅候选</div>
            <div class="tabular-nums mt-0.5 text-sm font-semibold text-[#00FF9D]">
              {{ candidateStats?.residential ?? 0 }}
            </div>
          </div>
          <div class="rounded-lg border border-[#00F0FF]/12 bg-[#040814]/55 p-2.5">
            <div class="text-[11px] text-[#8EA9C9]">已收藏</div>
            <div class="tabular-nums mt-0.5 text-sm font-semibold text-[#FFB84D]">
              {{ candidateStats?.favorites ?? 0 }}
            </div>
          </div>
          <div class="rounded-lg border border-[#00F0FF]/12 bg-[#040814]/55 p-2.5">
            <div class="text-[11px] text-[#8EA9C9]">已验真</div>
            <div class="tabular-nums mt-0.5 text-sm font-semibold text-[#00F0FF]">
              {{ candidateStats?.verified_l2 ?? 0 }}
            </div>
          </div>
          <div class="rounded-lg border border-[#00F0FF]/12 bg-[#040814]/55 p-2.5">
            <div class="text-[11px] text-[#8EA9C9]">活跃连接</div>
            <div class="tabular-nums mt-0.5 text-sm font-semibold text-[#EAF6FF]">
              {{ healthSummary.activeConns }}
            </div>
          </div>
        </div>
      </div>
    </section>
  </div>
</template>
