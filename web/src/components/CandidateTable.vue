<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ChevronDown, ChevronRight, Gauge, Globe2, RefreshCw, Search, ShieldCheck, ShieldOff, Star, X } from 'lucide-vue-next'
import CountryFlag from './CountryFlag.vue'
import {
  countryLabel,
  formatLocationCN,
  formatMbps,
  formatMs,
  ipClassLabel,
  resolveCandidateBandwidth,
  resolveCandidateLifetime,
  resolveCandidateProtocol,
  slotDisplayLabel,
  type CandidateEntry,
  type CountryAvailability,
  type SpeedtestResult,
} from '../api/v2'

export interface NodeUsageBadge {
  kind: 'active' | 'shared_standby' | 'dedicated_standby'
  label: string
  exit_ip?: string
  protocol?: string
  remote_port?: number
}

const props = withDefaults(
  defineProps<{
    candidates: CandidateEntry[]
    countryStats: CountryAvailability[]
    slotIds: string[]
    nodeUsage?: Record<string, NodeUsageBadge>
    preferOpenVpn?: boolean
    favoritesCount?: number
    refreshing?: boolean
    speedtests?: Record<string, SpeedtestResult>
    isSpeedVisible?: (nodeId: string, rec?: SpeedtestResult) => boolean
    focusCountry?: string
    focusSeq?: number
  }>(),
  {
    nodeUsage: () => ({}),
    preferOpenVpn: false,
    favoritesCount: 0,
    refreshing: false,
    speedtests: () => ({}),
    isSpeedVisible: () => true,
    focusCountry: '',
    focusSeq: 0,
  },
)

const emit = defineEmits<{
  refresh: [country?: string]
  toggleFavorite: [node: CandidateEntry]
  openFavorites: []
  speedtest: [nodeId: string]
  dismissSpeedtest: [nodeId: string, rec: SpeedtestResult]
  inspectIp: [ip: string, label: string]
  assignSlot: [slotId: string, nodeId: string]
  clearCooldown: [nodeId?: string]
}>()

const keyword = ref('')
const filterClass = ref<'all' | 'residential' | 'favorite' | 'cooldown'>('all')
const filterCountry = ref('ALL')
const supplementCountry = ref('')
const sortBy = ref<'residential_first' | 'score' | 'bandwidth' | 'latency' | 'country' | 'recent'>('residential_first')
const selectedTargetSlot = ref('slot-1')
const showCountryDetails = ref(false)

watch(
  () => props.focusSeq,
  () => {
    const cc = (props.focusCountry ?? '').trim().toUpperCase()
    if (!cc) return
    if (props.candidates.some((c) => c.country.toUpperCase() === cc)) {
      filterCountry.value = cc
      filterClass.value = 'all'
      keyword.value = ''
    }
  },
)

const poolCountries = computed(() => {
  const set = new Set<string>()
  for (const c of props.candidates) {
    if (c.country) set.add(c.country.toUpperCase())
  }
  return Array.from(set).sort()
})

const supplementableCountries = computed(() =>
  props.countryStats.filter((st) => st.official_count > 0),
)

watch(supplementableCountries, (list) => {
  if (supplementCountry.value && !list.some((st) => st.code === supplementCountry.value)) {
    supplementCountry.value = ''
  }
})

const cooldownCount = computed(() => props.candidates.filter((c) => c.in_cooldown).length)

function effectiveExitIp(node: CandidateEntry): string {
  return props.nodeUsage[node.node_id]?.exit_ip || node.exit_ip || node.ip
}

function hasDistinctEntryIp(node: CandidateEntry): boolean {
  const exitIp = effectiveExitIp(node)
  return Boolean(exitIp && node.ip && exitIp !== node.ip)
}

const filtered = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  const list = props.candidates.filter((c) => {
    if (filterClass.value === 'residential' && c.ip_class !== 'residential') return false
    if (filterClass.value === 'favorite' && !c.favorite) return false
    if (filterClass.value === 'cooldown' && !c.in_cooldown) return false
    if (filterCountry.value !== 'ALL' && c.country.toUpperCase() !== filterCountry.value) return false
    if (kw) {
      const loc = formatLocationCN(c.region, c.city)
      const hay = `${c.node_id} ${c.host_name} ${c.ip} ${effectiveExitIp(c)} ${c.country} ${c.region ?? ''} ${c.city ?? ''} ${loc} ${c.isp ?? ''} ${c.favorite_note ?? ''}`.toLowerCase()
      if (!hay.includes(kw)) return false
    }
    return true
  })

  return [...list].sort((a, b) => {
    if (a.favorite !== b.favorite) return a.favorite ? -1 : 1
    if (sortBy.value === 'latency') {
      const la = a.l2_ttfb_ms || a.l1_rtt_ms || 999999
      const lb = b.l2_ttfb_ms || b.l1_rtt_ms || 999999
      return la - lb
    }
    if (sortBy.value === 'score') {
      return b.quality_score - a.quality_score
    }
    if (sortBy.value === 'bandwidth') {
      const ba = (a.measured_download_mbps && a.measured_download_mbps > 0 ? a.measured_download_mbps : (a.official_speed_bps || 0) / 1_000_000)
      const bb = (b.measured_download_mbps && b.measured_download_mbps > 0 ? b.measured_download_mbps : (b.official_speed_bps || 0) / 1_000_000)
      return bb - ba || b.quality_score - a.quality_score
    }
    if (sortBy.value === 'country') {
      return (a.country || '').localeCompare(b.country || '') || b.quality_score - a.quality_score
    }
    if (sortBy.value === 'recent') {
      return (b.last_seen_at || '').localeCompare(a.last_seen_at || '')
    }
    // residential_first
    const ra = a.ip_class === 'residential' ? 0 : 1
    const rb = b.ip_class === 'residential' ? 0 : 1
    if (ra !== rb) return ra - rb
    return b.quality_score - a.quality_score
  })
})

function scoreBlocks(score: number): number {
  const s = Number.isFinite(score) ? Math.max(0, Math.min(100, score)) : 0
  return Math.round(s / 10)
}

function cooldownRemaining(until?: string | null): string {
  if (!until) return '冷却中'
  const diffSec = Math.floor((new Date(until).getTime() - Date.now()) / 1000)
  if (!Number.isFinite(diffSec) || diffSec <= 0) return '即将解除'
  const mins = Math.ceil(diffSec / 60)
  return mins >= 60 ? `剩余 ${Math.floor(mins / 60)}h${mins % 60}m` : `剩余 ${mins}m`
}
</script>

<template>
  <!-- 全宽单列紧凑数据表：工具栏所有控件统一 h-8 像素级上下对称对齐 -->
  <section class="hud-card overflow-hidden">
    <!-- 顶部主栏：标题 + 补充国家 + 刷新节点池 -->
    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-[#00F0FF]/18 px-5 py-3.5">
      <div class="flex flex-wrap items-center gap-2.5">
        <h2 class="text-sm font-semibold tracking-wide text-[#EAF6FF]">候选节点池</h2>
        <span class="tabular-nums inline-flex h-6 items-center rounded-full border border-[#00F0FF]/25 bg-[#00F0FF]/10 px-2.5 text-xs text-[#00F0FF]">
          共 {{ candidates.length }} 条
        </span>
        <button
          v-if="countryStats.length > 0"
          type="button"
          class="inline-flex h-6 cursor-pointer items-center gap-1 rounded-full border border-[#00F0FF]/20 bg-[#040814]/80 px-2.5 text-[11px] text-[#8EA9C9] transition hover:border-[#00F0FF]/50 hover:text-[#EAF6FF]"
          @click="showCountryDetails = !showCountryDetails"
        >
          <ChevronDown v-if="showCountryDetails" class="h-3 w-3" />
          <ChevronRight v-else class="h-3 w-3" />
          <span>国家可用性明细（{{ countryStats.length }} 国）</span>
        </button>
      </div>

      <!-- 统一 h-8 工具控件排 -->
      <div class="flex flex-wrap items-center gap-2">
        <!-- 补充国家定向拉取（仅展示官方实时数量 > 0 的国家） -->
        <select
          v-model="supplementCountry"
          aria-label="选择要补充拉取的国家"
          class="h-8 cursor-pointer rounded-lg border border-[#00F0FF]/22 bg-[#040814]/85 px-2.5 text-xs text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
        >
          <option value="">补充国家（定向拉取）</option>
          <option v-for="st in supplementableCountries" :key="st.code" :value="st.code">
            {{ countryLabel(st.code) }} · 官方 {{ st.official_count }}
          </option>
        </select>

        <button
          type="button"
          :disabled="refreshing || !supplementCountry"
          class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/38 bg-[#00FF9D]/12 px-3 text-xs font-medium leading-none text-[#00FF9D] transition hover:bg-[#00FF9D]/22 disabled:cursor-not-allowed disabled:opacity-45"
          @click="emit('refresh', supplementCountry)"
        >
          <Globe2 class="h-3.5 w-3.5" />
          <span>补充该国节点</span>
        </button>

        <button
          type="button"
          class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#FFB84D]/35 bg-[#FFB84D]/10 px-3 text-xs font-medium leading-none text-[#FFB84D] transition hover:bg-[#FFB84D]/20"
          @click="emit('openFavorites')"
        >
          <Star class="h-3.5 w-3.5 fill-[#FFB84D]" />
          <span>收藏管理 ({{ favoritesCount }})</span>
        </button>

        <button
          type="button"
          :disabled="refreshing"
          class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/40 bg-[#00F0FF]/15 px-3 text-xs font-medium leading-none text-[#00F0FF] transition hover:bg-[#00F0FF]/25 disabled:opacity-50"
          @click="emit('refresh')"
        >
          <RefreshCw class="h-3.5 w-3.5" :class="{ 'animate-spin': refreshing }" />
          <span>{{ refreshing ? '采集中…' : '刷新节点池' }}</span>
        </button>
      </div>
    </div>

    <!-- 第二排筛选条：全部控件严格固定 h-8 上下对称 -->
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-[#00F0FF]/12 bg-[#040814]/45 px-5 py-2.5">
      <div class="flex flex-wrap items-center gap-2">
        <!-- 搜索框 -->
        <div class="relative">
          <Search class="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-[#5B7699]" />
          <input
            v-model="keyword"
            type="text"
            placeholder="搜索 IP / 城市 / 运营商 / 备注"
            class="h-8 w-48 rounded-lg border border-[#00F0FF]/20 bg-[#040814]/85 pr-2.5 pl-8 text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
          />
        </div>

        <!-- 类型筛选胶囊（h-8 外框，按钮 h-full） -->
        <div class="inline-flex h-8 items-center rounded-lg border border-[#00F0FF]/20 bg-[#040814]/85 p-0.5 text-xs">
          <button
            v-for="opt in [
              { k: 'all', l: '全部' },
              { k: 'residential', l: '仅住宅' },
              { k: 'favorite', l: '仅收藏' },
              { k: 'cooldown', l: `冷却中 (${cooldownCount})` },
            ]"
            :key="opt.k"
            type="button"
            class="inline-flex h-full cursor-pointer items-center rounded-md px-2.5 leading-none transition"
            :class="
              filterClass === opt.k
                ? 'bg-[#00F0FF]/20 font-medium text-[#00F0FF]'
                : 'text-[#8EA9C9] hover:text-[#EAF6FF]'
            "
            @click="filterClass = opt.k as 'all' | 'residential' | 'favorite' | 'cooldown'"
          >
            {{ opt.l }}
          </button>
        </div>

        <!-- 国家筛选 -->
        <select
          v-model="filterCountry"
          aria-label="按地区筛选候选节点"
          class="h-8 cursor-pointer rounded-lg border border-[#00F0FF]/20 bg-[#040814]/85 px-2.5 text-xs text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
        >
          <option value="ALL">全部地区</option>
          <option v-for="code in poolCountries" :key="code" :value="code">
            {{ countryLabel(code) }}
          </option>
        </select>

        <!-- 多维排序 -->
        <select
          v-model="sortBy"
          aria-label="候选节点排序方式"
          class="h-8 cursor-pointer rounded-lg border border-[#00F0FF]/20 bg-[#040814]/85 px-2.5 text-xs text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
        >
          <option value="residential_first">排序：住宅优先</option>
          <option value="score">排序：质量评分</option>
          <option value="bandwidth">排序：带宽最高</option>
          <option value="latency">排序：延迟最低</option>
          <option value="country">排序：按国家</option>
          <option value="recent">排序：最近检测</option>
        </select>
      </div>

      <div class="flex flex-wrap items-center gap-2">
        <button
          v-if="cooldownCount > 0"
          type="button"
          class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#FF4D7D]/35 bg-[#FF4D7D]/10 px-2.5 text-xs font-medium leading-none text-[#FF4D7D] transition hover:bg-[#FF4D7D]/20"
          @click="emit('clearCooldown', '')"
        >
          <ShieldOff class="h-3.5 w-3.5" />
          <span>一键清空冷却</span>
        </button>

        <!-- 目标分配槽位（去#） -->
        <select
          v-model="selectedTargetSlot"
          aria-label="指定替换的目标出口"
          class="h-8 cursor-pointer rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-2.5 text-xs text-[#00F0FF] outline-none focus:border-[#00F0FF]"
        >
          <option v-for="sid in slotIds" :key="sid" :value="sid">
            目标：{{ slotDisplayLabel(sid) }}
          </option>
        </select>
      </div>
    </div>

    <!-- 可折叠：国家可用性明细 -->
    <div v-if="showCountryDetails && countryStats.length > 0" class="border-b border-[#00F0FF]/14 bg-[#040814]/65 px-5 py-3">
      <div class="mb-2 flex items-center justify-between text-[11px] text-[#8EA9C9]">
        <span>以下为上游实时官方节点分布与本地探测入池统计，点击任意国家可快速筛选或定向补充：</span>
      </div>
      <div class="max-h-52 overflow-auto rounded-lg border border-[#00F0FF]/12">
        <table class="w-full border-collapse text-left text-xs">
          <thead>
            <tr class="border-b border-[#00F0FF]/12 bg-[#071124] text-[11px] text-[#8EA9C9]">
              <th class="px-3 py-2">国家 / 地区</th>
              <th class="px-3 py-2">官方候选</th>
              <th class="px-3 py-2">可拨号入池</th>
              <th class="px-3 py-2">住宅 / 机房</th>
              <th class="px-3 py-2">已验真</th>
              <th class="px-3 py-2 text-right">快捷操作</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-[#00F0FF]/10">
            <tr v-for="st in countryStats" :key="st.code" class="hover:bg-[#00F0FF]/[0.04]">
              <td class="px-3 py-1.5">
                <div class="flex items-center gap-2">
                  <CountryFlag :code="st.code" />
                  <span class="font-medium text-[#EAF6FF]">{{ countryLabel(st.code) }}</span>
                </div>
              </td>
              <td class="tabular-nums px-3 py-1.5 text-[#EAF6FF]">{{ st.official_count }}</td>
              <td class="tabular-nums px-3 py-1.5 text-[#00F0FF]">{{ st.dialable_count }}</td>
              <td class="tabular-nums px-3 py-1.5 text-[#8EA9C9]">
                <span class="text-[#00FF9D]">{{ st.residential_count }}</span> / {{ st.datacenter_count }}
              </td>
              <td class="tabular-nums px-3 py-1.5 text-[#00FF9D]">{{ st.verified_count }}</td>
              <td class="px-3 py-1.5 text-right">
                <button
                  type="button"
                  :disabled="refreshing || st.official_count <= 0"
                  class="inline-flex h-6 cursor-pointer items-center rounded border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-2 text-[11px] text-[#00FF9D] transition hover:bg-[#00FF9D]/20 disabled:cursor-not-allowed disabled:opacity-45"
                  @click="emit('refresh', st.code)"
                >
                  {{ st.official_count > 0 ? '定向补充' : '官方无节点' }}
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>

    <!-- 单列全宽数据表 -->
    <div class="overflow-x-auto">
      <table class="w-full min-w-[820px] border-collapse text-left text-xs">
        <thead>
          <tr class="border-b border-[#00F0FF]/14 bg-[#040814]/60 text-[11px] font-medium whitespace-nowrap text-[#8EA9C9]">
            <th class="w-12 px-4 py-2.5">收藏</th>
            <th class="px-3 py-2.5">地区与节点</th>
            <th class="px-3 py-2.5">线路属性</th>
            <th class="px-3 py-2.5">质量评分</th>
            <th class="px-3 py-2.5">传输协议</th>
            <th class="px-3 py-2.5">实测延迟与速率</th>
            <th class="px-4 py-2.5 text-right">快捷操作</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-[#00F0FF]/10">
          <tr
            v-for="node in filtered"
            :key="node.node_id"
            class="transition-colors hover:bg-[#00F0FF]/[0.05]"
            :class="{ 'opacity-60': node.in_cooldown }"
          >
            <td class="px-4 py-2.5">
              <button
                type="button"
                class="cursor-pointer rounded p-1 transition hover:bg-[#00F0FF]/10"
                :aria-label="node.favorite ? '取消收藏' : '加入收藏'"
                :title="node.favorite_note ? `已收藏：${node.favorite_note}` : (node.favorite ? '点击取消收藏' : '加入收藏')"
                @click="emit('toggleFavorite', node)"
              >
                <Star
                  class="h-4 w-4"
                  :class="node.favorite ? 'fill-[#FFB84D] text-[#FFB84D]' : 'text-[#5B7699] hover:text-[#FFB84D]'"
                />
              </button>
            </td>

            <td class="px-3 py-2.5">
              <div class="flex flex-wrap items-center gap-2">
                <CountryFlag :code="node.country" />
                <span class="font-medium text-[#EAF6FF]">{{ countryLabel(node.country) }}</span>
                <span class="tabular-nums text-[#EAF6FF]">{{ effectiveExitIp(node) }}</span>
                <span
                  v-if="hasDistinctEntryIp(node)"
                  :title="`该节点为多线 / NAT 线路：拨号入口 IP ${node.ip} → 实际公网出口 IP ${effectiveExitIp(node)}`"
                  class="tabular-nums rounded border border-[#00F0FF]/18 bg-[#040814]/80 px-1.5 py-0.5 text-[10px] text-[#8EA9C9]"
                >
                  入口 {{ node.ip }}
                </span>
                <span
                  v-if="nodeUsage[node.node_id]"
                  class="rounded border px-1.5 py-0.5 text-[10px] font-semibold"
                  :class="
                    nodeUsage[node.node_id].kind === 'active'
                      ? 'border-[#00F0FF]/55 bg-[#00F0FF]/18 text-[#00F0FF]'
                      : 'border-[#FFB84D]/50 bg-[#FFB84D]/16 text-[#FFB84D]'
                  "
                >
                  {{ nodeUsage[node.node_id].label }}
                </span>
                <span
                  v-if="node.recalled_home"
                  title="近 48 小时连续验证稳定的住宅节点，当前暂未出现在官方实时列表，已自动召回保留"
                  class="rounded border border-[#00FF9D]/35 bg-[#00FF9D]/10 px-1.5 py-0.5 text-[10px] text-[#00FF9D]"
                >
                  48h稳态召回
                </span>
                <span
                  v-if="node.in_cooldown"
                  :title="node.cooldown_reason || '失败退避冷却中'"
                  class="rounded border border-[#FF4D7D]/40 bg-[#FF4D7D]/15 px-1.5 py-0.5 text-[10px] text-[#FF4D7D]"
                >
                  {{ cooldownRemaining(node.cooldown_until) }}
                </span>
              </div>
              <div class="mt-0.5 flex flex-wrap items-center gap-1.5 text-[11px] text-[#5B7699]">
                <span
                  v-if="formatLocationCN(node.region, node.city)"
                  class="max-w-[160px] truncate text-[#8EA9C9]"
                  :title="formatLocationCN(node.region, node.city)"
                >
                  {{ formatLocationCN(node.region, node.city) }}
                </span>
                <span v-if="formatLocationCN(node.region, node.city)" class="text-[#5B7699]">·</span>
                <span class="max-w-xs truncate">{{ node.isp || node.host_name || '志愿者线路' }}</span>
                <span
                  v-if="node.official_sessions && node.official_sessions > 0"
                  :title="`VPN Gate 官方当前在线人数：${node.official_sessions} 人（人数越少越安静低噪）`"
                  class="tabular-nums"
                  :class="node.official_sessions >= 100 ? 'text-[#FF85A5]' : 'text-[#5B7699]'"
                >
                  · {{ node.official_sessions }}人
                </span>
                <span v-if="node.favorite_note" class="text-[#FFB84D]">· {{ node.favorite_note }}</span>
              </div>
            </td>

            <td class="px-3 py-2.5 whitespace-nowrap">
              <span
                class="inline-flex items-center whitespace-nowrap rounded-md border px-2 py-0.5 text-[11px] font-medium"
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

            <td class="px-3 py-2.5 whitespace-nowrap">
              <div
                class="inline-flex items-center gap-1"
                :title="resolveCandidateProtocol(node, nodeUsage[node.node_id], preferOpenVpn).tooltip"
              >
                <span
                  class="tabular-nums rounded border px-2 py-0.5 text-[11px]"
                  :class="
                    resolveCandidateProtocol(node, nodeUsage[node.node_id], preferOpenVpn).protocol === 'openvpn'
                      ? resolveCandidateProtocol(node, nodeUsage[node.node_id], preferOpenVpn).live
                        ? 'border-[#00FF9D]/45 bg-[#00FF9D]/14 font-medium text-[#00FF9D]'
                        : 'border-[#00FF9D]/30 bg-[#00FF9D]/10 text-[#86EFAC]'
                      : resolveCandidateProtocol(node, nodeUsage[node.node_id], preferOpenVpn).live
                        ? 'border-[#00F0FF]/50 bg-[#00F0FF]/16 font-medium text-[#00F0FF]'
                        : 'border-[#00F0FF]/30 bg-[#00F0FF]/10 text-[#00F0FF]'
                  "
                >
                  {{ resolveCandidateProtocol(node, nodeUsage[node.node_id], preferOpenVpn).label }}
                </span>
                <span
                  v-if="resolveCandidateProtocol(node, nodeUsage[node.node_id], preferOpenVpn).altBadge"
                  class="rounded border border-[#8EA9C9]/20 bg-[#040814]/60 px-1 py-0.5 text-[10px] text-[#5B7699]"
                >
                  {{ resolveCandidateProtocol(node, nodeUsage[node.node_id], preferOpenVpn).altBadge }}
                </span>
              </div>
            </td>

            <td class="px-3 py-2.5">
              <div class="tabular-nums font-medium text-[#EAF6FF]">
                {{ formatMs(node.l2_ttfb_ms || node.l1_rtt_ms) }}
              </div>
              <div
                v-if="resolveCandidateBandwidth(node) || resolveCandidateLifetime(node)"
                class="mt-0.5 flex flex-wrap items-center gap-1 text-[10px]"
              >
                <span
                  v-if="resolveCandidateBandwidth(node)"
                  :title="resolveCandidateBandwidth(node)!.tooltip"
                  class="tabular-nums rounded border px-1 py-0.5"
                  :class="
                    resolveCandidateBandwidth(node)!.highlight
                      ? 'border-[#00FF9D]/35 bg-[#00FF9D]/10 text-[#00FF9D]'
                      : 'border-[#00F0FF]/20 bg-[#040814]/70 text-[#8EA9C9]'
                  "
                >
                  {{ resolveCandidateBandwidth(node)!.label }}
                </span>
                <span
                  v-if="resolveCandidateLifetime(node)"
                  :title="resolveCandidateLifetime(node)!.tooltip"
                  class="tabular-nums rounded border px-1 py-0.5"
                  :class="
                    resolveCandidateLifetime(node)!.highlight
                      ? 'border-[#00F0FF]/35 bg-[#00F0FF]/10 text-[#00F0FF]'
                      : 'border-[#8EA9C9]/20 bg-[#040814]/60 text-[#5B7699]'
                  "
                >
                  {{ resolveCandidateLifetime(node)!.label }}
                </span>
              </div>
              <div
                v-if="speedtests[node.node_id] && isSpeedVisible(node.node_id, speedtests[node.node_id])"
                class="mt-0.5 inline-flex items-center gap-1.5 rounded border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-1.5 py-0.5 text-[10px] text-[#00FF9D]"
              >
                <span class="tabular-nums">↓ {{ formatMbps(speedtests[node.node_id].download_mbps) }}</span>
                <span class="tabular-nums text-[#00F0FF]">
                  ↑ {{ speedtests[node.node_id].upload_mbps ? formatMbps(speedtests[node.node_id].upload_mbps) : '—' }}
                </span>
                <button
                  type="button"
                  aria-label="关闭测速结果"
                  title="关闭测速结果（刷新后不再显示）"
                  class="inline-flex h-3.5 w-3.5 cursor-pointer items-center justify-center rounded hover:bg-[#00FF9D]/20"
                  @click="emit('dismissSpeedtest', node.node_id, speedtests[node.node_id])"
                >
                  <X class="h-2.5 w-2.5" />
                </button>
              </div>
            </td>

            <td class="px-4 py-2 text-right">
              <div class="inline-flex flex-nowrap items-center gap-1.5">
                <button
                  v-if="node.in_cooldown"
                  type="button"
                  class="inline-flex h-7 cursor-pointer items-center gap-1 whitespace-nowrap rounded-md border border-[#FF4D7D]/35 bg-[#FF4D7D]/10 px-2 text-[11px] text-[#FF4D7D] transition hover:bg-[#FF4D7D]/20"
                  @click="emit('clearCooldown', node.node_id)"
                >
                  解封
                </button>
                <button
                  type="button"
                  title="多源交叉体检该节点 IP 的归属地、住宅属性与风控分"
                  class="inline-flex h-7 cursor-pointer items-center gap-1 whitespace-nowrap rounded-md border border-[#00F0FF]/25 bg-[#040814]/80 px-2 text-[11px] text-[#00F0FF] transition hover:border-[#00F0FF] hover:bg-[#00F0FF]/12"
                  @click="emit('inspectIp', effectiveExitIp(node), `${countryLabel(node.country)} · ${effectiveExitIp(node)}`)"
                >
                  <ShieldCheck class="h-3 w-3 shrink-0" />
                  体检
                </button>
                <button
                  type="button"
                  class="inline-flex h-7 cursor-pointer items-center gap-1 whitespace-nowrap rounded-md border border-[#00F0FF]/25 bg-[#040814]/80 px-2 text-[11px] text-[#EAF6FF] transition hover:border-[#00F0FF] hover:text-[#00F0FF]"
                  @click="emit('speedtest', node.node_id)"
                >
                  <Gauge class="h-3 w-3 shrink-0" />
                  测速
                </button>
                <button
                  type="button"
                  class="inline-flex h-7 cursor-pointer items-center whitespace-nowrap rounded-md border border-[#00FF9D]/35 bg-[#00FF9D]/12 px-2.5 text-[11px] font-medium text-[#00FF9D] transition hover:bg-[#00FF9D]/25"
                  @click="emit('assignSlot', selectedTargetSlot, node.node_id)"
                >
                  设为{{ slotDisplayLabel(selectedTargetSlot) }}
                </button>
              </div>
            </td>
          </tr>

          <tr v-if="filtered.length === 0">
            <td colspan="7" class="px-4 py-10 text-center text-xs text-[#8EA9C9]">
              当前筛选条件下暂无候选节点，可点击右上角「刷新节点池」或「补充该国节点」执行采集。
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>
