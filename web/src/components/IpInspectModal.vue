<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import {
  AlertTriangle,
  CheckCircle2,
  ExternalLink,
  Globe2,
  LocateFixed,
  RefreshCw,
  Search,
  ShieldAlert,
  ShieldCheck,
  X,
} from 'lucide-vue-next'
import CountryFlag from './CountryFlag.vue'
import {
  countryLabel,
  humanizeError,
  slotDisplayLabel,
  v2Api,
  type IPInspectReport,
  type IPSourceReport,
  type SlotSnapshot,
} from '../api/v2'

const props = defineProps<{
  initialIp?: string
  initialLabel?: string
  slots?: SlotSnapshot[]
}>()

const emit = defineEmits<{
  close: []
}>()

const ipInput = ref((props.initialIp ?? '').trim())
const loading = ref(false)
const detectingLocal = ref(false)
const errorMsg = ref('')
const localMatchHint = ref('')
const report = ref<IPInspectReport | null>(null)

const checkedTimeLabel = computed(() => {
  const raw = report.value?.checked_at
  if (!raw) return '—'
  const dt = new Date(raw)
  if (Number.isNaN(dt.getTime())) return '—'
  return dt.toLocaleTimeString('zh-CN', { hour12: false })
})

const riskColorClass = computed(() => {
  const lvl = report.value?.risk_level
  if (lvl === 'unknown') return 'text-[#8EA9C9]'
  if (lvl === 'high') return 'text-[#FF4D7D]'
  if (lvl === 'medium') return 'text-[#FFB84D]'
  return 'text-[#00FF9D]'
})

const riskBarColorClass = computed(() => {
  const lvl = report.value?.risk_level
  if (lvl === 'unknown') return 'bg-[#5B7699]'
  if (lvl === 'high') return 'bg-[#FF4D7D]'
  if (lvl === 'medium') return 'bg-[#FFB84D]'
  return 'bg-[#00FF9D]'
})

const riskBadgeClass = computed(() => {
  const lvl = report.value?.risk_level
  if (lvl === 'unknown') return 'border-[#8EA9C9]/35 bg-[#071124] text-[#8EA9C9]'
  if (lvl === 'high') return 'border-[#FF4D7D]/45 bg-[#FF4D7D]/15 text-[#FF85A5]'
  if (lvl === 'medium') return 'border-[#FFB84D]/45 bg-[#FFB84D]/15 text-[#FFB84D]'
  return 'border-[#00FF9D]/45 bg-[#00FF9D]/14 text-[#00FF9D]'
})

const hasRiskScore = computed(() => {
  const r = report.value
  return Boolean(r && r.risk_level !== 'unknown' && typeof r.composite_risk_score === 'number' && r.composite_risk_score >= 0)
})

const networkBadgeClass = computed(() => {
  const nt = report.value?.network_type
  if (nt === 'residential') return 'border-[#00FF9D]/45 bg-[#00FF9D]/14 text-[#00FF9D]'
  if (nt === 'mobile') return 'border-[#00F0FF]/45 bg-[#00F0FF]/14 text-[#00F0FF]'
  if (nt === 'datacenter') return 'border-[#FFB84D]/45 bg-[#FFB84D]/14 text-[#FFB84D]'
  return 'border-[#8EA9C9]/30 bg-[#040814]/70 text-[#8EA9C9]'
})

function matchGatewaySlot(ip: string): string {
  const target = ip.trim()
  if (!target || !props.slots) return ''
  const hit = props.slots.find((s) => s.active && (s.active.exit_ip === target || s.active.ip === target))
  if (!hit) return ''
  return slotDisplayLabel(hit.slot_id)
}

async function runInspect(forceRefresh = false) {
  const target = ipInput.value.trim()
  if (!target) {
    errorMsg.value = '请输入要体检的公网 IP，或点击「测本机当前出口」自动读取'
    return
  }
  loading.value = true
  errorMsg.value = ''
  try {
    const res = await v2Api.inspectIP(target, forceRefresh)
    report.value = res
    const matched = matchGatewaySlot(res.ip)
    if (matched) {
      localMatchHint.value = `命中当前活跃节点：${matched}`
    }
  } catch (err) {
    errorMsg.value = humanizeError(err, '多源 IP 体检失败，请稍后重试')
  } finally {
    loading.value = false
  }
}

async function detectBrowserEgressAndInspect() {
  detectingLocal.value = true
  errorMsg.value = ''
  localMatchHint.value = ''
  try {
    let detected = ''
    try {
      const ctrl = new AbortController()
      const t = setTimeout(() => ctrl.abort(), 5000)
      const r = await fetch('https://cloudflare.com/cdn-cgi/trace', { cache: 'no-store', signal: ctrl.signal })
      clearTimeout(t)
      if (r.ok) {
        const text = await r.text()
        const m = text.match(/^ip=(.+)$/m)
        if (m && m[1]) detected = m[1].trim()
      }
    } catch {
      // Fallback to ipify
    }
    if (!detected) {
      const ctrl = new AbortController()
      const t = setTimeout(() => ctrl.abort(), 5000)
      const r = await fetch('https://api.ipify.org?format=json', { cache: 'no-store', signal: ctrl.signal })
      clearTimeout(t)
      if (r.ok) {
        const j = (await r.json()) as { ip?: string }
        if (j.ip) detected = j.ip.trim()
      }
    }
    if (!detected) {
      errorMsg.value = '未能从浏览器读取当前公网出口 IP，请检查网络连接或手动输入 IP'
      return
    }
    ipInput.value = detected
    const matched = matchGatewaySlot(detected)
    localMatchHint.value = matched
      ? `本机浏览器当前出口已命中网关 ${matched}`
      : '本机浏览器当前出口未命中网关活跃出口（可能为直连、分流规则绕过或其他代理）'
    await runInspect(false)
  } catch (err) {
    errorMsg.value = humanizeError(err, '检测本机当前出口 IP 失败')
  } finally {
    detectingLocal.value = false
  }
}

const PLACE_CN: Record<string, string> = {
  tokyo: '东京',
  'tokyo metropolis': '东京都',
  minato: '港区',
  'minato-ku': '港区',
  shinjuku: '新宿区',
  shibuya: '涩谷区',
  osaka: '大阪',
  yokohama: '横滨',
  nagoya: '名古屋',
  sapporo: '札幌',
  fukuoka: '福冈',
  kyoto: '京都',
  kobe: '神户',
  chiba: '千叶',
  saitama: '埼玉',
  kanagawa: '神奈川',
  ibaraki: '茨城',
  seoul: '首尔',
  busan: '釜山',
  incheon: '仁川',
  daegu: '大邱',
  daejeon: '大田',
  gwangju: '光州',
  gyeonggi: '京畿道',
  'gyeonggi-do': '京畿道',
  bangkok: '曼谷',
  'bangkok yai': '曼谷大区',
  nonthaburi: '暖武里',
  'mueang nonthaburi': '暖武里府',
  hanoi: '河内',
  'ho chi minh city': '胡志明市',
  'da nang': '岘港',
  singapore: '新加坡',
  'hong kong': '香港',
  taipei: '台北',
  taichung: '台中',
  kaohsiung: '高雄',
  'los angeles': '洛杉矶',
  'san jose': '圣何塞',
  'san francisco': '旧金山',
  'new york': '纽约',
  seattle: '西雅图',
  dallas: '达拉斯',
  chicago: '芝加哥',
  california: '加利福尼亚',
  london: '伦敦',
  frankfurt: '法兰克福',
  amsterdam: '阿姆斯特丹',
  paris: '巴黎',
  sydney: '悉尼',
  toronto: '多伦多',
  japan: '日本',
  'south korea': '韩国',
  korea: '韩国',
  thailand: '泰国',
  vietnam: '越南',
  'united states': '美国',
  'united kingdom': '英国',
  germany: '德国',
  netherlands: '荷兰',
  canada: '加拿大',
  australia: '澳大利亚',
  france: '法国',
  indonesia: '印度尼西亚',
  malaysia: '马来西亚',
  philippines: '菲律宾',
  india: '印度',
}

function localizePlace(name: string | null | undefined): string {
  const raw = (name ?? '').trim()
  if (!raw) return ''
  const hit = PLACE_CN[raw.toLowerCase()]
  if (hit) return hit
  return raw
}

function sourceDisplayName(source: string): string {
  switch (source) {
    case 'scamalytics.com':
      return 'Scamalytics 欺诈库'
    case 'proxycheck.io':
      return 'ProxyCheck 风控库'
    case 'ipquery.io':
      return 'IPQuery 风险库'
    case 'ip-api.com':
      return 'IP-API 归属与属性'
    case 'ipapi.is':
      return 'IPAPI.is 反向解析'
    case 'ip2location.io':
      return 'IP2Location 地理库'
    case 'blackbox.ipinfo.app':
      return 'IPinfo 代理黑盒'
    default:
      return source
  }
}

const consensusSubLocation = computed(() => {
  if (!report.value) return '—'
  const reg = localizePlace(report.value.consensus_region)
  const city = localizePlace(report.value.consensus_city)
  const parts = [reg, city].filter((v, idx, arr) => Boolean(v) && arr.indexOf(v) === idx)
  return parts.length > 0 ? parts.join(' · ') : '—'
})

const localizedDivergenceNote = computed(() => {
  const note = report.value?.geo_divergence_note ?? ''
  if (!note) return ''
  let out = note
  const sortedEntries = Object.entries(PLACE_CN).sort((a, b) => b[0].length - a[0].length)
  for (const [en, zh] of sortedEntries) {
    const re = new RegExp(`\\b${en.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}\\b`, 'gi')
    out = out.replace(re, zh)
  }
  return out
})

function formatSourceGeo(s: IPSourceReport): string {
  const parts: string[] = []
  if (s.country_code) {
    parts.push(countryLabel(s.country_code))
  } else if (s.country) {
    parts.push(localizePlace(s.country))
  }
  const reg = localizePlace(s.region)
  const city = localizePlace(s.city)
  const sub = [reg, city].filter((v, idx, arr) => Boolean(v) && arr.indexOf(v) === idx).join(' · ')
  if (sub) parts.push(sub)
  return parts.length > 0 ? parts.join(' / ') : '仅做风控/代理判定'
}

function formatSourceVerdict(s: IPSourceReport): string {
  if (!s.ok) return s.error || '查询失败'
  const tags: string[] = []
  if (s.is_tor) tags.push('洋葱路由 (Tor)')
  if (s.is_vpn) tags.push('VPN 标记')
  if (s.is_proxy) {
    if (s.proxy_type) {
      tags.push(/[\u4e00-\u9fa5]/.test(s.proxy_type) ? s.proxy_type : `代理标记 (${s.proxy_type})`)
    } else {
      tags.push('代理标记')
    }
  } else if (s.proxy_type && /[\u4e00-\u9fa5]/.test(s.proxy_type)) {
    tags.push(s.proxy_type)
  }
  if (s.is_datacenter) tags.push('机房/托管商宽')
  if (s.is_mobile) tags.push('移动宽带')
  if (tags.length === 0) {
    if (s.is_proxy === false && s.is_datacenter === false) return '纯净家宽（无代理/机房标记）'
    if (s.is_proxy === false) return '未检出代理标记'
    return '常规运营商线路'
  }
  return tags.join(' · ')
}

const KEY_SUPPORTED_SOURCES = new Set([
  'scamalytics.com',
  'proxycheck.io',
  'ipapi.is',
  'ip2location.io',
])

const apiKeySourcesUsedCount = computed(() => {
  if (!report.value) return 0
  return report.value.sources.filter((s) => s.used_api_key).length
})

function formatQuotaPeriod(period?: string): string {
  return period === 'monthly' ? '本月' : '今日'
}

function formatQuotaText(s: IPSourceReport): string {
  if (typeof s.quota_remaining !== 'number' || Number.isNaN(s.quota_remaining)) {
    return ''
  }
  const limit = s.quota_limit && s.quota_limit > 0 ? ` / ${s.quota_limit}` : ''
  const period = formatQuotaPeriod(s.quota_period)
  const exact = s.quota_exact ? ' · 实时' : ''
  return `剩余 ${s.quota_remaining}${limit}（${period}${exact}）`
}

function sourceSupportsKey(source: string): boolean {
  return KEY_SUPPORTED_SOURCES.has(source)
}

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') emit('close')
}

watch(
  () => props.initialIp,
  (val) => {
    const trimmed = (val ?? '').trim()
    if (trimmed) {
      ipInput.value = trimmed
      void runInspect(false)
    }
  },
)

onMounted(() => {
  window.addEventListener('keydown', onKeydown)
  if (ipInput.value) {
    void runInspect(false)
  }
})

onUnmounted(() => {
  window.removeEventListener('keydown', onKeydown)
})
</script>

<template>
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-[#02050E]/82 p-4 backdrop-blur-sm"
    @click.self="emit('close')"
  >
    <div class="hud-card relative flex max-h-[88vh] w-full max-w-4xl flex-col overflow-hidden border-[#00F0FF]/35">
      <!-- 顶部标题栏（关闭按钮固定右上角） -->
      <div class="flex items-start justify-between gap-3 border-b border-[#00F0FF]/15 px-5 py-4">
        <div class="min-w-0">
          <div class="flex items-center gap-2">
            <ShieldCheck class="h-4 w-4 shrink-0 text-[#00F0FF]" />
            <h3 class="text-sm font-semibold text-[#EAF6FF]">多源代理 IP 深度体检</h3>
            <span
              v-if="initialLabel"
              class="rounded border border-[#00F0FF]/30 bg-[#00F0FF]/10 px-2 py-0.5 text-[11px] font-medium text-[#00F0FF]"
            >
              {{ initialLabel }}
            </span>
          </div>
          <p class="mt-0.5 text-xs text-[#8EA9C9]">
            并行交叉查询 7 个国际情报库（含 3 个独立 0–100 欺诈风控分源），核对归属地分歧、住宅家宽属性与代理标记
          </p>
        </div>

        <button
          type="button"
          aria-label="关闭体检弹窗"
          class="inline-flex h-8 w-8 shrink-0 cursor-pointer items-center justify-center rounded-lg border border-[#00F0FF]/20 bg-[#040814]/85 text-[#8EA9C9] transition hover:border-[#00F0FF]/60 hover:text-[#EAF6FF]"
          @click="emit('close')"
        >
          <X class="h-4 w-4" />
        </button>
      </div>

      <!-- 搜索与快捷检测区 -->
      <div class="border-b border-[#00F0FF]/12 bg-[#040814]/65 px-5 py-3">
        <form class="flex flex-wrap items-center gap-2" @submit.prevent="runInspect(false)">
          <div class="relative min-w-[200px] flex-1">
            <Search class="pointer-events-none absolute top-1/2 left-3 h-3.5 w-3.5 -translate-y-1/2 text-[#5B7699]" />
            <input
              v-model="ipInput"
              type="text"
              placeholder="输入任意公网 IPv4 / IPv6（例如 221.29.9.12）"
              class="tabular-nums h-9 w-full rounded-lg border border-[#00F0FF]/25 bg-[#071022]/90 pr-3 pl-8 text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
            />
          </div>

          <button
            type="submit"
            :disabled="loading || detectingLocal"
            class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/45 bg-[#00F0FF]/15 px-3.5 text-xs font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/25 disabled:opacity-50"
          >
            <RefreshCw v-if="loading" class="h-3.5 w-3.5 animate-spin" />
            <Search v-else class="h-3.5 w-3.5" />
            <span>{{ loading ? '体检中…' : '开始体检' }}</span>
          </button>

          <button
            type="button"
            :disabled="loading || detectingLocal"
            class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/40 bg-[#00FF9D]/12 px-3 text-xs font-medium text-[#00FF9D] transition hover:bg-[#00FF9D]/22 disabled:opacity-50"
            @click="detectBrowserEgressAndInspect"
          >
            <LocateFixed class="h-3.5 w-3.5" :class="{ 'animate-pulse': detectingLocal }" />
            <span>{{ detectingLocal ? '读取出口中…' : '测本机当前出口' }}</span>
          </button>

          <button
            v-if="report"
            type="button"
            :disabled="loading"
            title="跳过 6 小时缓存，实时重新拉取 7 家情报库"
            class="inline-flex h-9 cursor-pointer items-center gap-1 rounded-lg border border-[#00F0FF]/20 bg-[#071022]/90 px-2.5 text-xs text-[#8EA9C9] transition hover:border-[#00F0FF]/50 hover:text-[#00F0FF] disabled:opacity-50"
            @click="runInspect(true)"
          >
            <RefreshCw class="h-3.5 w-3.5" :class="{ 'animate-spin': loading }" />
            <span>重测</span>
          </button>
        </form>

        <p v-if="localMatchHint" class="mt-2 text-[11px] text-[#00F0FF]">
          {{ localMatchHint }}
        </p>
      </div>

      <!-- 主内容区 -->
      <div class="flex-1 overflow-y-auto px-5 py-4">
        <div
          v-if="errorMsg"
          class="rounded-lg border border-[#FF4D7D]/40 bg-[#FF4D7D]/12 px-3.5 py-2.5 text-xs text-[#FFD6E1]"
        >
          {{ errorMsg }}
        </div>

        <div
          v-else-if="loading && !report"
          class="flex flex-col items-center justify-center gap-2 py-12 text-xs text-[#8EA9C9]"
        >
          <RefreshCw class="h-5 w-5 animate-spin text-[#00F0FF]" />
          <span>正在并行查询 Scamalytics / ProxyCheck / IPQuery / IP-API / IPAPI.is / IP2Location / IPinfo 七大情报库…</span>
        </div>

        <div
          v-else-if="!report"
          class="py-10 text-center text-xs text-[#8EA9C9]"
        >
          请输入公网 IP，或点击上方「测本机当前出口」检查此刻浏览器实际走出去的代理 IP 质量。
        </div>

        <div v-else class="flex flex-col gap-4">
          <!-- 三联综合研判卡片 -->
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
            <!-- 1. 综合风控/欺诈评分 -->
            <div class="rounded-xl border border-[#00F0FF]/18 bg-[#040814]/75 p-3.5">
              <div class="flex items-center justify-between text-[11px] text-[#8EA9C9]">
                <span>综合风控 / 欺诈分</span>
                <span class="tabular-nums text-[#5B7699]">{{ report.sources_ok }}/{{ report.sources_total }} 源有效</span>
              </div>
              <div class="mt-2 flex items-baseline gap-2">
                <span class="tabular-nums text-2xl font-bold" :class="riskColorClass">
                  {{ hasRiskScore ? report.composite_risk_score : '—' }}
                </span>
                <span v-if="hasRiskScore" class="text-xs text-[#5B7699]">/ 100</span>
              </div>
              <div class="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-[#132342]">
                <div
                  class="h-full rounded-full transition-all"
                  :class="riskBarColorClass"
                  :style="{ width: hasRiskScore ? `${Math.max(4, Math.min(100, report.composite_risk_score))}%` : '0%' }"
                />
              </div>
              <div class="mt-2 flex flex-wrap items-center gap-1.5">
                <span
                  class="inline-flex items-center rounded border px-1.5 py-0.5 text-[10px] font-medium"
                  :class="riskBadgeClass"
                >
                  {{ report.risk_level_label }}
                </span>
                <span class="tabular-nums text-[10px] text-[#8EA9C9]">
                  {{ report.sources_ok > 0 ? `代理命中 ${report.proxy_hits}/${report.sources_ok}` : '暂无有效证据' }}
                </span>
              </div>
            </div>

            <!-- 2. 网络属性与运营商 -->
            <div class="rounded-xl border border-[#00F0FF]/18 bg-[#040814]/75 p-3.5">
              <div class="text-[11px] text-[#8EA9C9]">网络属性与运营商</div>
              <div class="mt-2">
                <span
                  class="inline-flex items-center rounded border px-2 py-0.5 text-xs font-semibold"
                  :class="networkBadgeClass"
                >
                  {{ report.network_type_label }}
                </span>
              </div>
              <div class="mt-2 truncate text-xs font-medium text-[#EAF6FF]" :title="report.isp || '—'">
                {{ report.isp || '—' }}
              </div>
              <div class="tabular-nums mt-0.5 truncate text-[11px] text-[#8EA9C9]" :title="report.asn || '—'">
                {{ report.asn || '—' }}
              </div>
              <div
                v-if="report.hostname"
                class="mt-0.5 truncate font-mono text-[10px] text-[#5B7699]"
                :title="report.hostname"
              >
                反向解析：{{ report.hostname }}
              </div>
            </div>

            <!-- 3. 多源共识地理归属 -->
            <div class="rounded-xl border border-[#00F0FF]/18 bg-[#040814]/75 p-3.5">
              <div class="flex items-center justify-between text-[11px] text-[#8EA9C9]">
                <span>多源共识归属地</span>
                <Globe2 class="h-3.5 w-3.5 text-[#00F0FF]" />
              </div>
              <div class="mt-2 flex items-center gap-2 text-sm font-semibold text-[#EAF6FF]">
                <CountryFlag v-if="report.consensus_country_code" :code="report.consensus_country_code" />
                <span class="truncate">
                  {{ localizePlace(report.consensus_country) || '未知' }}
                  <template v-if="report.consensus_country_code">({{ report.consensus_country_code }})</template>
                </span>
              </div>
              <div class="mt-1 truncate text-xs text-[#8EA9C9]">
                {{ consensusSubLocation }}
              </div>
              <div class="mt-2">
                <span
                  v-if="report.geo_consistent"
                  class="inline-flex items-center gap-1 text-[11px] text-[#00FF9D]"
                >
                  <CheckCircle2 class="h-3 w-3 shrink-0" />
                  <span>各情报库归属一致</span>
                </span>
                <span
                  v-else
                  class="inline-flex items-start gap-1 text-[11px] leading-snug text-[#FFB84D]"
                >
                  <AlertTriangle class="mt-0.5 h-3 w-3 shrink-0" />
                  <span>{{ localizedDivergenceNote || '各库定位存在差异' }}</span>
                </span>
              </div>
            </div>
          </div>

          <!-- 七源明细交叉对比表 -->
          <div class="overflow-hidden rounded-xl border border-[#00F0FF]/16 bg-[#040814]/75">
            <div class="flex flex-wrap items-center justify-between gap-2 border-b border-[#00F0FF]/12 px-4 py-2.5 text-xs">
              <div class="flex flex-wrap items-center gap-2">
                <span class="font-medium text-[#EAF6FF]">多源情报库交叉验证明细（目标 IP：{{ report.ip }}）</span>
                <span
                  class="rounded border px-1.5 py-0.5 text-[10px] font-medium"
                  :class="
                    apiKeySourcesUsedCount > 0
                      ? 'border-[#00FF9D]/35 bg-[#00FF9D]/12 text-[#00FF9D]'
                      : 'border-[#00F0FF]/20 bg-[#071124] text-[#8EA9C9]'
                  "
                >
                  {{ apiKeySourcesUsedCount > 0 ? `已启用 ${apiKeySourcesUsedCount} 源 API Key` : '当前全免 Key 模式' }}
                </span>
              </div>
              <span class="tabular-nums text-[11px] text-[#5B7699]">
                检测时间 {{ checkedTimeLabel }}{{ report.cached ? '（6小时缓存）' : '（实时）' }}
              </span>
            </div>

            <div class="overflow-x-auto">
              <table class="w-full border-collapse text-left text-xs">
                <thead>
                  <tr class="border-b border-[#00F0FF]/12 bg-[#071124] text-[11px] text-[#8EA9C9]">
                    <th class="px-3.5 py-2">情报源</th>
                    <th class="px-3 py-2">归属地（国家 / 城市）</th>
                    <th class="px-3 py-2">风控评分</th>
                    <th class="px-3 py-2">住宅 / 代理判定</th>
                    <th class="px-3 py-2">API Key 与剩余额度</th>
                    <th class="px-3.5 py-2 text-right">耗时</th>
                  </tr>
                </thead>
                <tbody class="divide-y divide-[#00F0FF]/10">
                  <tr v-for="src in report.sources" :key="src.source" class="hover:bg-[#00F0FF]/[0.03]">
                    <td class="px-3.5 py-2 text-[11px] font-medium text-[#EAF6FF]">
                      <div class="flex items-center gap-1.5">
                        <span
                          class="inline-block h-1.5 w-1.5 shrink-0 rounded-full"
                          :class="src.ok ? 'bg-[#00FF9D]' : 'bg-[#FF4D7D]'"
                        />
                        <span class="whitespace-nowrap">{{ sourceDisplayName(src.source) }}</span>
                      </div>
                    </td>
                    <td class="px-3 py-2 text-[#EAF6FF]">
                      {{ src.ok ? formatSourceGeo(src) : '—' }}
                    </td>
                    <td class="tabular-nums px-3 py-2 font-semibold whitespace-nowrap">
                      <span
                        v-if="typeof src.risk_score === 'number'"
                        :class="
                          src.risk_score >= 61
                            ? 'text-[#FF4D7D]'
                            : src.risk_score >= 26
                              ? 'text-[#FFB84D]'
                              : 'text-[#00FF9D]'
                        "
                      >
                        {{ src.risk_score }} / 100
                      </span>
                      <span v-else class="text-[11px] font-normal text-[#5B7699]">仅标定属性</span>
                    </td>
                    <td class="px-3 py-2 text-[11px]" :class="src.ok ? 'text-[#8EA9C9]' : 'text-[#FF85A5]'">
                      {{ formatSourceVerdict(src) }}
                    </td>
                    <td class="px-3 py-2 text-[11px]">
                      <template v-if="src.used_api_key">
                        <div class="flex flex-wrap items-center gap-1">
                          <span class="inline-flex items-center rounded border border-[#00FF9D]/40 bg-[#00FF9D]/12 px-1.5 py-0.5 text-[10px] font-medium text-[#00FF9D]">
                            API Key
                          </span>
                          <span v-if="src.key_label" class="font-mono text-[10px] text-[#EAF6FF]">
                            {{ src.key_label }}
                          </span>
                          <span
                            v-if="src.rotated_from_exhausted"
                            class="inline-flex items-center rounded border border-[#FFB84D]/40 bg-[#FFB84D]/12 px-1.5 py-0.5 text-[10px] font-medium text-[#FFB84D]"
                          >
                            已自动轮换
                          </span>
                        </div>
                        <div v-if="formatQuotaText(src)" class="tabular-nums mt-0.5 text-[10px] text-[#00F0FF]">
                          {{ formatQuotaText(src) }}
                        </div>
                      </template>
                      <template v-else>
                        <span class="inline-flex items-center rounded border border-[#00F0FF]/16 bg-[#071124] px-1.5 py-0.5 text-[10px] text-[#8EA9C9]">
                          {{ sourceSupportsKey(src.source) ? '免 Key 模式' : '免 Key 公开源' }}
                        </span>
                      </template>
                    </td>
                    <td class="tabular-nums px-3.5 py-2 text-right text-[11px] text-[#5B7699]">
                      {{ src.latency_ms > 0 ? `${src.latency_ms} ms` : '—' }}
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>
        </div>
      </div>

      <!-- 底部人工复核外链栏 -->
      <div
        v-if="report"
        class="flex flex-wrap items-center justify-between gap-2 border-t border-[#00F0FF]/14 bg-[#040814]/80 px-5 py-3 text-[11px] text-[#8EA9C9]"
      >
        <span class="inline-flex items-center gap-1.5">
          <ShieldAlert class="h-3.5 w-3.5 text-[#00F0FF]" />
          <span>如需对比人工验证码站点，可直达外链复核：</span>
        </span>
        <div class="flex items-center gap-2">
          <a
            :href="report.ping0_url"
            target="_blank"
            rel="noopener noreferrer"
            class="inline-flex h-7 items-center gap-1 rounded-md border border-[#00F0FF]/30 bg-[#00F0FF]/10 px-2.5 text-[11px] font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/20"
          >
            <span>ping0.cc 复核</span>
            <ExternalLink class="h-3 w-3" />
          </a>
          <a
            :href="report.scamalytics_url"
            target="_blank"
            rel="noopener noreferrer"
            class="inline-flex h-7 items-center gap-1 rounded-md border border-[#00F0FF]/30 bg-[#00F0FF]/10 px-2.5 text-[11px] font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/20"
          >
            <span>Scamalytics 复核</span>
            <ExternalLink class="h-3 w-3" />
          </a>
        </div>
      </div>
    </div>
  </div>
</template>
