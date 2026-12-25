<script setup lang="ts">
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { LogOut, Network, Radio, Settings, Shield, X } from 'lucide-vue-next'
import { useGateway } from '../composables/useGateway'
import { formatDurationCN, formatMiB } from '../api/v2'

const route = useRoute()
const router = useRouter()
const { state, logout, dismissNotice, pauseNotice, resumeNotice } = useGateway()

const navItems = [
  { to: '/', label: '出口总览', icon: Shield },
  { to: '/socks5h', label: 'SOCKS5H 代理池', icon: Network },
  { to: '/settings', label: '系统设置', icon: Settings },
]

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
    <!-- 顶部悬浮玻璃导航条：所有胶囊与操作按钮统一 h-9 像素齐平 -->
    <header class="sticky top-0 z-30 border-b border-[#00F0FF]/18 bg-[#040814]/84 backdrop-blur-md">
      <div class="mx-auto flex max-w-[1640px] flex-wrap items-center justify-between gap-2.5 px-4 py-2 sm:px-5">
        <!-- 左侧品牌标识（已去除 v2） -->
        <RouterLink to="/" class="flex items-center gap-2.5 no-underline">
          <div class="flex h-9 w-9 items-center justify-center rounded-xl border border-[#00F0FF]/45 bg-[#00F0FF]/12 text-[#00F0FF]">
            <Radio class="h-4 w-4" />
          </div>
          <div class="leading-tight">
            <div class="text-sm font-bold tracking-wide text-[#EAF6FF]">Aimili 网关</div>
            <p class="mt-0.5 text-[11px] text-[#5B7699]">智能多出口控制中心</p>
          </div>
        </RouterLink>

        <!-- 中间悬浮玻璃导航胶囊（统一 h-9） -->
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

        <!-- 右侧实时 VPS 遥测胶囊与退出（统一 h-9） -->
        <div class="flex items-center gap-2.5">
          <div
            :title="vpsSummary.tooltip"
            class="hud-pill hidden h-9 items-center gap-3 px-3.5 text-[11px] md:inline-flex"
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

          <button
            type="button"
            title="退出登录"
            aria-label="退出登录"
            class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-full border border-[#00F0FF]/22 bg-[#040814]/80 px-3.5 text-xs text-[#8EA9C9] transition hover:border-[#FF4D7D]/50 hover:text-[#FF4D7D]"
            @click="handleLogout"
          >
            <LogOut class="h-3.5 w-3.5" />
            <span class="hidden sm:inline">退出</span>
          </button>
        </div>
      </div>
    </header>

    <!-- 全局可手动关闭 Toast 提示（手动点 × 立即关闭 + 8 秒自动收起 + 悬停暂停） -->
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

    <!-- 主内容区 -->
    <main class="mx-auto max-w-[1640px] px-4 py-3 sm:px-5">
      <slot />
    </main>
  </div>
</template>
