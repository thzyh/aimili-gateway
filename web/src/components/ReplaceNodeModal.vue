<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Gauge, Search, Sparkles, Star, X } from 'lucide-vue-next'
import CountryFlag from './CountryFlag.vue'
import {
  countryLabel,
  formatMbps,
  formatMs,
  ipClassLabel,
  resolveCandidateBandwidth,
  resolveCandidateLifetime,
  resolveCandidateProtocol,
  slotDisplayLabel,
  type CandidateEntry,
  type SpeedtestResult,
} from '../api/v2'

const props = withDefaults(
  defineProps<{
    targetId: string
    mode: 'active' | 'standby' | 'shared'
    currentNodeId?: string
    desiredCountry?: string
    candidates: CandidateEntry[]
    nodeUsage?: Record<
      string,
      {
        kind: 'active' | 'shared_standby' | 'dedicated_standby'
        label: string
        exit_ip?: string
        protocol?: string
        remote_port?: number
      }
    >
    preferOpenVpn?: boolean
    speedtests?: Record<string, SpeedtestResult>
    testingNodeIds?: Record<string, boolean>
    isSpeedVisible?: (nodeId: string, rec?: SpeedtestResult) => boolean
    busy?: boolean
  }>(),
  {
    nodeUsage: () => ({}),
    preferOpenVpn: false,
    speedtests: () => ({}),
    testingNodeIds: () => ({}),
    isSpeedVisible: () => true,
    busy: false,
  },
)

const emit = defineEmits<{
  close: []
  select: [nodeId?: string, country?: string]
  speedtest: [nodeId: string]
  dismissSpeedtest: [nodeId: string, rec: SpeedtestResult]
}>()

const keyword = ref('')
const filterCountry = ref(props.desiredCountry || 'ALL')
const filterClass = ref<'all' | 'residential' | 'favorite'>('all')
const showCooldown = ref(false)

const cooldownCount = computed(() => props.candidates.filter((c) => c.in_cooldown).length)

const countries = computed(() => {
  const set = new Set<string>()
  for (const c of props.candidates) {
    if (c.country) set.add(c.country.toUpperCase())
  }
  return Array.from(set).sort()
})

function effectiveExitIp(node: CandidateEntry): string {
  return props.nodeUsage[node.node_id]?.exit_ip || node.exit_ip || node.ip
}

const filtered = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  return props.candidates.filter((c) => {
    if (!showCooldown.value && c.in_cooldown) return false
    if (filterClass.value === 'residential' && c.ip_class !== 'residential') return false
    if (filterClass.value === 'favorite' && !c.favorite) return false
    if (filterCountry.value !== 'ALL' && c.country.toUpperCase() !== filterCountry.value) return false
    if (kw) {
      const hay = `${c.ip} ${effectiveExitIp(c)} ${c.country} ${c.isp ?? ''} ${c.host_name} ${c.favorite_note ?? ''}`.toLowerCase()
      if (!hay.includes(kw)) return false
    }
    return true
  })
})

const modalTitle = computed(() => {
  if (props.mode === 'standby') return `为 ${slotDisplayLabel(props.targetId)} 指定专属热备节点`
  if (props.mode === 'shared') return `替换共享热备池节点（${props.targetId}）`
  return `为 ${slotDisplayLabel(props.targetId)} 选择替换节点`
})

const actionLabel = computed(() => {
  if (props.busy) return '切换中…'
  if (props.mode === 'standby') return '设为热备'
  if (props.mode === 'shared') return '替换热备'
  return '选此节点'
})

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
    @click.self="!busy && emit('close')"
  >
    <div class="hud-card flex max-h-[84vh] w-full max-w-3xl flex-col overflow-hidden shadow-2xl">
      <!-- 顶部标题栏：关闭按钮固定在绝对右上角 -->
      <div class="flex items-start justify-between gap-3 border-b border-[#00F0FF]/18 px-5 py-4">
        <div class="min-w-0">
          <h3 class="text-sm font-semibold text-[#EAF6FF]">{{ modalTitle }}</h3>
          <p class="mt-0.5 text-xs text-[#8EA9C9]">
            可先点击「测速」核实节点与本机链路预估速率，再先建后拆无感替换（失败自动保留原隧道）
          </p>
        </div>
        <button
          type="button"
          :disabled="busy"
          aria-label="关闭弹窗"
          title="关闭"
          class="inline-flex h-8 w-8 shrink-0 cursor-pointer items-center justify-center rounded-lg border border-[#00F0FF]/20 bg-[#040814]/80 text-[#8EA9C9] transition hover:border-[#00F0FF]/60 hover:text-[#EAF6FF] disabled:opacity-50"
          @click="emit('close')"
        >
          <X class="h-4 w-4" />
        </button>
      </div>

      <!-- 统一等高筛选条 + 智能推荐最优 -->
      <div class="flex flex-wrap items-center gap-2 border-b border-[#00F0FF]/12 bg-[#040814]/55 px-5 py-3">
        <div class="relative min-w-[180px] flex-1">
          <Search class="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-[#5B7699]" />
          <input
            v-model="keyword"
            type="text"
            placeholder="搜索 IP / 运营商 / 备注"
            class="h-8 w-full rounded-lg border border-[#00F0FF]/20 bg-[#040814]/90 pr-2.5 pl-8 text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
          />
        </div>

        <div class="inline-flex h-8 items-center rounded-lg border border-[#00F0FF]/20 bg-[#040814]/85 p-0.5 text-xs">
          <button
            v-for="opt in [
              { k: 'all', l: '全部' },
              { k: 'residential', l: '仅住宅' },
              { k: 'favorite', l: '仅收藏' },
            ]"
            :key="opt.k"
            type="button"
            class="inline-flex h-full cursor-pointer items-center rounded-md px-2.5 transition"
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

        <select
          v-model="filterCountry"
          aria-label="按国家筛选替换节点"
          class="h-8 cursor-pointer rounded-lg border border-[#00F0FF]/20 bg-[#040814]/90 px-2.5 text-xs text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
        >
          <option value="ALL">全部地区</option>
          <option v-for="code in countries" :key="code" :value="code">
            {{ countryLabel(code) }}
          </option>
        </select>

        <button
          v-if="cooldownCount > 0"
          type="button"
          class="inline-flex h-8 cursor-pointer items-center rounded-lg border px-2.5 text-xs transition"
          :class="
            showCooldown
              ? 'border-[#FF4D7D]/45 bg-[#FF4D7D]/15 text-[#FF4D7D]'
              : 'border-[#00F0FF]/18 bg-[#040814]/85 text-[#8EA9C9] hover:text-[#EAF6FF]'
          "
          @click="showCooldown = !showCooldown"
        >
          {{ showCooldown ? `隐藏冷却 (${cooldownCount})` : `显示冷却 (${cooldownCount})` }}
        </button>

        <button
          type="button"
          :disabled="busy"
          class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/40 bg-[#00FF9D]/14 px-3 text-xs font-medium text-[#00FF9D] transition hover:bg-[#00FF9D]/25 disabled:opacity-50"
          @click="emit('select', undefined, filterCountry !== 'ALL' ? filterCountry : undefined)"
        >
          <Sparkles class="h-3.5 w-3.5" />
          智能推荐最优
        </button>
      </div>

      <!-- 候选列表 -->
      <div class="flex-1 overflow-y-auto px-5 py-3">
        <div v-if="filtered.length === 0" class="py-10 text-center text-xs text-[#8EA9C9]">
          当前筛选下暂无可选节点，可放宽条件或先在候选节点池点击「补充该国节点」拉取。
        </div>

        <div v-else class="flex flex-col gap-2">
          <div
            v-for="node in filtered"
            :key="node.node_id"
            class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[#00F0FF]/14 bg-[#040814]/65 px-3.5 py-2.5 transition hover:border-[#00F0FF]/45"
          >
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <CountryFlag :code="node.country" />
                <span class="text-xs font-semibold text-[#EAF6FF]">{{ countryLabel(node.country) }}</span>
                <span class="tabular-nums text-xs text-[#EAF6FF]">{{ effectiveExitIp(node) }}</span>
                <span
                  v-if="effectiveExitIp(node) !== node.ip"
                  :title="`该节点为多线 / NAT 线路：拨号入口 IP ${node.ip} → 实际公网出口 IP ${effectiveExitIp(node)}`"
                  class="tabular-nums rounded border border-[#00F0FF]/18 bg-[#040814]/80 px-1.5 py-0.5 text-[10px] text-[#8EA9C9]"
                >
                  入口 {{ node.ip }}
                </span>
                <Star v-if="node.favorite" class="h-3.5 w-3.5 fill-[#FFB84D] text-[#FFB84D]" />
                <span
                  class="rounded border px-1.5 py-0.5 text-[10px] font-medium"
                  :class="
                    node.ip_class === 'residential'
                      ? 'border-[#00FF9D]/35 bg-[#00FF9D]/12 text-[#00FF9D]'
                      : 'border-[#00F0FF]/20 bg-[#00F0FF]/8 text-[#8EA9C9]'
                  "
                >
                  {{ ipClassLabel(node.ip_class) }}
                </span>
                <span
                  v-if="node.node_id === currentNodeId"
                  class="rounded border border-[#00F0FF]/50 bg-[#00F0FF]/18 px-1.5 py-0.5 text-[10px] font-semibold text-[#00F0FF]"
                >
                  当前使用
                </span>
                <span
                  v-else-if="nodeUsage[node.node_id]"
                  class="rounded border px-1.5 py-0.5 text-[10px] font-semibold"
                  :class="
                    nodeUsage[node.node_id].kind === 'active'
                      ? 'border-[#00F0FF]/45 bg-[#00F0FF]/14 text-[#00F0FF]'
                      : 'border-[#FFB84D]/45 bg-[#FFB84D]/14 text-[#FFB84D]'
                  "
                >
                  {{ nodeUsage[node.node_id].label }}
                </span>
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

              <div class="mt-1 flex flex-wrap items-center gap-3 text-[11px] text-[#5B7699]">
                <span class="truncate">{{ node.isp || node.host_name || '志愿者线路' }}</span>
                <span class="tabular-nums text-[#8EA9C9]">评分 {{ node.quality_score }}</span>
                <span
                  class="tabular-nums"
                  :class="
                    resolveCandidateProtocol(node, nodeUsage[node.node_id], preferOpenVpn).protocol === 'openvpn'
                      ? 'text-[#00FF9D]'
                      : 'text-[#00F0FF]'
                  "
                  :title="resolveCandidateProtocol(node, nodeUsage[node.node_id], preferOpenVpn).tooltip"
                >
                  {{ resolveCandidateProtocol(node, nodeUsage[node.node_id], preferOpenVpn).label }}
                  <template v-if="resolveCandidateProtocol(node, nodeUsage[node.node_id], preferOpenVpn).altBadge">
                    ({{ resolveCandidateProtocol(node, nodeUsage[node.node_id], preferOpenVpn).altBadge }})
                  </template>
                </span>
                <span class="tabular-nums text-[#00FF9D]">
                  {{ formatMs(node.l2_ttfb_ms || node.l1_rtt_ms) }}
                </span>
                <span
                  v-if="resolveCandidateBandwidth(node)"
                  :title="resolveCandidateBandwidth(node)!.tooltip"
                  class="tabular-nums"
                  :class="resolveCandidateBandwidth(node)!.highlight ? 'text-[#00FF9D]' : 'text-[#8EA9C9]'"
                >
                  {{ resolveCandidateBandwidth(node)!.label }}
                </span>
                <span
                  v-if="resolveCandidateLifetime(node)"
                  :title="resolveCandidateLifetime(node)!.tooltip"
                  class="tabular-nums"
                  :class="resolveCandidateLifetime(node)!.highlight ? 'text-[#00F0FF]' : 'text-[#5B7699]'"
                >
                  {{ resolveCandidateLifetime(node)!.label }}
                </span>
                <span v-if="node.favorite_note" class="text-[#FFB84D]">备注：{{ node.favorite_note }}</span>
              </div>

              <!-- 弹窗内节点测速结果回显（下载 + 上传 + 首包 + 手动关闭） -->
              <div
                v-if="speedtests[node.node_id] && isSpeedVisible(node.node_id, speedtests[node.node_id])"
                class="mt-1.5 inline-flex items-center gap-2 rounded-md border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-2 py-0.5 text-[11px] text-[#00FF9D]"
              >
                <span class="rounded bg-[#00FF9D]/20 px-1 py-0.2 text-[10px] font-semibold">
                  {{ speedtests[node.node_id].diagnosis || '测速' }}
                </span>
                <span class="tabular-nums">
                  ↓ {{ formatMbps(speedtests[node.node_id].download_mbps) }}
                </span>
                <span class="tabular-nums text-[#00F0FF]">
                  ↑ {{ speedtests[node.node_id].upload_mbps ? formatMbps(speedtests[node.node_id].upload_mbps) : '—' }}
                </span>
                <span v-if="speedtests[node.node_id].ttfb_ms" class="tabular-nums text-[#C9FFE8]/80">
                  · {{ speedtests[node.node_id].ttfb_ms }} ms
                </span>
                <button
                  type="button"
                  aria-label="关闭测速结果"
                  class="inline-flex h-4 w-4 cursor-pointer items-center justify-center rounded hover:bg-[#00FF9D]/20"
                  @click="emit('dismissSpeedtest', node.node_id, speedtests[node.node_id])"
                >
                  <X class="h-3 w-3" />
                </button>
              </div>
            </div>

            <!-- 同排统一 h-8：测速 + 选择替换 -->
            <div class="flex shrink-0 items-center gap-2">
              <button
                type="button"
                :disabled="busy || testingNodeIds[node.node_id]"
                class="inline-flex h-8 cursor-pointer items-center gap-1 rounded-lg border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-2.5 text-xs font-medium text-[#00FF9D] transition hover:bg-[#00FF9D]/20 disabled:opacity-50"
                @click="emit('speedtest', node.node_id)"
              >
                <Gauge class="h-3.5 w-3.5" />
                <span>{{ testingNodeIds[node.node_id] ? '测速中…' : '测速' }}</span>
              </button>
              <button
                type="button"
                :disabled="busy || node.in_cooldown"
                :title="node.in_cooldown ? '该节点近期拨号或探测失败，正在冷却暂避中' : ''"
                class="inline-flex h-8 cursor-pointer items-center rounded-lg border border-[#00F0FF]/40 bg-[#00F0FF]/15 px-3 text-xs font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/28 disabled:cursor-not-allowed disabled:opacity-40"
                @click="emit('select', node.node_id)"
              >
                {{ node.in_cooldown ? '冷却暂避' : actionLabel }}
              </button>
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
