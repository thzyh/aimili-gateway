<script setup lang="ts">
import { computed, ref } from 'vue'
import { Gauge, RefreshCw, Search, Star } from 'lucide-vue-next'
import {
  countryLabel,
  formatMbps,
  formatMs,
  ipClassLabel,
  type CandidateEntry,
  type SpeedtestResult,
} from '../api/v2'

const props = withDefaults(
  defineProps<{
    candidates: CandidateEntry[]
    slotIds: string[]
    refreshing?: boolean
    speedtests?: Record<string, SpeedtestResult>
    maxRows?: number
  }>(),
  {
    refreshing: false,
    speedtests: () => ({}),
    maxRows: 0,
  },
)

const emit = defineEmits<{
  refresh: []
  toggleFavorite: [node: CandidateEntry]
  speedtest: [nodeId: string]
  assignSlot: [slotId: string, nodeId: string]
}>()

const keyword = ref('')
const filterClass = ref<'all' | 'residential' | 'favorite'>('all')
const filterCountry = ref('ALL')
const selectedTargetSlot = ref('slot-1')

const countries = computed(() => {
  const set = new Set<string>()
  for (const c of props.candidates) {
    if (c.country) set.add(c.country.toUpperCase())
  }
  return Array.from(set).sort()
})

const filtered = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  let list = props.candidates.filter((c) => {
    if (filterClass.value === 'residential' && c.ip_class !== 'residential') return false
    if (filterClass.value === 'favorite' && !c.favorite) return false
    if (filterCountry.value !== 'ALL' && c.country.toUpperCase() !== filterCountry.value) return false
    if (kw) {
      const hay = `${c.node_id} ${c.host_name} ${c.ip} ${c.country} ${c.isp ?? ''}`.toLowerCase()
      if (!hay.includes(kw)) return false
    }
    return true
  })
  if (props.maxRows > 0 && list.length > props.maxRows) {
    list = list.slice(0, props.maxRows)
  }
  return list
})

function scoreBlocks(score: number): number {
  const s = Number.isFinite(score) ? Math.max(0, Math.min(100, score)) : 0
  return Math.round(s / 10)
}
</script>

<template>
  <!-- 方案一：全宽单列紧凑数据表（不使用双列展示） -->
  <section class="hud-card overflow-hidden">
    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-[#00F0FF]/18 px-5 py-3.5">
      <div class="flex items-center gap-2.5">
        <h2 class="text-sm font-semibold tracking-wide text-[#EAF6FF]">住宅候选节点池</h2>
        <span class="tabular-nums rounded-full border border-[#00F0FF]/25 bg-[#00F0FF]/10 px-2 py-0.5 text-xs text-[#00F0FF]">
          共 {{ candidates.length }} 条
        </span>
      </div>

      <div class="flex flex-wrap items-center gap-2">
        <!-- 搜索框 -->
        <div class="relative">
          <Search class="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-[#5B7699]" />
          <input
            v-model="keyword"
            type="text"
            placeholder="搜索 IP / ISP / 地区"
            class="w-44 rounded-lg border border-[#00F0FF]/20 bg-[#040814]/80 py-1.5 pr-2.5 pl-8 text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
          />
        </div>

        <!-- 类型筛选 -->
        <div class="flex rounded-lg border border-[#00F0FF]/20 bg-[#040814]/75 p-0.5 text-xs">
          <button
            v-for="opt in [
              { k: 'all', l: '全部' },
              { k: 'residential', l: '仅住宅' },
              { k: 'favorite', l: '仅收藏' },
            ]"
            :key="opt.k"
            type="button"
            class="cursor-pointer rounded-md px-2.5 py-1 transition"
            :class="
              filterClass === opt.k
                ? 'bg-[#00F0FF]/20 font-medium text-[#00F0FF]'
                : 'text-[#8EA9C9] hover:text-[#EAF6FF]'
            "
            @click="filterClass = opt.k as 'all' | 'residential' | 'favorite'"
          >
            {{ opt.l }}
          </button>
        </div>

        <!-- 国家筛选 -->
        <select
          v-model="filterCountry"
          aria-label="按地区筛选候选节点"
          class="cursor-pointer rounded-lg border border-[#00F0FF]/20 bg-[#040814]/85 px-2.5 py-1.5 text-xs text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
        >
          <option value="ALL">全部地区</option>
          <option v-for="code in countries" :key="code" :value="code">
            {{ countryLabel(code) }}
          </option>
        </select>

        <!-- 目标分配槽位 -->
        <select
          v-model="selectedTargetSlot"
          aria-label="指定替换的目标出口槽位"
          class="cursor-pointer rounded-lg border border-[#00F0FF]/20 bg-[#040814]/85 px-2.5 py-1.5 text-xs text-[#00F0FF] outline-none focus:border-[#00F0FF]"
        >
          <option v-for="sid in slotIds" :key="sid" :value="sid">
            目标：{{ sid.replace('slot-', '出口 #') }}
          </option>
        </select>

        <!-- 刷新池 -->
        <button
          type="button"
          :disabled="refreshing"
          class="inline-flex cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/40 bg-[#00F0FF]/15 px-3 py-1.5 text-xs font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/25 disabled:opacity-50"
          @click="emit('refresh')"
        >
          <RefreshCw class="h-3.5 w-3.5" :class="{ 'animate-spin': refreshing }" />
          {{ refreshing ? '采集中…' : '刷新节点池' }}
        </button>
      </div>
    </div>

    <!-- 单列全宽数据表 -->
    <div class="overflow-x-auto">
      <table class="w-full min-w-[780px] border-collapse text-left text-xs">
        <thead>
          <tr class="border-b border-[#00F0FF]/14 bg-[#040814]/60 text-[11px] font-medium text-[#8EA9C9]">
            <th class="w-12 px-4 py-2.5">收藏</th>
            <th class="px-3 py-2.5">地区与节点</th>
            <th class="px-3 py-2.5">线路属性</th>
            <th class="px-3 py-2.5">质量评分</th>
            <th class="px-3 py-2.5">传输协议</th>
            <th class="px-3 py-2.5">实测延迟</th>
            <th class="px-4 py-2.5 text-right">快捷操作</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-[#00F0FF]/10">
          <tr
            v-for="node in filtered"
            :key="node.node_id"
            class="transition-colors hover:bg-[#00F0FF]/[0.05]"
          >
            <td class="px-4 py-2.5">
              <button
                type="button"
                class="cursor-pointer rounded p-1 transition hover:bg-[#00F0FF]/10"
                :aria-label="node.favorite ? '取消收藏' : '加入收藏'"
                @click="emit('toggleFavorite', node)"
              >
                <Star
                  class="h-4 w-4"
                  :class="node.favorite ? 'fill-[#FFB84D] text-[#FFB84D]' : 'text-[#5B7699] hover:text-[#FFB84D]'"
                />
              </button>
            </td>

            <td class="px-3 py-2.5">
              <div class="flex items-center gap-2">
                <span class="font-medium text-[#EAF6FF]">{{ countryLabel(node.country) }}</span>
                <span class="tabular-nums text-[#8EA9C9]">{{ node.ip }}</span>
                <span
                  v-if="node.recalled_home"
                  class="rounded border border-[#00FF9D]/35 bg-[#00FF9D]/10 px-1.5 py-0.5 text-[10px] text-[#00FF9D]"
                >
                  48h稳态召回
                </span>
                <span
                  v-if="node.in_cooldown"
                  class="rounded border border-[#FF4D7D]/40 bg-[#FF4D7D]/15 px-1.5 py-0.5 text-[10px] text-[#FF4D7D]"
                >
                  冷却中
                </span>
              </div>
              <div class="mt-0.5 max-w-xs truncate text-[11px] text-[#5B7699]">
                {{ node.isp || node.host_name || '志愿者线路' }}
              </div>
            </td>

            <td class="px-3 py-2.5">
              <span
                class="inline-flex items-center rounded-md border px-2 py-0.5 text-[11px] font-medium"
                :class="
                  node.ip_class === 'residential'
                    ? 'border-[#00FF9D]/35 bg-[#00FF9D]/12 text-[#00FF9D]'
                    : node.ip_class === 'public_shared'
                      ? 'border-[#FF4D7D]/30 bg-[#FF4D7D]/10 text-[#FF4D7D]'
                      : 'border-[#00F0FF]/20 bg-[#00F0FF]/8 text-[#8EA9C9]'
                "
              >
                {{ ipClassLabel(node.ip_class) }}
              </span>
            </td>

            <td class="px-3 py-2.5">
              <div class="flex items-center gap-2">
                <div class="flex gap-0.5" aria-hidden="true">
                  <span
                    v-for="idx in 10"
                    :key="idx"
                    class="h-2.5 w-1.5 rounded-[2px]"
                    :class="
                      idx <= scoreBlocks(node.quality_score)
                        ? node.quality_score >= 75
                          ? 'bg-[#00FF9D]'
                          : 'bg-[#00F0FF]'
                        : 'bg-[#132342]'
                    "
                  />
                </div>
                <span class="tabular-nums text-[11px] font-semibold text-[#EAF6FF]">
                  {{ node.quality_score }}
                </span>
              </div>
            </td>

            <td class="px-3 py-2.5">
              <span
                v-if="node.se_port && node.se_port > 0"
                class="tabular-nums rounded border border-[#00F0FF]/30 bg-[#00F0FF]/10 px-2 py-0.5 text-[11px] text-[#00F0FF]"
              >
                SoftEther :{{ node.se_port }}
              </span>
              <span
                v-else
                class="tabular-nums rounded border border-[#8EA9C9]/25 bg-[#040814]/60 px-2 py-0.5 text-[11px] text-[#8EA9C9]"
              >
                OpenVPN {{ node.ovpn_port ? `:${node.ovpn_port}` : '' }}
              </span>
            </td>

            <td class="px-3 py-2.5">
              <div class="tabular-nums font-medium text-[#EAF6FF]">
                {{ formatMs(node.l2_ttfb_ms || node.l1_rtt_ms) }}
              </div>
              <div v-if="speedtests[node.node_id]" class="tabular-nums text-[10px] text-[#00FF9D]">
                {{ formatMbps(speedtests[node.node_id].download_mbps) }}
              </div>
            </td>

            <td class="px-4 py-2.5 text-right">
              <div class="inline-flex items-center gap-1.5">
                <button
                  type="button"
                  class="inline-flex cursor-pointer items-center gap-1 rounded-md border border-[#00F0FF]/25 bg-[#040814]/80 px-2.5 py-1 text-[11px] text-[#EAF6FF] transition hover:border-[#00F0FF] hover:text-[#00F0FF]"
                  @click="emit('speedtest', node.node_id)"
                >
                  <Gauge class="h-3 w-3" />
                  测速
                </button>
                <button
                  type="button"
                  class="cursor-pointer rounded-md border border-[#00FF9D]/35 bg-[#00FF9D]/12 px-2.5 py-1 text-[11px] font-medium text-[#00FF9D] transition hover:bg-[#00FF9D]/25"
                  @click="emit('assignSlot', selectedTargetSlot, node.node_id)"
                >
                  设为{{ selectedTargetSlot.replace('slot-', '出口#') }}
                </button>
              </div>
            </td>
          </tr>

          <tr v-if="filtered.length === 0">
            <td colspan="7" class="px-4 py-10 text-center text-xs text-[#8EA9C9]">
              当前筛选条件下暂无候选节点，可点击右上角「刷新节点池」执行 L0/L1/L2 住宅采集。
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>
