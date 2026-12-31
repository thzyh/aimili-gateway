<script setup lang="ts">
import { computed, ref } from 'vue'
import {
  Activity,
  ArrowDownUp,
  ArrowLeftRight,
  Copy,
  Gauge,
  QrCode,
  RefreshCw,
  RotateCw,
  Shield,
  ShieldCheck,
  SlidersHorizontal,
  X,
} from 'lucide-vue-next'
import LatencySparkline from './LatencySparkline.vue'
import CountryFlag from './CountryFlag.vue'
import {
  countryLabel,
  formatBytes,
  formatDurationCN,
  formatKBps,
  formatLocationCN,
  formatMbps,
  formatMs,
  protocolLabel,
  slotDisplayLabel,
  type InboundPublic,
  type SlotSnapshot,
  type SpeedtestResult,
} from '../api/v2'

const props = defineProps<{
  slot: SlotSnapshot
  inbound?: InboundPublic
  history: number[]
  speedtest?: SpeedtestResult
  showSpeedtest?: boolean
  standbySpeedtest?: SpeedtestResult
  showStandbySpeedtest?: boolean
  standbyMode: 'shared' | 'dedicated'
  maxSessionAgeMin?: number
  maxIdleNoiseKBps?: number
  countryOptions: string[]
}>()

const emit = defineEmits<{
  swap: [slotId: string]
  openReplace: [slotId: string]
  openAssignStandby: [slotId: string]
  speedtest: [slotId: string]
  dismissSpeedtest: [slotId: string, rec: SpeedtestResult]
  speedtestStandby: [slotId: string]
  dismissStandbySpeedtest: [slotId: string, rec: SpeedtestResult]
  retryStandby: [slotId: string]
  check: [slotId: string]
  forceRefresh: [slotId: string]
  copyLink: [slotId: string]
  showQr: [slotId: string]
  inspectIp: [ip: string, label: string]
  changeProtocol: [slotId: string, protocol: 'vless_reality' | 'hysteria2']
  changeCountry: [slotId: string, country: string]
}>()

const busyProto = ref(false)
const slotTitle = computed(() => slotDisplayLabel(props.slot.slot_id))

const healthMeta = computed(() => {
  if (props.slot.health === 'healthy' && props.slot.active) {
    return { label: '运行正常', dot: 'status-pulse-emerald', text: 'text-[#00FF9D]' }
  }
  if (props.slot.health === 'degraded') {
    return { label: '质量波动', dot: 'bg-[#FFB84D]', text: 'text-[#FFB84D]' }
  }
  return { label: '等待拨号', dot: 'bg-[#FF4D7D]', text: 'text-[#FF4D7D]' }
})

const refreshCountdown = computed(() => {
  const age = props.slot.active?.age_seconds ?? 0
  if (!props.slot.active) return '—'
  const limitMin = props.maxSessionAgeMin && props.maxSessionAgeMin > 0 ? props.maxSessionAgeMin : 45
  const remain = Math.max(limitMin * 60 - age, 0)
  return formatDurationCN(remain)
})

const noiseBadge = computed(() => {
  const active = props.slot.active
  if (!active) return null
  const kbps = typeof active.noise_kbps === 'number' && Number.isFinite(active.noise_kbps) ? Math.max(0, active.noise_kbps) : 0
  const limit = props.maxIdleNoiseKBps && props.maxIdleNoiseKBps >= 5 ? props.maxIdleNoiseKBps : 35
  const warnThreshold = Math.max(10, Math.round(limit * 0.45))
  const wireRx = active.wire_rx_bytes ?? 0
  const appRx = props.slot.rx_bytes ?? 0
  const tip = `底层总入站 ${formatBytes(wireRx)} / 业务转发入站 ${formatBytes(appRx)} · 当前背景噪声 ${formatKBps(kbps)}（空载驱逐阈值 ${limit} kB/s，在用出口加倍保护至 ${limit * 2} kB/s）`
  if (kbps >= limit) {
    return { label: `高噪 ${formatKBps(kbps)}`, cls: 'border-[#FF4D7D]/45 bg-[#FF4D7D]/14 text-[#FF85A5]', tip }
  }
  if (kbps >= warnThreshold) {
    return { label: `背景 ${formatKBps(kbps)}`, cls: 'border-[#FFB84D]/35 bg-[#FFB84D]/12 text-[#FFB84D]', tip }
  }
  return { label: `低噪 ${formatKBps(kbps)}`, cls: 'border-[#00FF9D]/30 bg-[#00FF9D]/10 text-[#00FF9D]', tip }
})

const mergedCountryOptions = computed(() => {
  const set = new Set<string>(['JP', 'KR', 'US', 'SG', 'HK', 'TW', 'VN', 'TH', 'GB', 'DE'])
  for (const c of props.countryOptions) {
    if (c) set.add(c.toUpperCase())
  }
  if (props.slot.desired_country) set.add(props.slot.desired_country.toUpperCase())
  return Array.from(set).sort()
})

function onProtoChange(evt: Event) {
  const val = (evt.target as HTMLSelectElement).value as 'vless_reality' | 'hysteria2'
  busyProto.value = true
  emit('changeProtocol', props.slot.slot_id, val)
  setTimeout(() => {
    busyProto.value = false
  }, 600)
}

function onCountryChange(evt: Event) {
  const val = (evt.target as HTMLSelectElement).value
  emit('changeCountry', props.slot.slot_id, val)
}
</script>

<template>
  <!-- h-full flex-col 保证同排两张出口卡片上下高度严格对齐 -->
  <article class="hud-card hud-card-interactive flex h-full flex-col justify-between p-3.5">
    <div>
      <!-- 顶部：出口编号（无#）、状态、协议与右侧延迟 + 单条复制/扫码快捷按钮 -->
      <div class="flex items-start justify-between gap-2">
        <div class="min-w-0 flex-1">
          <div class="flex flex-wrap items-center gap-2">
            <span class="h-2 w-2 shrink-0 rounded-full" :class="healthMeta.dot" />
            <h3 class="text-sm font-semibold text-[#EAF6FF]">{{ slotTitle }}</h3>
            <span class="inline-flex h-5 items-center rounded-md border border-[#00F0FF]/25 bg-[#00F0FF]/10 px-1.5 text-[11px] font-medium text-[#00F0FF]">
              {{ slot.active ? protocolLabel(slot.active.protocol) : '待分配' }}
            </span>
          </div>
          <div
            v-if="slot.active"
            class="tabular-nums mt-1 flex flex-wrap items-center gap-x-1.5 text-[10px] text-[#5B7699]"
            :title="`当前第 ${slot.active.generation} 代隧道，活跃连接 ${slot.active.active_conns} 条`"
          >
            <span>第 {{ slot.active.generation }} 代 · {{ slot.active.active_conns }} 连接</span>
            <span
              v-if="slot.active.official_sessions && slot.active.official_sessions > 0"
              :title="`VPN Gate 官方该节点当前总在线人数：${slot.active.official_sessions} 人（约每 5 分钟同步）`"
              :class="slot.active.official_sessions >= 100 ? 'text-[#FF85A5]' : 'text-[#8EA9C9]'"
            >
              · {{ slot.active.official_sessions }}人在线
            </span>
          </div>
        </div>

        <div class="flex shrink-0 flex-col items-end">
          <div
            class="tabular-nums text-xl font-bold leading-none"
            :class="slot.health === 'healthy' ? 'text-[#00FF9D]' : 'text-[#FFB84D]'"
          >
            {{ formatMs(slot.active?.ttfb_ms) }}
          </div>
          <div class="mt-1 flex items-center gap-1.5">
            <span class="text-[11px]" :class="healthMeta.text">{{ healthMeta.label }}</span>
            <button
              type="button"
              title="复制单条出口节点链接"
              aria-label="复制单条出口节点链接"
              class="inline-flex h-5 w-5 cursor-pointer items-center justify-center rounded border border-[#00F0FF]/20 bg-[#040814]/80 text-[#8EA9C9] transition hover:border-[#00F0FF]/60 hover:text-[#00F0FF]"
              @click="emit('copyLink', slot.slot_id)"
            >
              <Copy class="h-3 w-3" />
            </button>
            <button
              type="button"
              title="查看单条出口二维码"
              aria-label="查看单条出口二维码"
              class="inline-flex h-5 w-5 cursor-pointer items-center justify-center rounded border border-[#00F0FF]/20 bg-[#040814]/80 text-[#8EA9C9] transition hover:border-[#00F0FF]/60 hover:text-[#00F0FF]"
              @click="emit('showQr', slot.slot_id)"
            >
              <QrCode class="h-3 w-3" />
            </button>
          </div>
        </div>
      </div>

      <!-- 独立通栏国旗 + 国家 + 出口 IP（入口与出口分离的多线/NAT 节点附带入口标示） -->
      <div class="mt-2 flex items-center justify-between gap-2 text-xs text-[#8EA9C9]">
        <div class="flex min-w-0 items-center gap-1.5">
          <template v-if="slot.active">
            <CountryFlag :code="slot.active.country" />
            <span class="shrink-0 font-medium text-[#EAF6FF]">{{ countryLabel(slot.active.country) }}</span>
            <span
              v-if="formatLocationCN(slot.active.region, slot.active.city)"
              class="max-w-[104px] truncate text-[11px] text-[#8EA9C9]"
              :title="formatLocationCN(slot.active.region, slot.active.city)"
            >
              {{ formatLocationCN(slot.active.region, slot.active.city) }}
            </span>
            <span class="text-[#5B7699]">·</span>
            <span class="tabular-nums truncate text-[#EAF6FF]">{{ slot.active.exit_ip || slot.active.ip }}</span>
            <span
              v-if="slot.active.exit_ip && slot.active.ip && slot.active.exit_ip !== slot.active.ip"
              :title="`该节点为多线 / NAT 线路：拨号入口 IP ${slot.active.ip} → 实际公网出口 IP ${slot.active.exit_ip}`"
              class="tabular-nums hidden shrink-0 rounded border border-[#00F0FF]/20 bg-[#040814]/80 px-1 py-0.5 text-[10px] text-[#5B7699] 2xl:inline"
            >
              入口 {{ slot.active.ip }}
            </span>
          </template>
          <template v-else>
            <span>尚未绑定活跃出口隧道</span>
          </template>
        </div>
        <button
          v-if="slot.active && (slot.active.exit_ip || slot.active.ip)"
          type="button"
          title="多源交叉体检该出口 IP 的归属地、住宅属性与风控评分"
          class="inline-flex h-5 shrink-0 cursor-pointer items-center gap-1 rounded border border-[#00F0FF]/25 bg-[#040814]/80 px-1.5 text-[10px] font-medium text-[#00F0FF] transition hover:border-[#00F0FF]/60 hover:bg-[#00F0FF]/12"
          @click="emit('inspectIp', slot.active.exit_ip || slot.active.ip, slotDisplayLabel(slot.slot_id))"
        >
          <ShieldCheck class="h-2.5 w-2.5" />
          <span>体检</span>
        </button>
      </div>

      <!-- 中部：实时延迟波形面积图 -->
      <div class="my-2 rounded-lg border border-[#00F0FF]/10 bg-[#040814]/50 px-2 pt-1.5">
        <LatencySparkline :points="history" :healthy="slot.health === 'healthy'" :height="26" />
      </div>

      <!-- 入站协议切换 + 国家锁定（统一 h-7 且严格单行防换行） -->
      <div class="mb-2 flex items-center justify-between gap-2 text-[11px] text-[#8EA9C9]">
        <div class="flex min-w-0 items-center gap-1.5">
          <Shield class="h-3.5 w-3.5 shrink-0 text-[#00F0FF]" />
          <select
            :value="inbound?.protocol === 'hysteria2' ? 'hysteria2' : 'vless_reality'"
            :disabled="busyProto"
            aria-label="切换公网入站协议"
            class="h-7 min-w-0 cursor-pointer rounded-md border border-[#00F0FF]/28 bg-[#040814]/90 px-1.5 text-[11px] font-medium text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            @change="onProtoChange"
          >
            <option value="vless_reality">VLESS REALITY</option>
            <option value="hysteria2">Hysteria2</option>
          </select>
          <span class="tabular-nums shrink-0 text-[#00F0FF]">:{{ inbound?.public_port ?? '—' }}</span>
        </div>

        <select
          :value="slot.desired_country || ''"
          aria-label="设置出口偏好国家"
          title="设置自动刷新与故障切换时的优先锁定国家"
          class="h-7 max-w-[116px] shrink-0 cursor-pointer truncate rounded-md border border-[#00F0FF]/22 bg-[#040814]/90 px-1.5 text-[11px] text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
          @change="onCountryChange"
        >
          <option value="">不限国家</option>
          <option v-for="code in mergedCountryOptions" :key="code" :value="code">
            {{ countryLabel(code) }}
          </option>
        </select>
      </div>

      <!-- 实时流量统计 + 空载噪声徽标 + 防老化倒计时 -->
      <div class="mb-2 flex flex-wrap items-center justify-between gap-1.5 text-[11px] text-[#8EA9C9]">
        <div class="flex flex-wrap items-center gap-1.5">
          <div class="inline-flex items-center gap-1">
            <ArrowDownUp class="h-3 w-3 text-[#00F0FF]" />
            <span class="tabular-nums">↑ {{ formatBytes(slot.tx_bytes) }}</span>
            <span class="text-[#5B7699]">/</span>
            <span class="tabular-nums">↓ {{ formatBytes(slot.rx_bytes) }}</span>
          </div>
          <span
            v-if="noiseBadge"
            :title="noiseBadge.tip"
            class="tabular-nums inline-flex h-4.5 items-center rounded border px-1.5 text-[10px] font-medium leading-none"
            :class="noiseBadge.cls"
          >
            {{ noiseBadge.label }}
          </span>
        </div>
        <div class="flex items-center gap-1">
          <span class="tabular-nums">防老化 {{ refreshCountdown }}</span>
          <button
            type="button"
            title="立即执行先建后拆防老化刷新"
            aria-label="立即执行防老化刷新"
            class="inline-flex h-5 w-5 cursor-pointer items-center justify-center rounded text-[#8EA9C9] transition hover:bg-[#00F0FF]/12 hover:text-[#00F0FF]"
            @click="emit('forceRefresh', slot.slot_id)"
          >
            <RotateCw class="h-3 w-3" />
          </button>
        </div>
      </div>

      <!-- 测速结果内联条（自动识别本机代理并综合显示实得/出口段速率） -->
      <div
        v-if="speedtest && showSpeedtest"
        class="mb-3 flex flex-col gap-1 rounded-lg border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-2.5 py-1.5 text-[11px] text-[#00FF9D]"
      >
        <div class="flex items-center justify-between gap-2">
          <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5">
            <template v-if="speedtest.client_down_mbps && speedtest.client_down_mbps > 0">
              <span class="rounded bg-[#00FF9D]/22 px-1.5 py-0.5 text-[10px] font-semibold">
                本机实得
              </span>
              <span class="tabular-nums font-semibold">↓ {{ formatMbps(speedtest.client_down_mbps) }}</span>
              <span class="tabular-nums font-medium text-[#00F0FF]">
                ↑ {{ speedtest.client_up_mbps ? formatMbps(speedtest.client_up_mbps) : '—' }}
              </span>
              <span class="tabular-nums text-[10px] text-[#C9FFE8]/80">
                (出口段 ↓ {{ formatMbps(speedtest.download_mbps) }})
              </span>
            </template>
            <template v-else>
              <span class="rounded bg-[#00FF9D]/20 px-1.5 py-0.5 text-[10px] font-semibold">
                {{ speedtest.diagnosis || '测速' }}
              </span>
              <span class="tabular-nums font-semibold">↓ {{ formatMbps(speedtest.download_mbps) }}</span>
              <span class="tabular-nums font-medium text-[#00F0FF]">
                ↑ {{ speedtest.upload_mbps ? formatMbps(speedtest.upload_mbps) : '—' }}
              </span>
              <span v-if="speedtest.ttfb_ms" class="tabular-nums text-[#C9FFE8]/85">
                首包 {{ speedtest.ttfb_ms }} ms
              </span>
            </template>
          </div>
          <button
            type="button"
            title="关闭测速结果（刷新后不再显示）"
            aria-label="关闭测速结果"
            class="inline-flex h-5 w-5 shrink-0 cursor-pointer items-center justify-center rounded hover:bg-[#00FF9D]/20"
            @click="emit('dismissSpeedtest', slot.slot_id, speedtest)"
          >
            <X class="h-3.5 w-3.5" />
          </button>
        </div>
        <div v-if="speedtest.bottleneck_hint" class="text-[10px] text-[#C9FFE8]/80">
          {{ speedtest.bottleneck_hint }}
        </div>
      </div>

      <!-- 专属热备模式下的内联热备控制条 -->
      <div
        v-if="standbyMode === 'dedicated'"
        class="mb-3 flex flex-col gap-1.5 rounded-lg border border-[#00F0FF]/18 bg-[#040814]/65 px-2.5 py-2 text-[11px]"
      >
        <div class="flex items-center justify-between gap-2">
          <div class="flex min-w-0 items-center gap-1.5">
            <span class="shrink-0 text-[#8EA9C9]">专属热备</span>
            <template v-if="slot.dedicated_standby">
              <CountryFlag :code="slot.dedicated_standby.country" />
              <span class="truncate text-[#00F0FF]">{{ countryLabel(slot.dedicated_standby.country) }}</span>
              <span class="tabular-nums shrink-0 text-[#EAF6FF]">{{ formatMs(slot.dedicated_standby.ttfb_ms) }}</span>
              <span
                v-if="slot.dedicated_standby.official_sessions && slot.dedicated_standby.official_sessions > 0"
                class="tabular-nums shrink-0 text-[10px]"
                :class="slot.dedicated_standby.official_sessions >= 100 ? 'text-[#FF85A5]' : 'text-[#8EA9C9]'"
              >
                {{ slot.dedicated_standby.official_sessions }}人
              </span>
            </template>
            <span v-else class="text-[#5B7699]">后台补位中…</span>
          </div>

          <div class="flex shrink-0 items-center gap-1">
            <button
              type="button"
              title="手动指定专属热备节点"
              class="inline-flex h-6 cursor-pointer items-center gap-1 rounded border border-[#00F0FF]/25 bg-[#040814] px-1.5 text-[10px] text-[#8EA9C9] transition hover:border-[#00F0FF] hover:text-[#00F0FF]"
              @click="emit('openAssignStandby', slot.slot_id)"
            >
              <SlidersHorizontal class="h-2.5 w-2.5" />
              指定
            </button>
            <button
              v-if="slot.dedicated_standby"
              type="button"
              title="对专属热备单独测速"
              class="inline-flex h-6 cursor-pointer items-center gap-1 rounded border border-[#00FF9D]/25 bg-[#040814] px-1.5 text-[10px] text-[#00FF9D] transition hover:bg-[#00FF9D]/15"
              @click="emit('speedtestStandby', slot.slot_id)"
            >
              测速
            </button>
            <button
              type="button"
              title="重新补位专属热备"
              class="inline-flex h-6 cursor-pointer items-center rounded border border-[#00F0FF]/20 bg-[#040814] px-1.5 text-[10px] text-[#8EA9C9] transition hover:text-[#EAF6FF]"
              @click="emit('retryStandby', slot.slot_id)"
            >
              重试
            </button>
          </div>
        </div>

        <div
          v-if="standbySpeedtest && showStandbySpeedtest"
          class="flex items-center justify-between gap-2 rounded border border-[#00F0FF]/25 bg-[#00F0FF]/10 px-2 py-1 text-[10px] text-[#00F0FF]"
        >
          <span class="tabular-nums">
            热备测速：↓ {{ formatMbps(standbySpeedtest.download_mbps) }} · ↑ {{ standbySpeedtest.upload_mbps ? formatMbps(standbySpeedtest.upload_mbps) : '—' }} · {{ standbySpeedtest.ttfb_ms ?? '—' }} ms（{{ standbySpeedtest.diagnosis || '可用' }}）
          </span>
          <button
            type="button"
            aria-label="关闭热备测速结果"
            class="inline-flex h-4 w-4 shrink-0 cursor-pointer items-center justify-center rounded hover:bg-[#00F0FF]/20"
            @click="emit('dismissStandbySpeedtest', slot.slot_id, standbySpeedtest)"
          >
            <X class="h-3 w-3" />
          </button>
        </div>
      </div>
    </div>

    <!-- 底部：四项核心快捷操作（统一 h-8，紧凑防截断，始终沉底对齐） -->
    <div class="mt-auto grid grid-cols-4 gap-1.5 pt-1">
      <button
        type="button"
        class="inline-flex h-8 cursor-pointer items-center justify-center gap-1 whitespace-nowrap rounded-lg border border-[#00F0FF]/25 bg-[#040814]/75 px-1 text-[11px] font-medium text-[#EAF6FF] transition hover:border-[#00F0FF]/60 hover:text-[#00F0FF]"
        @click="emit('swap', slot.slot_id)"
      >
        <ArrowLeftRight class="h-3 w-3 shrink-0" />
        <span>互换</span>
      </button>
      <button
        type="button"
        class="inline-flex h-8 cursor-pointer items-center justify-center gap-1 whitespace-nowrap rounded-lg border border-[#00F0FF]/25 bg-[#040814]/75 px-1 text-[11px] font-medium text-[#EAF6FF] transition hover:border-[#00F0FF]/60 hover:text-[#00F0FF]"
        @click="emit('openReplace', slot.slot_id)"
      >
        <RefreshCw class="h-3 w-3 shrink-0" />
        <span>换节点</span>
      </button>
      <button
        type="button"
        title="1 秒快速验证真实连通性（不换节点）"
        class="inline-flex h-8 cursor-pointer items-center justify-center gap-1 whitespace-nowrap rounded-lg border border-[#00F0FF]/25 bg-[#040814]/75 px-1 text-[11px] font-medium text-[#EAF6FF] transition hover:border-[#00F0FF]/60 hover:text-[#00F0FF]"
        @click="emit('check', slot.slot_id)"
      >
        <Activity class="h-3 w-3 shrink-0" />
        <span>检测</span>
      </button>
      <button
        type="button"
        class="inline-flex h-8 cursor-pointer items-center justify-center gap-1 whitespace-nowrap rounded-lg border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-1 text-[11px] font-medium text-[#00FF9D] transition hover:bg-[#00FF9D]/20"
        @click="emit('speedtest', slot.slot_id)"
      >
        <Gauge class="h-3 w-3 shrink-0" />
        <span>测速</span>
      </button>
    </div>
  </article>
</template>
