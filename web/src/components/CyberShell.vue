<script setup lang="ts">
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Activity, Layers, LogOut, Radio, Settings, Shield } from 'lucide-vue-next'
import { useGateway } from '../composables/useGateway'
import { formatMiB } from '../api/v2'

const route = useRoute()
const router = useRouter()
const { state, logout } = useGateway()

const navItems = [
  { to: '/', label: '出口总览', icon: Shield },
  { to: '/pool', label: '候选节点池', icon: Layers },
  { to: '/monitor', label: '运行监控', icon: Activity },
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
  return { rss, memTotal, swap, activeCount, totalSlots }
})

async function handleLogout() {
  await logout()
  await router.replace('/login')
}
</script>

<template>
  <div class="cyber-canvas min-h-screen text-[#EAF6FF]">
    <!-- 方案三顶部悬浮玻璃导航条 + 方案二赛博蓝青微光 -->
    <header class="sticky top-0 z-30 border-b border-[#00F0FF]/18 bg-[#040814]/82 backdrop-blur-md">
      <div class="mx-auto flex max-w-[1440px] flex-wrap items-center justify-between gap-3 px-4 py-3 sm:px-6">
        <!-- 左侧品牌标识 -->
        <RouterLink to="/" class="flex items-center gap-2.5 no-underline">
          <div class="flex h-8 w-8 items-center justify-center rounded-lg border border-[#00F0FF]/45 bg-[#00F0FF]/12 text-[#00F0FF]">
            <Radio class="h-4 w-4" />
          </div>
          <div>
            <div class="flex items-center gap-1.5 text-sm font-bold tracking-wide text-[#EAF6FF]">
              <span>Aimili 网关</span>
              <span class="rounded border border-[#00F0FF]/40 bg-[#00F0FF]/15 px-1.5 py-0.5 text-[10px] font-semibold text-[#00F0FF]">
                v2
              </span>
            </div>
            <p class="text-[11px] text-[#5B7699]">纯 Go 住宅多出口引擎</p>
          </div>
        </RouterLink>

        <!-- 中间悬浮玻璃导航胶囊 -->
        <nav aria-label="主导航" class="hud-pill flex max-w-full items-center gap-1 overflow-x-auto p-1">
          <RouterLink
            v-for="item in navItems"
            :key="item.to"
            :to="item.to"
            class="inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-full px-3 py-1.5 text-xs font-medium no-underline transition"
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

        <!-- 右侧实时 VPS 遥测胶囊与退出 -->
        <div class="flex items-center gap-2.5">
          <div class="hud-pill hidden items-center gap-3 px-3.5 py-1.5 text-[11px] md:flex">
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
            class="inline-flex cursor-pointer items-center gap-1.5 rounded-full border border-[#00F0FF]/22 bg-[#040814]/80 px-3 py-1.5 text-xs text-[#8EA9C9] transition hover:border-[#FF4D7D]/50 hover:text-[#FF4D7D]"
            @click="handleLogout"
          >
            <LogOut class="h-3.5 w-3.5" />
            <span class="hidden sm:inline">退出</span>
          </button>
        </div>
      </div>
    </header>

    <!-- 全局轻量 Toast 提示 -->
    <div
      v-if="state.notices.length > 0"
      class="fixed right-4 bottom-4 z-50 flex max-w-sm flex-col gap-2"
      role="status"
      aria-live="polite"
    >
      <div
        v-for="n in state.notices"
        :key="n.id"
        class="rounded-xl border px-4 py-2.5 text-xs font-medium shadow-lg backdrop-blur-md"
        :class="
          n.kind === 'error'
            ? 'border-[#FF4D7D]/50 bg-[#2A0B18]/92 text-[#FFD6E1]'
            : n.kind === 'success'
              ? 'border-[#00FF9D]/45 bg-[#06241B]/92 text-[#C9FFE8]'
              : 'border-[#00F0FF]/40 bg-[#081A33]/92 text-[#EAF6FF]'
        "
      >
        {{ n.text }}
      </div>
    </div>

    <!-- 主内容区 -->
    <main class="mx-auto max-w-[1440px] px-4 py-5 sm:px-6">
      <slot />
    </main>
  </div>
</template>
