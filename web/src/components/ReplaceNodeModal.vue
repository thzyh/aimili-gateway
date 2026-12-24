<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Search, Sparkles, Star, X } from 'lucide-vue-next'
import CountryFlag from './CountryFlag.vue'
import {
  countryLabel,
  formatMs,
  ipClassLabel,
  slotDisplayLabel,
  type CandidateEntry,
} from '../api/v2'

const props = defineProps<{
  slotId: string
  mode: 'active' | 'standby'
  currentNodeId?: string
  desiredCountry?: string
  candidates: CandidateEntry[]
  busy?: boolean
}>()

const emit = defineEmits<{
  close: []
  select: [nodeId?: string, country?: string]
}>()

const keyword = ref('')
const filterCountry = ref(props.desiredCountry || 'ALL')
const filterClass = ref<'all' | 'residential' | 'favorite'>('all')

const countries = computed(() => {
  const set = new Set<string>()
  for (const c of props.candidates) {
    if (c.country) set.add(c.country.toUpperCase())
  }
  return Array.from(set).sort()
})

const filtered = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  return props.candidates.filter((c) => {
    if (filterClass.value === 'residential' && c.ip_class !== 'residential') return false
    if (filterClass.value === 'favorite' && !c.favorite) return false
    if (filterCountry.value !== 'ALL' && c.country.toUpperCase() !== filterCountry.value) return false
    if (kw) {
      const hay = `${c.ip} ${c.country} ${c.isp ?? ''} ${c.host_name} ${c.favorite_note ?? ''}`.toLowerCase()
      if (!hay.includes(kw)) return false
    }
    return true
  })
})

const modalTitle = computed(() =>
  props.mode === 'standby'
    ? `为 ${slotDisplayLabel(props.slotId)} 指定专属热备节点`
    : `为 ${slotDisplayLabel(props.slotId)} 选择替换节点`,
)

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
      <!-- 顶部标题栏 -->
      <div class="flex flex-wrap items-center justify-between gap-3 border-b border-[#00F0FF]/18 px-5 py-4">
        <div>
          <h3 class="text-sm font-semibold text-[#EAF6FF]">{{ modalTitle }}</h3>
          <p class="mt-0.5 text-xs text-[#8EA9C9]">
            采用先建后拆无感切换：若所选节点验真未通过，将自动保留原健康出口不受影响
          </p>
        </div>
        <div class="flex items-center gap-2">
          <button
            type="button"
            :disabled="busy"
            class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/40 bg-[#00FF9D]/14 px-3 text-xs font-medium text-[#00FF9D] transition hover:bg-[#00FF9D]/25 disabled:opacity-50"
            @click="emit('select', undefined, filterCountry !== 'ALL' ? filterCountry : undefined)"
          >
            <Sparkles class="h-3.5 w-3.5" />
            智能推荐最优
          </button>
          <button
            type="button"
            :disabled="busy"
            aria-label="关闭弹窗"
            class="inline-flex h-8 w-8 cursor-pointer items-center justify-center rounded-lg border border-[#00F0FF]/20 bg-[#040814]/80 text-[#8EA9C9] transition hover:border-[#00F0FF]/60 hover:text-[#EAF6FF] disabled:opacity-50"
            @click="emit('close')"
          >
            <X class="h-4 w-4" />
          </button>
        </div>
      </div>

      <!-- 统一等高筛选条 -->
      <div class="flex flex-wrap items-center gap-2 border-b border-[#00F0FF]/12 bg-[#040814]/55 px-5 py-3">
        <div class="relative flex-1 min-w-[180px]">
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
      </div>

      <!-- 候选列表 -->
      <div class="flex-1 overflow-y-auto px-5 py-3">
        <div v-if="filtered.length === 0" class="py-10 text-center text-xs text-[#8EA9C9]">
          当前筛选下暂无可选节点，可放宽条件或先在候选节点池点击「补充国家」拉取。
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
                <span class="tabular-nums text-xs text-[#8EA9C9]">{{ node.ip }}</span>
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
                  class="rounded border border-[#00F0FF]/40 bg-[#00F0FF]/15 px-1.5 py-0.5 text-[10px] text-[#00F0FF]"
                >
                  当前使用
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
                <span class="tabular-nums text-[#00F0FF]">
                  {{ node.se_port ? `SoftEther :${node.se_port}` : `OpenVPN ${node.ovpn_port || ''}` }}
                </span>
                <span class="tabular-nums text-[#00FF9D]">
                  {{ formatMs(node.l2_ttfb_ms || node.l1_rtt_ms) }}
                </span>
                <span v-if="node.favorite_note" class="text-[#FFB84D]">备注：{{ node.favorite_note }}</span>
              </div>
            </div>

            <button
              type="button"
              :disabled="busy"
              class="inline-flex h-8 shrink-0 cursor-pointer items-center rounded-lg border border-[#00F0FF]/40 bg-[#00F0FF]/15 px-3 text-xs font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/28 disabled:opacity-50"
              @click="emit('select', node.node_id)"
            >
              {{ busy ? '切换中…' : mode === 'standby' ? '设为热备' : '选此节点' }}
            </button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
