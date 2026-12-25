<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Check, Copy, LogOut, Network, QrCode, Radio, Settings, Shield, ShieldCheck, X } from 'lucide-vue-next'
import LocalQrCode from './LocalQrCode.vue'
import { useGateway } from '../composables/useGateway'
import { formatDurationCN, formatMiB } from '../api/v2'

const route = useRoute()
const router = useRouter()
const { state, logout, dismissNotice, pauseNotice, resumeNotice, pushNotice } = useGateway()

const navItems = [
  { to: '/', label: '出口总览', icon: Shield },
  { to: '/socks5h', label: 'SOCKS5H 代理池', icon: Network },
  { to: '/settings', label: '系统设置', icon: Settings },
]

// 方案 C：顶部发光「一键订阅 / 扫码」悬浮抽屉
type ClientTab = 'v2ray' | 'clash' | 'shadowrocket'
const subPopoverOpen = ref(false)
const subTab = ref<ClientTab>('v2ray')
const subCopied = ref(false)
const subDockRef = ref<HTMLElement | null>(null)

const subTabs: { key: ClientTab; label: string }[] = [
  { key: 'v2ray', label: 'v2rayN' },
  { key: 'clash', label: 'Clash' },
  { key: 'shadowrocket', label: 'Shadowrocket' },
]

const currentSubUrl = computed(() => {
  if (!state.subInfo?.urls) return ''
  return state.subInfo.urls[subTab.value] || ''
})

async function copySubUrl() {
  if (!currentSubUrl.value) return
  try {
    await navigator.clipboard.writeText(currentSubUrl.value)
    subCopied.value = true
    pushNotice('success', '已复制当前客户端订阅链接')
    setTimeout(() => {
      subCopied.value = false
    }, 1800)
  } catch {
    pushNotice('error', '复制失败，请手动选中订阅地址复制')
  }
}

function onGlobalClick(evt: MouseEvent) {
  if (!subPopoverOpen.value) return
  const el = subDockRef.value
  if (el && !el.contains(evt.target as Node)) {
    subPopoverOpen.value = false
  }
}

function onGlobalKeydown(evt: KeyboardEvent) {
  if (evt.key === 'Escape' && subPopoverOpen.value) {
    subPopoverOpen.value = false
  }
}

onMounted(() => {
  window.addEventListener('mousedown', onGlobalClick)
  window.addEventListener('keydown', onGlobalKeydown)
})

onUnmounted(() => {
  window.removeEventListener('mousedown', onGlobalClick)
  window.removeEventListener('keydown', onGlobalKeydown)
})

const vpsSummary = computed(() => {
  const host = state.overview?.host
  const r = state.overview?.router
  const rss = host?.available ? formatMiB(host.process_rss_mib) : formatMiB(host?.heap_inuse_mib)
  const memTotal = host?.available && host.mem_total_mib > 0 ? `${Math.round(host.mem_total_mib)} MiB` : '512 MiB'
  const swap = host?.available ? `${Math.round(host.swap_used_mib)} MiB` : '0 MiB'
  const activeCount = r?.slots?.filter((s) => s.active).length ?? 0
  const totalSlots = r?.active_slot_count ?? 4
  const tooltip = host?.available
    ? `宿主机已用 ${Math.round(host.mem_used_mib)}/${Math.round(host.mem_total_mib)} MiB · 负载 ${host.load1.toFixed(2)} · 运行 ${formatDurationCN(host.uptime_seconds)} · 协程 ${host.goroutines}`
    : '实时运行遥测'
  return { rss, memTotal, swap, activeCount, totalSlots, tooltip }
})

async function handleLogout() {
  await logout()
  await router.replace('/login')
}
</script>

<template>
  <div class="cyber-canvas min-h-screen text-[#EAF6FF]">
    <!-- 顶部全宽悬浮玻璃导航条（100% 铺满左右边缘，零黑边浪费） -->
    <header class="sticky top-0 z-30 border-b border-[#00F0FF]/18 bg-[#040814]/86 backdrop-blur-md">
      <div class="flex w-full flex-wrap items-center justify-between gap-2.5 px-4 py-2 lg:px-6">
        <!-- 左侧品牌标识 -->
        <RouterLink to="/" class="flex items-center gap-2.5 no-underline">
          <div class="flex h-9 w-9 items-center justify-center rounded-xl border border-[#00F0FF]/45 bg-[#00F0FF]/12 text-[#00F0FF]">
            <Radio class="h-4 w-4" />
          </div>
          <div class="leading-tight">
            <div class="text-sm font-bold tracking-wide text-[#EAF6FF]">Aimili 网关</div>
            <p class="mt-0.5 text-[11px] text-[#5B7699]">智能多出口控制中心</p>
          </div>
        </RouterLink>

        <!-- 中间悬浮玻璃导航胶囊 -->
        <nav aria-label="主导航" class="hud-pill inline-flex h-9 max-w-full items-center gap-1 overflow-x-auto p-1">
          <RouterLink
            v-for="item in navItems"
            :key="item.to"
            :to="item.to"
            class="inline-flex h-full shrink-0 items-center gap-1.5 whitespace-nowrap rounded-full px-3 text-xs font-medium no-underline transition"
            :class="
              route.path === item.to
                ? 'bg-[#00F0FF]/20 text-[#00F0FF]'
                : 'text-[#8EA9C9] hover:text-[#EAF6FF]'
            "
          >
            <component :is="item.icon" class="h-3.5 w-3.5" />
            <span>{{ item.label }}</span>
          </RouterLink>
        </nav>

        <!-- 右侧：实时 VPS 遥测胶囊 + 方案 C 发光「一键订阅 / 扫码」悬浮抽屉 + 退出 -->
        <div class="flex items-center gap-2">
          <div
            :title="vpsSummary.tooltip"
            class="hud-pill hidden h-9 items-center gap-2.5 px-3 text-[11px] lg:inline-flex"
          >
            <span class="flex items-center gap-1.5">
              <span
                class="h-2 w-2 rounded-full"
                :class="state.sseConnected ? 'status-pulse-emerald' : 'bg-[#FFB84D]'"
              />
              <span class="text-[#8EA9C9]">进程</span>
              <span class="tabular-nums font-semibold text-[#00FF9D]">{{ vpsSummary.rss }}</span>
              <span class="text-[#5B7699]">/ {{ vpsSummary.memTotal }}</span>
            </span>
            <span class="text-[#00F0FF]/25">|</span>
            <span class="tabular-nums text-[#8EA9C9]">
              Swap <strong class="text-[#EAF6FF]">{{ vpsSummary.swap }}</strong>
            </span>
            <span class="text-[#00F0FF]/25">|</span>
            <span class="tabular-nums text-[#00F0FF]">
              {{ vpsSummary.activeCount }}/{{ vpsSummary.totalSlots }} 活跃出口
            </span>
          </div>

          <!-- 一键三端订阅 / 扫码 悬浮抽屉触发按钮 -->
          <div ref="subDockRef" class="relative">
            <button
              type="button"
              :aria-expanded="subPopoverOpen"
              class="inline-flex h-9 cursor-pointer items-center gap-1.5 whitespace-nowrap rounded-full border px-3.5 text-xs font-semibold transition"
              :class="
                subPopoverOpen
                  ? 'border-[#00F0FF] bg-[#00F0FF]/25 text-[#EAF6FF] shadow-[0_0_16px_rgba(0,240,255,0.35)]'
                  : 'border-[#00F0FF]/55 bg-[#00F0FF]/14 text-[#00F0FF] shadow-[0_0_12px_rgba(0,240,255,0.18)] hover:bg-[#00F0FF]/24'
              "
              @click="subPopoverOpen = !subPopoverOpen"
            >
              <QrCode class="h-3.5 w-3.5" />
              <span>一键订阅 / 扫码</span>
            </button>

            <!-- 悬浮玻璃订阅卡片（外层纯 absolute 容器避免被 .hud-card 的 position:relative 覆盖） -->
            <div
              v-if="subPopoverOpen"
              class="absolute top-full right-0 z-50 mt-2.5 w-[348px] max-w-[calc(100vw-2rem)]"
            >
              <div class="hud-card border-[#00F0FF]/45 bg-[#050C1D]/96 p-4 shadow-[0_18px_48px_rgba(0,0,0,0.68)] backdrop-blur-xl">
                <div class="mb-3 flex items-center justify-between gap-2">
                  <div class="flex items-center gap-2">
                    <QrCode class="h-4 w-4 text-[#00F0FF]" />
                    <span class="text-xs font-semibold text-[#EAF6FF]">一键三端订阅</span>
                    <span
                      v-if="state.subInfo?.has_acme"
                      class="inline-flex h-5 items-center gap-1 rounded-full border border-[#00FF9D]/35 bg-[#00FF9D]/10 px-2 text-[10px] font-medium text-[#00FF9D]"
                    >
                      <ShieldCheck class="h-2.5 w-2.5" />
                      ACME 复用
                    </span>
                  </div>
                  <button
                    type="button"
                    aria-label="关闭订阅抽屉"
                    class="inline-flex h-6 w-6 cursor-pointer items-center justify-center rounded-md border border-[#00F0FF]/20 text-[#8EA9C9] transition hover:border-[#00F0FF]/55 hover:text-[#EAF6FF]"
                    @click="subPopoverOpen = false"
                  >
                    <X class="h-3.5 w-3.5" />
                  </button>
                </div>

                <!-- 三端客户端切换 -->
                <div class="mb-3 grid h-8 grid-cols-3 gap-1 rounded-lg border border-[#00F0FF]/18 bg-[#040814]/80 p-0.5">
                  <button
                    v-for="tab in subTabs"
                    :key="tab.key"
                    type="button"
                    class="inline-flex h-full cursor-pointer items-center justify-center rounded-md px-2 text-[11px] font-medium transition-colors"
                    :class="
                      subTab === tab.key
                        ? 'bg-[#00F0FF]/20 text-[#00F0FF]'
                        : 'text-[#8EA9C9] hover:text-[#EAF6FF]'
                    "
                    @click="subTab = tab.key"
                  >
                    {{ tab.label }}
                  </button>
                </div>

                <!-- 高清本地二维码 -->
                <div class="mb-3 flex flex-col items-center justify-center rounded-xl border border-[#00F0FF]/16 bg-[#040814]/70 px-4 py-3.5">
                  <LocalQrCode :value="currentSubUrl" :size="192" />
                  <p class="mt-2.5 text-[11px] text-[#8EA9C9]">
                    本地实时渲染 · 覆盖 <strong class="tabular-nums text-[#EAF6FF]">{{ state.subInfo?.node_count ?? 0 }}</strong> 条活跃入站
                  </p>
                </div>

                <!-- 订阅链接复制 -->
                <div class="flex items-center gap-1.5">
                  <input
                    type="text"
                    readonly
                    :value="currentSubUrl || '请先在系统设置中保存公网主机或域名'"
                    class="tabular-nums h-8 w-full min-w-0 truncate rounded-lg border border-[#00F0FF]/20 bg-[#040814]/85 px-2.5 text-[11px] text-[#8EA9C9] outline-none"
                    aria-label="订阅地址"
                  />
                  <button
                    type="button"
                    :disabled="!currentSubUrl"
                    class="inline-flex h-8 shrink-0 cursor-pointer items-center gap-1 whitespace-nowrap rounded-lg border border-[#00F0FF]/45 bg-[#00F0FF]/16 px-3 text-[11px] font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/28 disabled:opacity-40"
                    @click="copySubUrl"
                  >
                    <Check v-if="subCopied" class="h-3 w-3 text-[#00FF9D]" />
                    <Copy v-else class="h-3 w-3" />
                    <span>{{ subCopied ? '已复制' : '复制' }}</span>
                  </button>
                </div>
              </div>
            </div>
          </div>

          <button
            type="button"
            title="退出登录"
            aria-label="退出登录"
            class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-full border border-[#00F0FF]/22 bg-[#040814]/80 px-3 text-xs text-[#8EA9C9] transition hover:border-[#FF4D7D]/50 hover:text-[#FF4D7D]"
            @click="handleLogout"
          >
            <LogOut class="h-3.5 w-3.5" />
            <span class="hidden sm:inline">退出</span>
          </button>
        </div>
      </div>
    </header>

    <!-- 全局可手动关闭 Toast 提示 -->
    <div
      v-if="state.notices.length > 0"
      class="fixed right-4 bottom-4 z-50 flex w-[calc(100vw-2rem)] max-w-sm flex-col gap-2"
      role="status"
      aria-live="polite"
    >
      <div
        v-for="n in state.notices"
        :key="n.id"
        class="flex items-start justify-between gap-2.5 rounded-xl border px-3.5 py-2.5 text-xs font-medium shadow-lg backdrop-blur-md"
        :class="
          n.kind === 'error'
            ? 'border-[#FF4D7D]/50 bg-[#2A0B18]/94 text-[#FFD6E1]'
            : n.kind === 'success'
              ? 'border-[#00FF9D]/45 bg-[#06241B]/94 text-[#C9FFE8]'
              : 'border-[#00F0FF]/40 bg-[#081A33]/94 text-[#EAF6FF]'
        "
        @mouseenter="pauseNotice(n.id)"
        @mouseleave="resumeNotice(n.id)"
      >
        <span class="leading-relaxed">{{ n.text }}</span>
        <button
          type="button"
          aria-label="关闭提示"
          title="关闭提示"
          class="inline-flex h-5 w-5 shrink-0 cursor-pointer items-center justify-center rounded-md opacity-75 transition hover:bg-white/10 hover:opacity-100"
          @click="dismissNotice(n.id)"
        >
          <X class="h-3.5 w-3.5" />
        </button>
      </div>
    </div>

    <!-- 全屏无黑边主内容区 -->
    <main class="w-full px-4 py-3 lg:px-6">
      <slot />
    </main>
  </div>
</template>
