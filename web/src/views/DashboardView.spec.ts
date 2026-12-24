import { mount, flushPromises } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import DashboardView from './DashboardView.vue'
import router from '../router'
import { useGateway } from '../composables/useGateway'
import type { CandidateEntry, OverviewPayload, SubscriptionInfo } from '../api/v2'

const mockOverview: OverviewPayload = {
  host: {
    available: true,
    mem_total_mib: 458,
    mem_available_mib: 350,
    mem_used_mib: 108,
    swap_total_mib: 512,
    swap_used_mib: 0,
    process_rss_mib: 58.4,
    process_swap_mib: 0,
    heap_inuse_mib: 14.2,
    goroutines: 42,
    load1: 0.12,
    uptime_seconds: 7200,
  },
  router: {
    standby_mode: 'shared',
    shared_standby_size: 2,
    active_slot_count: 4,
    slots: [
      {
        slot_id: 'slot-1',
        health: 'healthy',
        consec_failures: 0,
        active: {
          generation: 2,
          node_id: 'n1',
          host_name: 'home-jp',
          ip: '126.34.160.86',
          country: 'JP',
          protocol: 'softether',
          remote_port: 1376,
          exit_ip: '126.34.160.86',
          ttfb_ms: 42,
          active_conns: 3,
          established_at: '2026-12-24T06:00:00Z',
          last_checked_at: '2026-12-24T06:10:00Z',
          age_seconds: 600,
        },
      },
      {
        slot_id: 'slot-2',
        health: 'healthy',
        consec_failures: 0,
        active: {
          generation: 1,
          node_id: 'n2',
          host_name: 'home-kr',
          ip: '61.96.70.113',
          country: 'KR',
          protocol: 'softether',
          remote_port: 1904,
          exit_ip: '61.96.70.113',
          ttfb_ms: 58,
          active_conns: 1,
          established_at: '2026-12-24T06:00:00Z',
          last_checked_at: '2026-12-24T06:10:00Z',
          age_seconds: 300,
        },
      },
      { slot_id: 'slot-3', health: 'offline', consec_failures: 0, active: null },
      { slot_id: 'slot-4', health: 'offline', consec_failures: 0, active: null },
    ],
    shared_standbys: [
      {
        generation: 5,
        node_id: 'sb1',
        host_name: 'home-hk',
        ip: '58.152.117.236',
        country: 'HK',
        protocol: 'softether',
        remote_port: 1852,
        exit_ip: '58.152.117.236',
        ttfb_ms: 36,
        active_conns: 0,
        established_at: '2026-12-24T06:00:00Z',
        last_checked_at: '2026-12-24T06:10:00Z',
        age_seconds: 120,
      },
    ],
    draining_count: 0,
    updated_at: '2026-12-24T06:10:00Z',
  },
  inbound_by_slot: {
    'slot-1': { slot_id: 'slot-1', protocol: 'vless_reality', public_port: 24001, enabled: true },
    'slot-2': { slot_id: 'slot-2', protocol: 'hysteria2', public_port: 24002, enabled: true },
    'slot-3': { slot_id: 'slot-3', protocol: 'vless_reality', public_port: 24003, enabled: true },
    'slot-4': { slot_id: 'slot-4', protocol: 'vless_reality', public_port: 24004, enabled: true },
  },
  candidate_stats: { total: 2, residential: 1, favorites: 1, verified_l2: 1 },
  has_acme: true,
  domain: 'xjp.zyhzyh.ccwu.cc',
  timestamp: '2026-12-24T06:10:00Z',
}

const mockCandidates: CandidateEntry[] = [
  {
    node_id: '126.34.160.86',
    host_name: 'home-jp-1',
    ip: '126.34.160.86',
    country: 'JP',
    isp: 'SoftBank BB',
    ip_class: 'residential',
    se_port: 1376,
    l2_ttfb_ms: 42,
    l2_verified: true,
    recalled_home: true,
    favorite: true,
    quality_score: 94,
    recent_checks: 5,
    recent_ok: 5,
    last_two_ok: true,
    in_cooldown: false,
    last_seen_at: '2026-12-24T06:10:00Z',
  },
  {
    node_id: '45.77.10.20',
    host_name: 'dc-us-1',
    ip: '45.77.10.20',
    country: 'US',
    isp: 'Vultr',
    ip_class: 'datacenter',
    ovpn_port: 1194,
    l1_rtt_ms: 140,
    l2_verified: false,
    favorite: false,
    quality_score: 48,
    recent_checks: 1,
    recent_ok: 1,
    last_two_ok: false,
    in_cooldown: false,
    last_seen_at: '2026-12-24T06:10:00Z',
  },
]

const mockSub: SubscriptionInfo = {
  public_host: '203.0.113.10',
  domain: 'xjp.zyhzyh.ccwu.cc',
  has_acme: true,
  urls: {
    v2ray: 'https://xjp.zyhzyh.ccwu.cc/sub/testtoken?format=v2ray',
    clash: 'https://xjp.zyhzyh.ccwu.cc/sub/testtoken?format=clash',
    shadowrocket: 'https://xjp.zyhzyh.ccwu.cc/sub/testtoken?format=shadowrocket',
  },
  node_count: 4,
}

describe('Aimili Gateway v2 中文科技风控制台', () => {
  beforeEach(() => {
    const { state } = useGateway()
    state.authed = true
    state.authChecked = true
    state.username = 'admin'
    state.overview = JSON.parse(JSON.stringify(mockOverview))
    state.candidates = JSON.parse(JSON.stringify(mockCandidates))
    state.subInfo = JSON.parse(JSON.stringify(mockSub))
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('渲染 4 个活跃出口、三端订阅二维码与单列住宅候选池，且严禁出现 null/undefined/NaN', async () => {
    await router.push('/')
    await router.isReady()
    const wrapper = mount(DashboardView, {
      global: { plugins: [router] },
    })
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('活跃住宅出口')
    expect(text).toContain('出口 #1')
    expect(text).toContain('出口 #4')
    expect(text).toContain('一键三端订阅')
    expect(text).toContain('ACME 证书复用')
    expect(text).toContain('住宅候选节点池')
    expect(text).toContain('48h稳态召回')
    expect(text).toContain('共享热备池（省内存）')
    expect(text).toContain('1:1 专属热备')
    // 防 null / undefined / NaN 字面渲染
    expect(text).not.toMatch(/\b(null|undefined|NaN)\b/)

    // 切换 Clash 订阅标签应更新只读输入框与二维码
    const clashBtn = wrapper.findAll('button').find((b) => b.text() === 'Clash')
    expect(clashBtn).toBeTruthy()
    await clashBtn!.trigger('click')
    const subInput = wrapper.find('input[aria-label="订阅地址"]')
    expect((subInput.element as HTMLInputElement).value).toContain('format=clash')
    expect(wrapper.find('svg[aria-label="客户端订阅二维码"]').exists()).toBe(true)

    // 单列候选池支持“仅住宅”筛选
    const onlyHomeBtn = wrapper.findAll('button').find((b) => b.text() === '仅住宅')
    await onlyHomeBtn!.trigger('click')
    const rows = wrapper.findAll('tbody tr')
    expect(rows.length).toBe(1)
    expect(rows[0].text()).toContain('126.34.160.86')
  })
})
