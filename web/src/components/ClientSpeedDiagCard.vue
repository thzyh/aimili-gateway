<script setup lang="ts">
import { computed, ref } from 'vue'
import { Gauge, Globe, Laptop, X } from 'lucide-vue-next'
import CountryFlag from './CountryFlag.vue'
import { countryLabel, formatMbps, type SpeedtestResult } from '../api/v2'

const props = defineProps<{
  slotSpeedtests: Record<string, SpeedtestResult>
}>()

const emit = defineEmits<{
  notice: [kind: 'info' | 'success' | 'error', text: string]
}>()

interface VpsLinkResult {
  rttMs: number
  jitterMs: number
  downMbps: number
  upMbps: number
  clientIp: string
}

interface ProxyRealResult {
  downMbps: number
  upMbps: number
  ttfbMs: number
  exitIp: string
  country: string
  colo: string
}

const testingVps = ref(false)
const testingProxy = ref(false)
const vpsRes = ref<VpsLinkResult | null>(null)
const proxyRes = ref<ProxyRealResult | null>(null)

const bestEgressDownMbps = computed(() => {
  const vals = Object.values(props.slotSpeedtests ?? {})
    .map((r) => r?.download_mbps ?? 0)
    .filter((v) => Number.isFinite(v) && v > 0)
  if (vals.length === 0) return 0
  return Math.max(...vals)
})

const bottleneckAdvice = computed(() => {
  if (!vpsRes.value) return null
  const seg1 = vpsRes.value.downMbps
  const seg2 = bestEgressDownMbps.value
  const est = seg2 > 0 ? Math.min(seg1, seg2) : seg1

  if (seg1 < 5 && (seg2 === 0 || seg1 < seg2 * 0.6)) {
    return {
      tone: 'amber',
      estMbps: est,
      title: '瓶颈在「本机 → VPS 跨境段」',
      detail: '建议将常用出口切为 Hysteria2（UDP 抗丢包），或在系统设置中启用 Cloudflare 优选 IP 加速。',
    }
  }
  if (seg2 > 0 && seg2 < seg1 * 0.6 && seg2 < 8) {
    return {
      tone: 'cyan',
      estMbps: est,
      title: '瓶颈在「VPS → 住宅出口段」',
      detail: '本机到 VPS 链路充裕，可在出口卡片点击「换节点」挑选测速更快的住宅节点。',
    }
  }
  return {
    tone: 'emerald',
    estMbps: est,
    title: '双段链路均衡良好',
    detail: seg2 > 0
      ? `端到端预估上限约 ${est.toFixed(1)} Mbps（木桶取两段较小值）。`
      : '可再点任意出口的「测速」以比对后端住宅出口速度。',
  }
})

async function testClientToVps() {
  if (testingVps.value) return
  testingVps.value = true
  try {
    // 1. 4x Ping to measure warm RTT & jitter
    const rtts: number[] = []
    let clientIp = ''
    for (let i = 0; i < 4; i++) {
      const t0 = performance.now()
      const r = await fetch(`/api/v2/nettest/ping?t=${Date.now()}-${i}`, {
        credentials: 'same-origin',
        cache: 'no-store',
      })
      const dt = performance.now() - t0
      if (!r.ok) throw new Error(`Ping 失败（HTTP ${r.status}）`)
      const body = (await r.json()) as { client_ip?: string }
      if (body.client_ip) clientIp = body.client_ip
      if (i > 0) rtts.push(dt) // skip cold connection warm-up
    }
    const avgRtt = rtts.length ? rtts.reduce((a, b) => a + b, 0) / rtts.length : 0
    const jitter = rtts.length > 1 ? Math.max(...rtts) - Math.min(...rtts) : 0

    // 2. 3 MiB streaming download from VPS
    const downBytes = 3 * 1024 * 1024
    const dStart = performance.now()
    const dResp = await fetch(`/api/v2/nettest/down?bytes=${downBytes}&t=${Date.now()}`, {
      credentials: 'same-origin',
      cache: 'no-store',
    })
    if (!dResp.ok) throw new Error(`下载测速失败（HTTP ${dResp.status}）`)
    const buf = await dResp.arrayBuffer()
    const dSec = Math.max((performance.now() - dStart) / 1000, 0.01)
    const downMbps = (buf.byteLength * 8) / (dSec * 1_000_000)

    // 3. 1 MiB upload to VPS
    const upPayload = new Uint8Array(1024 * 1024)
    for (let i = 0; i < upPayload.length; i += 257) {
      upPayload[i] = (i * 31) & 0xff
    }
    const uStart = performance.now()
    const uResp = await fetch(`/api/v2/nettest/up?t=${Date.now()}`, {
      method: 'POST',
      credentials: 'same-origin',
      cache: 'no-store',
      body: upPayload,
    })
    if (!uResp.ok) throw new Error(`上传测速失败（HTTP ${uResp.status}）`)
    await uResp.json().catch(() => null)
    const uSec = Math.max((performance.now() - uStart) / 1000, 0.01)
    const upMbps = (upPayload.byteLength * 8) / (uSec * 1_000_000)

    vpsRes.value = {
      rttMs: Math.round(avgRtt),
      jitterMs: Math.round(jitter),
      downMbps,
      upMbps,
      clientIp,
    }
    emit(
      'notice',
      'success',
      `本机 ↔ VPS 实测：下载 ${downMbps.toFixed(2)} Mbps · 上传 ${upMbps.toFixed(2)} Mbps · RTT ${Math.round(avgRtt)} ms`,
    )
  } catch (err) {
    emit('notice', 'error', err instanceof Error ? err.message : '本机链路测速失败')
  } finally {
    testingVps.value = false
  }
}

async function testCurrentBrowserProxy() {
  if (testingProxy.value) return
  testingProxy.value = true
  try {
    const t0 = performance.now()
    const resp = await fetch(`https://speed.cloudflare.com/__down?bytes=2500000&r=${Date.now()}`, {
      mode: 'cors',
      cache: 'no-store',
    })
    const ttfbMs = Math.round(performance.now() - t0)
    if (!resp.ok) throw new Error(`Cloudflare 测速返回 HTTP ${resp.status}`)
    const exitIp = resp.headers.get('cf-meta-ip') || '未知'
    const country = resp.headers.get('cf-meta-country') || ''
    const colo = resp.headers.get('cf-meta-colo') || ''
    const data = await resp.arrayBuffer()
    const sec = Math.max((performance.now() - t0) / 1000, 0.01)
    const downMbps = (data.byteLength * 8) / (sec * 1_000_000)

    let upMbps = 0
    try {
      const upBuf = new Uint8Array(512 * 1024)
      const u0 = performance.now()
      const upResp = await fetch(`https://speed.cloudflare.com/__up?r=${Date.now()}`, {
        method: 'POST',
        mode: 'cors',
        cache: 'no-store',
        body: upBuf,
      })
      if (upResp.ok) {
        await upResp.text().catch(() => '')
        const uSec = Math.max((performance.now() - u0) / 1000, 0.01)
        upMbps = (upBuf.byteLength * 8) / (uSec * 1_000_000)
      }
    } catch {
      // Upload degradation ignored
    }

    proxyRes.value = { downMbps, upMbps, ttfbMs, exitIp, country, colo }
    emit(
      'notice',
      'success',
      `当前浏览器实得速度：下载 ${downMbps.toFixed(2)} Mbps · 上传 ${upMbps > 0 ? upMbps.toFixed(2) + ' Mbps' : '—'}（落地 ${exitIp}）`,
    )
  } catch (err) {
    emit(
      'notice',
      'error',
      err instanceof Error ? `浏览器直测失败：${err.message}` : '浏览器直测失败，请确认当前网络可访问 Cloudflare',
    )
  } finally {
    testingProxy.value = false
  }
}
</script>

<template>
  <section class="hud-card px-4 py-3.5">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex flex-wrap items-center gap-2">
        <Laptop class="h-4 w-4 text-[#00F0FF]" />
        <h2 class="text-sm font-semibold text-[#EAF6FF]">本机真实链路与瓶颈诊断</h2>
        <span class="text-xs text-[#8EA9C9]">
          在任意电脑打开本页即可实测「本机↔VPS」与「当前代理落地」真实速率
        </span>
      </div>

      <div class="flex flex-wrap items-center gap-2">
        <button
          type="button"
          :disabled="testingVps"
          class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/40 bg-[#00F0FF]/12 px-3 text-xs font-medium leading-none text-[#00F0FF] transition hover:bg-[#00F0FF]/24 disabled:opacity-50"
          @click="testClientToVps"
        >
          <Gauge class="h-3.5 w-3.5" />
          <span>{{ testingVps ? '测速中…' : '测本机 ↔ VPS 链路' }}</span>
        </button>

        <button
          type="button"
          :disabled="testingProxy"
          class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/38 bg-[#00FF9D]/12 px-3 text-xs font-medium leading-none text-[#00FF9D] transition hover:bg-[#00FF9D]/22 disabled:opacity-50"
          @click="testCurrentBrowserProxy"
        >
          <Globe class="h-3.5 w-3.5" />
          <span>{{ testingProxy ? '测速中…' : '测当前代理实得速度' }}</span>
        </button>
      </div>
    </div>

    <!-- 实测结果展示区（均支持手动点 × 关闭） -->
    <div v-if="vpsRes || proxyRes" class="mt-3 grid grid-cols-1 gap-3 lg:grid-cols-2">
      <!-- 段 1：本机 ↔ VPS + 自动瓶颈定位 -->
      <div v-if="vpsRes" class="rounded-xl border border-[#00F0FF]/22 bg-[#040814]/65 p-3 text-xs">
        <div class="flex items-center justify-between gap-2">
          <span class="font-semibold text-[#EAF6FF]">段 1 · 本机 ↔ VPS 直连实测</span>
          <button
            type="button"
            aria-label="关闭本机链路测速结果"
            class="inline-flex h-5 w-5 cursor-pointer items-center justify-center rounded text-[#8EA9C9] hover:bg-white/10 hover:text-[#EAF6FF]"
            @click="vpsRes = null"
          >
            <X class="h-3.5 w-3.5" />
          </button>
        </div>

        <div class="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs">
          <span class="tabular-nums font-semibold text-[#00FF9D]">↓ {{ formatMbps(vpsRes.downMbps) }}</span>
          <span class="tabular-nums font-semibold text-[#00F0FF]">↑ {{ formatMbps(vpsRes.upMbps) }}</span>
          <span class="tabular-nums text-[#EAF6FF]">RTT {{ vpsRes.rttMs }} ms</span>
          <span class="tabular-nums text-[#8EA9C9]">抖动 {{ vpsRes.jitterMs }} ms</span>
          <span v-if="vpsRes.clientIp" class="tabular-nums text-[11px] text-[#5B7699]">来源 {{ vpsRes.clientIp }}</span>
        </div>

        <div
          v-if="bottleneckAdvice"
          class="mt-2 rounded-lg border px-2.5 py-1.5 text-[11px]"
          :class="
            bottleneckAdvice.tone === 'amber'
              ? 'border-[#FFB84D]/35 bg-[#FFB84D]/10 text-[#FFB84D]'
              : bottleneckAdvice.tone === 'cyan'
                ? 'border-[#00F0FF]/35 bg-[#00F0FF]/10 text-[#00F0FF]'
                : 'border-[#00FF9D]/35 bg-[#00FF9D]/10 text-[#00FF9D]'
          "
        >
          <strong>{{ bottleneckAdvice.title }}</strong>：{{ bottleneckAdvice.detail }}
        </div>
      </div>

      <!-- 当前浏览器真实代理落地速度 -->
      <div v-if="proxyRes" class="rounded-xl border border-[#00FF9D]/25 bg-[#040814]/65 p-3 text-xs">
        <div class="flex items-center justify-between gap-2">
          <span class="font-semibold text-[#EAF6FF]">当前浏览器实际落地测速（含所连节点）</span>
          <button
            type="button"
            aria-label="关闭代理实得测速结果"
            class="inline-flex h-5 w-5 cursor-pointer items-center justify-center rounded text-[#8EA9C9] hover:bg-white/10 hover:text-[#EAF6FF]"
            @click="proxyRes = null"
          >
            <X class="h-3.5 w-3.5" />
          </button>
        </div>

        <div class="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1">
          <span class="tabular-nums font-semibold text-[#00FF9D]">↓ {{ formatMbps(proxyRes.downMbps) }}</span>
          <span class="tabular-nums font-semibold text-[#00F0FF]">
            ↑ {{ proxyRes.upMbps > 0 ? formatMbps(proxyRes.upMbps) : '—' }}
          </span>
          <span class="tabular-nums text-[#EAF6FF]">首包 {{ proxyRes.ttfbMs }} ms</span>
        </div>

        <div class="mt-2 flex flex-wrap items-center gap-2 text-[11px] text-[#8EA9C9]">
          <CountryFlag v-if="proxyRes.country" :code="proxyRes.country" />
          <span>当前落地：{{ proxyRes.country ? countryLabel(proxyRes.country) : '未知' }}</span>
          <span class="tabular-nums text-[#EAF6FF]">{{ proxyRes.exitIp }}</span>
          <span v-if="proxyRes.colo" class="rounded border border-[#00F0FF]/25 bg-[#00F0FF]/10 px-1.5 py-0.5 text-[10px] text-[#00F0FF]">
            边缘 {{ proxyRes.colo }}
          </span>
        </div>
      </div>
    </div>
  </section>
</template>
