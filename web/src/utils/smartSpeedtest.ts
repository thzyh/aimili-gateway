import { slotDisplayLabel, type SlotSnapshot, type SpeedtestResult } from '../api/v2'

export type ClientProxyMode = 'gateway_rule' | 'gateway_global' | 'direct' | 'other_proxy'

export interface ClientLinkSnapshot {
  mode: ClientProxyMode
  matchedSlotId: string
  vpsSeenIp: string
  cfSeenIp: string
  cfCountry: string
  cfColo: string
  vpsRttMs: number
  vpsDownMbps: number
  vpsUpMbps: number
  measuredAt: number
}

const CACHE_TTL_MS = 120_000
let cachedSnapshot: ClientLinkSnapshot | null = null

async function fetchWithTimeout(input: string, init: RequestInit, timeoutMs: number): Promise<Response> {
  const ctrl = new AbortController()
  const timer = setTimeout(() => ctrl.abort(), timeoutMs)
  try {
    return await fetch(input, { ...init, signal: ctrl.signal })
  } finally {
    clearTimeout(timer)
  }
}

/**
 * Dual-probe automatic client proxy detector:
 * - Probe A: gateway /api/v2/nettest/ping -> vpsSeenIp & warm RTT
 * - Probe B: Cloudflare speed endpoint    -> cfSeenIp, cfCountry, cfColo
 * Matches cfSeenIp against active gateway exit IPs to classify:
 *   gateway_rule | gateway_global | direct | other_proxy
 * Automatically skips distorted VPS loopback measurements in global proxy mode.
 */
export async function detectAndMeasureClientLink(
  slots: SlotSnapshot[],
  forceRefresh = false,
): Promise<ClientLinkSnapshot | null> {
  if (!forceRefresh && cachedSnapshot && Date.now() - cachedSnapshot.measuredAt < CACHE_TTL_MS) {
    return cachedSnapshot
  }

  try {
    // 1. Probe A: 3x Ping to VPS (skip first cold connection for warm RTT)
    let vpsSeenIp = ''
    const rtts: number[] = []
    for (let i = 0; i < 3; i++) {
      const t0 = performance.now()
      const r = await fetchWithTimeout(
        `/api/v2/nettest/ping?t=${Date.now()}-${i}`,
        { credentials: 'same-origin', cache: 'no-store' },
        4000,
      )
      const dt = performance.now() - t0
      if (!r.ok) return null
      const body = (await r.json()) as { client_ip?: string }
      if (body.client_ip) vpsSeenIp = body.client_ip.trim()
      if (i > 0) rtts.push(dt)
    }
    const vpsRttMs = rtts.length ? Math.round(rtts.reduce((a, b) => a + b, 0) / rtts.length) : 0

    // 2. Probe B: 1-byte Cloudflare metadata check to discover real overseas egress IP
    let cfSeenIp = ''
    let cfCountry = ''
    let cfColo = ''
    try {
      const cfResp = await fetchWithTimeout(
        `https://speed.cloudflare.com/__down?bytes=1&r=${Date.now()}`,
        { mode: 'cors', cache: 'no-store' },
        3500,
      )
      if (cfResp.ok) {
        cfSeenIp = (cfResp.headers.get('cf-meta-ip') || '').trim()
        cfCountry = (cfResp.headers.get('cf-meta-country') || '').trim().toUpperCase()
        cfColo = (cfResp.headers.get('cf-meta-colo') || '').trim().toUpperCase()
        await cfResp.arrayBuffer().catch(() => null)
      }
    } catch {
      // Direct CN network where CF speed endpoint may be unreachable -> handled as direct mode
    }

    // 3. Match cfSeenIp against active gateway exit slots
    let matchedSlotId = ''
    if (cfSeenIp) {
      for (const sl of slots) {
        const exitIp = (sl.active?.exit_ip || '').trim()
        const nodeIp = (sl.active?.ip || '').trim()
        if ((exitIp && exitIp === cfSeenIp) || (nodeIp && nodeIp === cfSeenIp)) {
          matchedSlotId = sl.slot_id
          break
        }
      }
    }

    let mode: ClientProxyMode = 'direct'
    if (matchedSlotId) {
      mode = vpsSeenIp && vpsSeenIp === cfSeenIp ? 'gateway_global' : 'gateway_rule'
    } else if (cfSeenIp && ((vpsSeenIp && cfSeenIp !== vpsSeenIp) || (cfCountry && cfCountry !== 'CN'))) {
      mode = 'other_proxy'
    }

    // 4. Measure true Client <-> VPS direct link ONLY when panel traffic is NOT looping through global proxy
    let vpsDownMbps = 0
    let vpsUpMbps = 0
    const isGlobalLoopback = mode === 'gateway_global' || (mode === 'other_proxy' && vpsSeenIp === cfSeenIp)
    if (!isGlobalLoopback) {
      try {
        const downBytes = 2 * 1024 * 1024 // 2 MiB lightweight streaming sample
        const d0 = performance.now()
        const dResp = await fetchWithTimeout(
          `/api/v2/nettest/down?bytes=${downBytes}&t=${Date.now()}`,
          { credentials: 'same-origin', cache: 'no-store' },
          8000,
        )
        if (dResp.ok) {
          const buf = await dResp.arrayBuffer()
          const dSec = Math.max((performance.now() - d0) / 1000, 0.01)
          vpsDownMbps = (buf.byteLength * 8) / (dSec * 1_000_000)
        }
        const upPayload = new Uint8Array(512 * 1024)
        for (let i = 0; i < upPayload.length; i += 257) {
          upPayload[i] = (i * 31) & 0xff
        }
        const u0 = performance.now()
        const uResp = await fetchWithTimeout(
          `/api/v2/nettest/up?t=${Date.now()}`,
          { method: 'POST', credentials: 'same-origin', cache: 'no-store', body: upPayload },
          8000,
        )
        if (uResp.ok) {
          await uResp.json().catch(() => null)
          const uSec = Math.max((performance.now() - u0) / 1000, 0.01)
          vpsUpMbps = (upPayload.byteLength * 8) / (uSec * 1_000_000)
        }
      } catch {
        // Ignore transient VPS nettest error
      }
    }

    cachedSnapshot = {
      mode,
      matchedSlotId,
      vpsSeenIp,
      cfSeenIp,
      cfCountry,
      cfColo,
      vpsRttMs,
      vpsDownMbps,
      vpsUpMbps,
      measuredAt: Date.now(),
    }
    return cachedSnapshot
  } catch {
    return null
  }
}

async function measureBrowserEndToEnd(): Promise<{ downMbps: number; upMbps: number } | null> {
  try {
    const t0 = performance.now()
    const resp = await fetchWithTimeout(
      `https://speed.cloudflare.com/__down?bytes=2500000&r=${Date.now()}`,
      { mode: 'cors', cache: 'no-store' },
      12000,
    )
    if (!resp.ok) return null
    const data = await resp.arrayBuffer()
    const sec = Math.max((performance.now() - t0) / 1000, 0.01)
    const downMbps = (data.byteLength * 8) / (sec * 1_000_000)

    let upMbps = 0
    try {
      const upBuf = new Uint8Array(512 * 1024)
      const u0 = performance.now()
      const upResp = await fetchWithTimeout(
        `https://speed.cloudflare.com/__up?r=${Date.now()}`,
        { method: 'POST', mode: 'cors', cache: 'no-store', body: upBuf },
        10000,
      )
      if (upResp.ok) {
        await upResp.text().catch(() => '')
        const uSec = Math.max((performance.now() - u0) / 1000, 0.01)
        upMbps = (upBuf.byteLength * 8) / (uSec * 1_000_000)
      }
    } catch {
      // Upload degradation ignored
    }
    return { downMbps, upMbps }
  } catch {
    return null
  }
}

/**
 * Enriches a backend node/slot speedtest result with automatic local proxy detection,
 * real end-to-end throughput (when the browser is currently routed through this exact slot),
 * or bottleneck-estimated throughput combining Client<->VPS and VPS<->Residential.
 */
export async function enrichSpeedtestWithClientLink(
  base: SpeedtestResult,
  slots: SlotSnapshot[],
  opts?: { slotId?: string; forceRefreshLink?: boolean },
): Promise<SpeedtestResult> {
  const out: SpeedtestResult = { ...base }
  const link = await detectAndMeasureClientLink(slots, opts?.forceRefreshLink ?? false)
  if (!link) return out

  out.client_mode = link.mode
  if (link.matchedSlotId) out.client_matched_slot = link.matchedSlotId
  if (link.vpsDownMbps > 0) out.client_vps_down_mbps = link.vpsDownMbps
  if (link.vpsRttMs > 0) out.client_vps_rtt_ms = link.vpsRttMs

  const seg1 = link.vpsDownMbps
  const seg2 = base.download_mbps > 0 ? base.download_mbps : 0

  // If browser is currently connected through THIS exact exit slot, run real end-to-end measurement too!
  const isCurrentBrowserSlot = Boolean(opts?.slotId && link.matchedSlotId && opts.slotId === link.matchedSlotId)
  if (isCurrentBrowserSlot) {
    const e2e = await measureBrowserEndToEnd()
    if (e2e && e2e.downMbps > 0) {
      out.client_down_mbps = e2e.downMbps
      if (e2e.upMbps > 0) out.client_up_mbps = e2e.upMbps
    }
    if (link.mode === 'gateway_global') {
      out.bottleneck_hint = '已识别为本出口全局代理（实测本机真实到手速率）'
    } else if (seg1 > 0 && seg2 > 0 && seg1 < seg2 * 0.6 && seg1 < 6) {
      out.bottleneck_hint = `瓶颈在本机→VPS（直连 ${seg1.toFixed(1)} Mbps），建议切 Hy2 或 CF 优选`
    } else if (seg1 > 0 && seg2 > 0 && seg2 < seg1 * 0.6 && seg2 < 8) {
      out.bottleneck_hint = '瓶颈在住宅出口段，可换更快节点'
    } else {
      out.bottleneck_hint = '已识别为本出口代理，双段链路均衡'
    }
    return out
  }

  // Not currently on this exact slot: estimate end-to-end ceiling when we have clean Client<->VPS speed
  if (seg1 > 0 && seg2 > 0) {
    out.est_real_down_mbps = Math.min(seg1, seg2)
    if (seg1 < seg2 * 0.6 && seg1 < 6) {
      out.bottleneck_hint = `本机→VPS 直连 ${seg1.toFixed(1)} Mbps（跨境段受限）`
    } else if (seg2 < seg1 * 0.6 && seg2 < 8) {
      out.bottleneck_hint = `本机→VPS ${seg1.toFixed(1)} Mbps，瓶颈在该住宅节点`
    } else {
      out.bottleneck_hint = `本机→VPS ${seg1.toFixed(1)} Mbps · 预估实得约 ${out.est_real_down_mbps.toFixed(1)} Mbps`
    }
  } else if (link.mode === 'gateway_global' && link.matchedSlotId) {
    out.bottleneck_hint = `当前浏览器全局走${slotDisplayLabel(link.matchedSlotId)}，已跳过回环测直连`
  } else if (link.mode === 'other_proxy') {
    out.bottleneck_hint = `当前浏览器走其他代理（${link.cfSeenIp || '非本网关'}），上方为该出口节点实测`
  }

  return out
}

export function formatSmartSpeedToast(targetLabel: string, rec: SpeedtestResult): string {
  const egressDown = Number.isFinite(rec.download_mbps) ? `${rec.download_mbps.toFixed(2)} Mbps` : '—'
  const egressUp = rec.upload_mbps && rec.upload_mbps > 0 ? `${rec.upload_mbps.toFixed(2)} Mbps` : '—'
  const ttfb = rec.ttfb_ms && rec.ttfb_ms > 0 ? `${rec.ttfb_ms} ms` : '—'

  if (rec.client_down_mbps && rec.client_down_mbps > 0) {
    const cUp = rec.client_up_mbps && rec.client_up_mbps > 0 ? ` ↑ ${rec.client_up_mbps.toFixed(2)} Mbps` : ''
    return `${targetLabel} 测速：本机实得 ↓ ${rec.client_down_mbps.toFixed(2)} Mbps${cUp}（出口段 ↓ ${egressDown} / ↑ ${egressUp} · ${ttfb}）`
  }
  if (rec.est_real_down_mbps && rec.est_real_down_mbps > 0) {
    return `${targetLabel} 测速：出口段 ↓ ${egressDown} / ↑ ${egressUp} · ${ttfb}（预估本机 ↓ ${rec.est_real_down_mbps.toFixed(2)} Mbps）`
  }
  const extra = rec.bottleneck_hint ? ` · ${rec.bottleneck_hint}` : ''
  return `${targetLabel} 测速：↓ ${egressDown} / ↑ ${egressUp} · ${ttfb}${extra}`
}
