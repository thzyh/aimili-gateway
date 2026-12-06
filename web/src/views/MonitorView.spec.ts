import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, expect, it, vi } from 'vitest'

const mocks = vi.hoisted(() => ({
  apiFetch: vi.fn(),
  push: vi.fn(),
}))

vi.mock('../api/client', () => ({
  apiFetch: mocks.apiFetch,
}))

vi.mock('vue-router', () => ({
  useRouter: () => ({ push: mocks.push }),
  RouterLink: { props: ['to'], template: '<a :data-to="to"><slot /></a>' },
}))

import MonitorView from './MonitorView.vue'

beforeEach(() => {
  mocks.apiFetch.mockReset()
})

it('renders four-layer health with explicit unverified public entrance and real host metrics', async () => {
  mocks.apiFetch.mockResolvedValue({
    sampledAt: '2026-12-07T00:00:00Z',
    version: 'v1.5.0',
    layers: {
      publicEntrance: { status: 'unverified', summary: '公网入口未验证', detail: '需外部观测' },
      proxyService: { status: 'healthy', summary: '3x-ui / Xray 正常', detail: '2.5.0' },
      vpnTunnel: { status: 'healthy', summary: '全部运行隧道在线' },
      realEgress: { status: 'healthy', summary: '全部活动出口实测通过' },
    },
    exits: { activeTotal: 5, activeReady: 5, activeDegraded: 0, standbyTotal: 5, standbyReady: 4, standbyManual: 1, poolCandidates: 48 },
    resources: {
      memoryTotalBytes: 512 * 1048576,
      memoryAvailableBytes: 210 * 1048576,
      swapTotalBytes: 512 * 1048576,
      swapUsedBytes: 64 * 1048576,
      cpuCount: 1,
      load1: 0.42,
      conntrackCount: 120,
      conntrackMax: 16384,
      fdCount: 85,
      fdLimit: 65535,
      diskTotalBytes: 20 * 1024 ** 3,
      diskFreeBytes: 12 * 1024 ** 3,
      available: true,
    },
    sync: {
      lastSyncedAt: '2026-12-07T00:00:00Z',
      pendingSubscriptionSync: false,
      syncFailureCount: 0,
    },
    events: [
      { timestamp: '2026-12-07T00:00:00Z', target: 'main', phase: 'sync_main', message: '后台对账已同步主连接', severity: 'info' },
    ],
  })

  const wrapper = mount(MonitorView)
  await flushPromises()

  expect(wrapper.get('[data-layer="publicEntrance"]').attributes('data-layer-status')).toBe('unverified')
  expect(wrapper.text()).toContain('公网入口未验证')
  expect(wrapper.text()).toContain('210 MiB')
  expect(wrapper.text()).toContain('120 / 16384')
  expect(wrapper.text()).toContain('后台对账已同步主连接')
})
