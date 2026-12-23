export function formatDownloadSpeed(bps?: number): string {
  if (!bps || bps <= 0) return '—'
  if (bps >= 1024 * 1024) return `${(bps / (1024 * 1024)).toFixed(2)} MB/s`
  if (bps >= 1024) return `${Math.round(bps / 1024)} KB/s`
  return `${bps} B/s`
}

export function formatTtfb(ms?: number): string {
  if (!ms || ms <= 0) return '—'
  return `${Math.round(ms)} ms`
}

export function ttfbTierClass(ms?: number): string {
  if (!ms || ms <= 0) return 'latency-unknown'
  if (ms <= 800) return 'latency-fast'
  if (ms <= 1500) return 'latency-medium'
  return 'latency-slow'
}

export function speedDiagnosisLabel(diagnosis?: string): string {
  switch ((diagnosis || '').trim()) {
    case 'healthy':
      return '畅通'
    case 'slow':
      return '偏慢'
    case 'congested':
      return '拥堵/抖动'
    default:
      return ''
  }
}

export function formatSpeedTestedTime(ts?: number): string {
  if (!ts || ts <= 0) return ''
  return new Intl.DateTimeFormat('zh-CN', { hour: '2-digit', minute: '2-digit' }).format(new Date(ts * 1000))
}

export function speedDiagnosisTooltip(opts: {
  ttfbMs?: number
  downloadBps?: number
  dnsTimeouts15m?: number
  testedAt?: number
  diagnosis?: string
}): string {
  const parts = ['服务端实测（VPS → 出口隧道，按需流式下载 1.5 MB，零内存缓冲）']
  if (opts.testedAt && opts.testedAt > 0) {
    parts.push(`测速时间：${formatSpeedTestedTime(opts.testedAt)}`)
    if (opts.ttfbMs && opts.ttfbMs > 0) parts.push(`首包延迟 TTFB：${formatTtfb(opts.ttfbMs)}`)
    if (opts.downloadBps && opts.downloadBps > 0) parts.push(`实际下载：${formatDownloadSpeed(opts.downloadBps)}`)
    if (!opts.ttfbMs && !opts.downloadBps) parts.push('最近一次测速超时或不可达')
  }
  if (opts.dnsTimeouts15m && opts.dnsTimeouts15m > 0) {
    parts.push(`近 15 分钟隧道 DNS 超时：${opts.dnsTimeouts15m} 次`)
  }
  if (opts.diagnosis) {
    parts.push(`综合诊断：${speedDiagnosisLabel(opts.diagnosis)}`)
  }
  return parts.join('\n')
}
