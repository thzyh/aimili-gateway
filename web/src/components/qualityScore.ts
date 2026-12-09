export type QualityTier = 'high' | 'mid' | 'low' | 'muted'

export function qualityTier(score?: number): QualityTier {
  if (!score || score <= 0) return 'muted'
  if (score >= 75) return 'high'
  if (score >= 55) return 'mid'
  return 'low'
}

export function formatQualityReason(reason: string): string {
  const map: Record<string, string> = {
    'proto:udp': 'UDP 优先（防 TCP 熔断）',
    'speed:high': '高带宽 (≥100Mbps)',
    'speed:good': '较好带宽 (≥30Mbps)',
    'speed:low': '低带宽 (<5Mbps)',
    'load:light': '低拥堵 (≤15 人)',
    'load:heavy': '高拥堵 (≥80 人)',
    'ip:residential': '纯净住宅 IP',
    'ip:mobile': '移动住宅 IP',
    'ip:datacenter': '公开代理 / 机房 IP',
    'ip:unknown': 'IP 类型未知',
    'fresh:recent': '近期已验证',
    'latency:fast': '低延迟 (<150ms)',
    'latency:good': '延迟良好 (<400ms)',
    'latency:fair': '延迟一般 (<800ms)',
    'latency:slow': '延迟偏慢',
    'latency:high': '高延迟',
    'latency:unknown': '延迟未知',
  }
  if (map[reason]) return map[reason]
  if (reason.startsWith('verified:')) return `历史验证 ${reason.slice(9).replace('ok', ' 次通过')}`
  if (reason.startsWith('history:')) return `历史统计 ${reason.slice(8)}`
  return reason
}

export function qualityTooltip(score?: number, reasons?: string[], proto?: string): string {
  const parts = (reasons ?? []).map(formatQualityReason)
  if (proto === 'tcp') parts.unshift('TCP 隧道')
  if (parts.length > 0) return `优选依据：${parts.join(' · ')}`
  return score && score > 0
    ? `后台综合优选评分 ${Math.round(score)} 分（综合历史稳定性、延迟、IP 类型与传输质量）`
    : '暂无优选评分'
}
