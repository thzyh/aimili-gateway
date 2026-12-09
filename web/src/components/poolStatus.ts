import type { ProxyGroupPayload, ProxyGroupStatus } from '../api/client'

export type PoolStatusGroup = 'standby' | 'ready' | 'processing' | 'fault'

export function poolStatusGroup(status: ProxyGroupStatus): PoolStatusGroup {
  if (status === 'standby') return 'standby'
  if (status === 'ready') return 'ready'
  if (status === 'degraded' || status === 'repair_required') return 'fault'
  return 'processing'
}

export function poolStatusLabel(status: ProxyGroupStatus): string {
  return ({ standby: '可选节点', ready: '已启用', processing: '处理中', fault: '故障' } as const)[poolStatusGroup(status)]
}

export function poolStatusDetail(row: ProxyGroupPayload): string {
  if (row.protocolState === 'switching') return '公网协议切换中'
  if (row.protocolState === 'subscription_pending') return '订阅验证中'
  if (row.protocolState === 'rolling_back') return '正在恢复旧协议'
  if (row.protocolState === 'repair_required') return '协议需要修复'
  if (row.lastErrorCode === 'recovery_pending') return '正在等待专属备用，后台会继续替换'
  if (row.status === 'repair_required') return '需要修复'
  if (row.lastErrorCode === 'manual_replacement_required') return '自动修复已失败，等待人工更换'
  if (row.status === 'degraded') return '链路检测失败'
  if (row.status === 'provisioning') return row.fixed ? '启动检测中' : '正在创建'
  if (row.status === 'rotating') return '正在更换出口 IP'
  if (row.status === 'disabling') return '正在回收资源'
  return ''
}
