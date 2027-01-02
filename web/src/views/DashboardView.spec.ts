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
    process_rss_mib: 39.5,
    process_swap_mib: 0,
    heap_inuse_mib: 7.7,
    goroutines: 36,
    load1: 0.12,
    uptime_seconds: 7200,
  },
  host_traffic: {
    available: true,
    iface: 'eth0',
    rx_kbps: 14.2,
    tx_kbps: 12.8,
    day1: { rx_bytes: 5_000_000_000, tx_bytes: 4_800_000_000, total_bytes: 9_800_000_000, ratio: 1.04, days_counted: 1 },
    day7: { rx_bytes: 62_000_000_000, tx_bytes: 58_000_000_000, total_bytes: 120_000_000_000, ratio: 1.07, days_counted: 7 },
    cycle: {
      billing_mode: 'outbound',
      quota_gb: 500,
      reset_day: 1,
      cycle_start: '2026-12-01',
      rx_bytes: 62_000_000_000,
      tx_bytes: 58_000_000_000,
      used_bytes: 58_000_000_000,
      remaining_bytes: 442_000_000_000,
      used_percent: 11.6,
      est_monthly_bytes: 248_000_000_000,
    },
  },
  router: {
    standby_mode: 'shared',
    shared_standby_size: 2,
    active_slot_count: 4,
    max_session_age_min: 45,
    slots: [
      {
        slot_id: 'slot-1',
        desired_country: 'JP',
        health: 'healthy',
        consec_failures: 0,
        tx_bytes: 1048576,
        rx_bytes: 5242880,
        active: {
          generation: 2,
          node_id: 'n1',
          host_name: 'home-jp',
          ip: '126.34.160.86',
          country: 'JP',
          region: '爱知县',
          city: '名古屋市',
          protocol: 'softether',
          remote_port: 1376,
          exit_ip: '114.163.101.144',
          ttfb_ms: 42,
          active_conns: 3,
          official_sessions: 28,
          wire_rx_bytes: 5500000,
          noise_kbps: 1.8,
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
        official_sessions: 19,
        established_at: '2026-12-24T06:00:00Z',
        last_checked_at: '2026-12-24T06:10:00Z',
        age_seconds: 120,
      },
    ],
    draining_count: 0,
    updated_at: '2026-12-24T06:10:00Z',
  },
  inbound_by_slot: {
    'slot-1': { slot_id: 'slot-1', protocol: 'vless_reality', public_port: 24001, socks_port: 25001, enabled: true },
    'slot-2': { slot_id: 'slot-2', protocol: 'hysteria2', public_port: 24002, socks_port: 25002, enabled: true },
    'slot-3': { slot_id: 'slot-3', protocol: 'vless_reality', public_port: 24003, socks_port: 25003, enabled: true },
    'slot-4': { slot_id: 'slot-4', protocol: 'vless_reality', public_port: 24004, socks_port: 25004, enabled: true },
  },
  candidate_stats: { total: 2, residential: 1, favorites: 1, verified_l2: 1 },
  slot_speedtests: {
    'slot-1': {
      exit_ip: '126.34.160.86',
      download_mbps: 14.52,
      upload_mbps: 6.18,
      bytes_read: 1500000,
      ttfb_ms: 180,
      checked_at: '2026-12-24T06:12:00Z',
      diagnosis: '极速',
    },
  },
  has_acme: true,
  domain: 'gw.example.com',
  timestamp: '2026-12-24T06:10:00Z',
}

const mockCandidates: CandidateEntry[] = [
  {
    node_id: 'n1',
    host_name: 'home-jp-1',
    ip: '126.34.160.86',
    country: 'JP',
    region: '爱知县',
    city: '名古屋市',
    isp: 'SoftBank BB',
    ip_class: 'residential',
    se_port: 1376,
    official_sessions: 28,
    l2_ttfb_ms: 42,
    l2_verified: true,
    recalled_home: true,
    favorite: true,
    favorite_note: '晚高峰稳',
    quality_score: 94,
    recent_checks: 5,
    recent_ok: 5,
    last_two_ok: true,
    in_cooldown: false,
    last_seen_at: '2026-12-24T06:10:00Z',
  },
  {
    node_id: 'sb1',
    host_name: 'home-hk',
    ip: '58.152.117.236',
    country: 'HK',
    region: 'Hong Kong',
    city: 'Hong Kong',
    isp: 'HKT',
    ip_class: 'residential',
    se_port: 1852,
    l1_rtt_ms: 36,
    l2_verified: true,
    favorite: false,
    quality_score: 88,
    recent_checks: 3,
    recent_ok: 3,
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
  domain: 'gw.example.com',
  has_acme: true,
  urls: {
    v2ray: 'https://gw.example.com/sub/testtoken?format=v2ray',
    clash: 'https://gw.example.com/sub/testtoken?format=clash',
    shadowrocket: 'https://gw.example.com/sub/testtoken?format=shadowrocket',
  },
  node_count: 4,
}

describe('Aimili 网关中文控制台验收测试', () => {
  const storageMap = new Map<string, string>()

  beforeEach(() => {
    storageMap.clear()
    Object.defineProperty(window, 'localStorage', {
      configurable: true,
      value: {
        getItem: (k: string) => storageMap.get(k) ?? null,
        setItem: (k: string, v: string) => {
          storageMap.set(k, String(v))
        },
        removeItem: (k: string) => {
          storageMap.delete(k)
        },
        clear: () => {
          storageMap.clear()
        },
      },
    })
    const { state, recordOverview } = useGateway()
    state.authed = true
    state.authChecked = true
    state.username = 'admin'
    state.dismissedSpeeds = { slot: {}, standby: {}, sharedStandby: {}, candidate: {} }
    state.slotSpeedtests = {}
    recordOverview(JSON.parse(JSON.stringify(mockOverview)))
    state.candidates = JSON.parse(JSON.stringify(mockCandidates))
    state.countries = [
      { code: 'JP', official_count: 25, dialable_count: 10, residential_count: 8, datacenter_count: 2, verified_count: 4 },
      { code: 'VN', official_count: 0, dialable_count: 1, residential_count: 1, datacenter_count: 0, verified_count: 0 },
      { code: 'NL', official_count: 0, dialable_count: 1, residential_count: 0, datacenter_count: 1, verified_count: 0 },
    ]
    state.subInfo = JSON.parse(JSON.stringify(mockSub))
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('去除 v2 与 # 字样，渲染国旗、流量、测速关闭持久化与换节点选择弹窗，且无 null/undefined/NaN', async () => {
    await router.push('/')
    await router.isReady()
    const wrapper = mount(DashboardView, {
      global: { plugins: [router] },
    })
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('活跃出口')
    expect(text).toContain('VPS 真实流量')
    expect(text).toContain('已用')
    expect(text).toContain('剩余')
    expect(text).toContain('442 GB')
    expect(text).toContain('低噪 1.8 kB/s')
    expect(text).toContain('28人在线')
    expect(text).toContain('19人')
    expect(text).toContain('入出比 1.07:1')
    expect(text).toContain('一键订阅 / 扫码')
    expect(text).toContain('出口链路健康度')
    expect(text).toContain('出口 1')
    expect(text).toContain('出口 4')
    expect(text).toContain('SOCKS5H 代理池')
    expect(text).toContain('候选节点池')
    expect(text).toContain('补充该国节点')
    expect(text).toContain('14.52 Mbps')
    expect(text).toContain('6.18 Mbps')
    expect(text).toContain('极速')
    expect(text).toContain('进程')
    expect(text).toContain('热备 1')
    expect(text).toContain('48h稳态召回')
    const tableHtml = wrapper.find('table').text()
    expect(tableHtml).toContain('出口 1')
    expect(tableHtml).toContain('114.163.101.144')
    expect(tableHtml).toContain('入口 126.34.160.86')
    expect(tableHtml).toContain('爱知县 名古屋市')
    expect(tableHtml).toContain('28人')
    expect(tableHtml).toContain('香港')
    expect(tableHtml).toContain('热备 1')
    expect(tableHtml).toContain('48h稳态召回')
    expect(text).not.toContain('网关进程内存 (RSS)')
    expect(text).not.toContain('本机真实链路与瓶颈诊断')
    expect(text).not.toContain('运行监控')
    expect(text).not.toContain('近期切换与运行事件')
    expect(text).not.toContain('出口 #')
    expect(text).not.toContain('住宅候选节点池')
    expect(text).not.toContain('请确保 VPS 防火墙已放行 UDP')
    expect(text).not.toMatch(/\bAimili 网关\s*v2\b/i)
    expect(text).not.toMatch(/\b(null|undefined|NaN)\b/)

    // 补充国家下拉框仅显示官方数量 > 0 的国家，隐藏官方为 0 的国家（如 VN / NL）
    const supplementSelect = wrapper.find('select[aria-label="选择要补充拉取的国家"]')
    const supplementOpts = supplementSelect.findAll('option').map((o) => o.text())
    expect(supplementOpts.some((t) => t.includes('JP'))).toBe(true)
    expect(supplementOpts.some((t) => t.includes('VN') || t.includes('NL') || t.includes('官方 0'))).toBe(false)

    // 入站协议下拉仅保留 VLESS REALITY 与 Hysteria2（不含冗余 SOCKS5H）
    const protoSelect = wrapper.find('select[aria-label="切换公网入站协议"]')
    const protoOpts = protoSelect.findAll('option').map((o) => o.text())
    expect(protoOpts).toEqual(['VLESS REALITY', 'Hysteria2'])

    // 手动关闭测速条后立即隐藏，并写入 localStorage 保证刷新不再显示
    const dismissBtn = wrapper.find('button[aria-label="关闭测速结果"]')
    expect(dismissBtn.exists()).toBe(true)
    await dismissBtn.trigger('click')
    expect(wrapper.text()).not.toContain('14.52 Mbps')
    expect(window.localStorage.getItem('aimili-gateway:dismissed-speedtests:v1')).toContain('14.520')

    // 共享热备池模式下点击“互换”应弹出热备节点选择窗
    const swapBtn = wrapper.findAll('button').find((b) => b.text().trim() === '互换')
    expect(swapBtn).toBeTruthy()
    await swapBtn!.trigger('click')
    expect(wrapper.text()).toContain('为 出口 1 选择互换的共享热备节点')
    expect(wrapper.text()).toContain('互换此热备')
    const closeSwapBtn = wrapper.find('button[aria-label="关闭互换弹窗"]')
    expect(closeSwapBtn.exists()).toBe(true)
    await closeSwapBtn.trigger('click')

    // 点击“换节点”应弹出选择框，且弹窗关闭按钮位于右上角、内置候选测速按钮
    const replaceBtn = wrapper.findAll('button').find((b) => b.text().trim() === '换节点')
    expect(replaceBtn).toBeTruthy()
    await replaceBtn!.trigger('click')
    expect(wrapper.text()).toContain('为 出口 1 选择替换节点')
    expect(wrapper.text()).toContain('智能推荐最优')
    expect(wrapper.find('[role="dialog"]').text()).toContain('测速')
    expect(wrapper.find('button[aria-label="关闭弹窗"]').exists()).toBe(true)
  })

  it('当 VPS 已接入 Evoxt 官方 API 流量统计时，优先显示官方已用/剩余并保留网卡实测对照', async () => {
    const { recordOverview } = useGateway()
    const withOfficial: OverviewPayload = JSON.parse(JSON.stringify(mockOverview))
    withOfficial.host_traffic!.official = {
      configured: true,
      available: true,
      provider: 'evoxt',
      provider_label: 'Evoxt 官方',
      server_name: 'VM-0.5 | Hong Kong',
      quota_gb: 250,
      used_gb: 12.45,
      remaining_gb: 237.55,
      used_percent: 5.0,
      next_reset_date: '2027-01-31',
      fetched_at: '2026-12-31T09:00:00Z',
    }
    recordOverview(withOfficial)

    await router.push('/')
    await router.isReady()
    const wrapper = mount(DashboardView, {
      global: { plugins: [router] },
    })
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('Evoxt 官方')
    expect(text).toContain('12.45 GB')
    expect(text).toContain('237.6 GB')
    expect(text).toContain('250 GB')
    expect(text).toContain('2027-01-31 重置')
    expect(text).toContain('网卡实测 58.0 GB')
    expect(text).not.toMatch(/\b(null|undefined|NaN)\b/)
  })

  it('aligns candidate table protocol with active tunnel protocol and billing preference', async () => {
    const { resolveCandidateProtocol } = await import('../api/v2')

    const dualNode = { se_port: 1449, ovpn_port: 1194 }
    expect(resolveCandidateProtocol(dualNode, { protocol: 'openvpn', remote_port: 1194 }, false)).toMatchObject({
      protocol: 'openvpn',
      label: 'OpenVPN :1194',
      altBadge: '+SE',
      live: true,
    })
    expect(resolveCandidateProtocol(dualNode, null, true)).toMatchObject({
      protocol: 'openvpn',
      label: 'OpenVPN :1194',
      altBadge: '+SE',
      live: false,
    })
    expect(resolveCandidateProtocol(dualNode, null, false)).toMatchObject({
      protocol: 'softether',
      label: 'SoftEther :1449',
      altBadge: '+OVPN',
      live: false,
    })

    const { state, recordOverview } = useGateway()
    const ov: OverviewPayload = JSON.parse(JSON.stringify(mockOverview))
    ov.host_traffic!.cycle.billing_mode = 'bidirectional'
    ov.router.slots[0].active!.protocol = 'openvpn'
    ov.router.slots[0].active!.remote_port = 1194
    recordOverview(ov)

    state.candidates = [
      {
        node_id: ov.router.slots[0].active!.node_id,
        host_name: 'vpn1.example',
        ip: '223.135.131.85',
        country: 'JP',
        ip_class: 'residential',
        se_port: 1449,
        ovpn_port: 1194,
        l2_verified: true,
        favorite: true,
        quality_score: 100,
        recent_checks: 5,
        recent_ok: 5,
        last_two_ok: true,
        in_cooldown: false,
        last_seen_at: '2027-01-01T00:00:00Z',
      },
    ]

    await router.push('/')
    await router.isReady()
    const wrapper = mount(DashboardView, {
      global: { plugins: [router] },
    })
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('OpenVPN :1194')
    expect(text).toContain('+SE')
    expect(text).not.toContain('SoftEther :1449')
  })

  it('候选节点池优先展示实测带宽/本机均寿，未实测时回退官方带宽与在线时长且无异常文案', async () => {
    const { resolveCandidateBandwidth, resolveCandidateLifetime } = await import('../api/v2')
    const nowIso = new Date().toISOString()

    expect(
      resolveCandidateBandwidth({
        measured_download_mbps: 42.6,
        measured_speed_at: nowIso,
        official_speed_bps: 15_000_000,
        official_sessions: 30,
      }),
    ).toMatchObject({ label: '实测 42.6M', highlight: true })

    expect(
      resolveCandidateBandwidth({
        official_speed_bps: 85_000_000,
        official_sessions: 25,
      }),
    ).toMatchObject({ label: '官方 85M', highlight: false })

    expect(
      resolveCandidateLifetime({
        avg_life_seconds: 5400,
        life_samples: 3,
        official_uptime_ms: 600_000,
      }),
    ).toMatchObject({ label: '均寿 1.5h', highlight: true })

    expect(
      resolveCandidateLifetime({
        official_uptime_ms: 7_200_000,
      }),
    ).toMatchObject({ label: '在线 2.0h', highlight: false })

    const { state } = useGateway()
    state.candidates = [
      {
        node_id: 'node-measured',
        host_name: 'home-jp-fast',
        ip: '114.184.10.20',
        country: 'JP',
        ip_class: 'residential',
        ovpn_port: 1194,
        l1_rtt_ms: 48,
        l2_verified: true,
        favorite: false,
        quality_score: 96,
        recent_checks: 4,
        recent_ok: 4,
        last_two_ok: true,
        in_cooldown: false,
        official_speed_bps: 90_000_000,
        official_uptime_ms: 14_400_000,
        avg_life_seconds: 5400,
        life_samples: 2,
        measured_download_mbps: 52.3,
        measured_speed_at: nowIso,
        last_seen_at: nowIso,
      },
      {
        node_id: 'node-official',
        host_name: 'home-jp-new',
        ip: '119.83.20.30',
        country: 'JP',
        ip_class: 'residential',
        se_port: 1449,
        l1_rtt_ms: 65,
        l2_verified: false,
        favorite: false,
        quality_score: 78,
        recent_checks: 1,
        recent_ok: 1,
        last_two_ok: false,
        in_cooldown: false,
        official_speed_bps: 64_000_000,
        official_uptime_ms: 7_200_000,
        last_seen_at: nowIso,
      },
    ]

    await router.push('/')
    await router.isReady()
    const wrapper = mount(DashboardView, {
      global: { plugins: [router] },
    })
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('实测 52.3M')
    expect(text).toContain('均寿 1.5h')
    expect(text).toContain('官方 64M')
    expect(text).toContain('在线 2.0h')
    expect(text).not.toContain('NaN')
    expect(text).not.toContain('undefined')
    expect(text).not.toContain('null')
  })
})
