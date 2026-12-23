import { mount } from '@vue/test-utils'
import { expect, it } from 'vitest'
import PoolTable from './PoolTable.vue'
import type { DedicatedStandbyPayload, ProxyGroupPayload } from '../api/client'

const rows = [
  { id: 'agw-main', countryCode: 'SG', countryName: '新加坡', proxyType: 'datacenter', status: 'ready', egressSource: 'main', fixed: true, publicPort: 8443, vlessPort: 8443, mixedPort: 31000, exitIp: '203.0.113.9', vlessLatencyMs: 76, socksLatencyMs: 66, protocolMode: 'vless_tcp_reality_vision', protocolState: 'ready', subscriptionState: 'ready' },
  { id: 'slot-one', countryCode: 'JP', countryName: '日本', proxyType: 'residential', status: 'ready', slotNumber: 1, fixed: true, publicPort: 20000, vlessPort: 20000, mixedPort: 30000, exitIp: '203.0.113.10', vlessLatencyMs: 81, socksLatencyMs: 70, protocolMode: 'vless_xhttp_reality', protocolState: 'ready', subscriptionState: 'ready' },
] as ProxyGroupPayload[]

const standbys: DedicatedStandbyPayload[] = [
  { index: 0, target: 'main', countries: [], status: 'ready', country: 'JP', proxy_type: 'residential', candidate_ip: '198.51.100.20', exit_ip: '203.0.113.20', egress_ok: true, checked_at: 1_700_000_000, last_error_code: '' },
  { index: 1, target: 'slot:0', countries: [], status: 'waiting_manual', country: 'KR', proxy_type: 'datacenter', candidate_ip: '', exit_ip: '', egress_ok: false, checked_at: 1_700_000_000, last_error_code: 'recovery_budget_exhausted' },
]

it('shows the dedicated standby inside each fixed exit row and exposes manual replacement', async () => {
  const wrapper = mount(PoolTable, { props: { rows, protocol: 'vless', busy: '', standbys } })

  expect(wrapper.get('[data-standby-cell="agw-main"]').text()).toContain('已就绪')
  expect(wrapper.get('[data-standby-cell="slot-one"]').text()).toContain('等待人工处理')
  await wrapper.get('[data-standby-manual="slot-one"]').trigger('click')
  expect(wrapper.emitted('standby-manual')?.[0]).toEqual([rows[1]])
})

it('keeps the same standby presentation for the SOCKS5H pool', () => {
  const wrapper = mount(PoolTable, { props: { rows, protocol: 'socks5h', busy: '', standbys } })
  expect(wrapper.get('[data-standby-cell="agw-main"]').text()).toContain('203.0.113.20')
  expect(wrapper.get('[data-standby-cell="slot-one"]').text()).toContain('备用出口未就绪')
})

it('opens replacement for the current exit even when its standby index changes', async () => {
  const wrapper = mount(PoolTable, { props: { rows, protocol: 'vless', busy: '', standbys: [{ ...standbys[0], index: 7 }] } })
  await wrapper.get('[data-standby-manual="agw-main"]').trigger('click')
  expect(wrapper.emitted('standby-manual')?.[0]).toEqual([rows[0]])
  await wrapper.setProps({ busy: 'standby' })
  expect(wrapper.get('[data-standby-manual="agw-main"]').attributes('disabled')).toBeDefined()
})

it('distinguishes flagged public proxy nodes from pure datacenter and residential nodes', () => {
  const mixedRows = [
    ...rows,
    { id: 'cand-proxy', countryCode: 'JP', countryName: '日本', proxyType: 'datacenter', ipQuality: 'proxy', status: 'standby', fixed: false, vlessPort: 0, mixedPort: 0, candidateIp: '198.51.100.50', exitIp: '198.51.100.50', candidateLatencyMs: 90, vlessLatencyMs: 0, socksLatencyMs: 0, version: 1 },
  ] as ProxyGroupPayload[]
  const wrapper = mount(PoolTable, { props: { rows: mixedRows, protocol: 'vless', busy: '', standbys } })
  const chip = wrapper.get('[data-row-id="cand-proxy"] .type-chip')
  expect(chip.text()).toBe('公开代理')
  expect(chip.attributes('data-type')).toBe('proxy')
  expect(wrapper.get('[data-row-id="agw-main"] .type-chip').text()).toBe('机房')
  expect(wrapper.get('[data-row-id="slot-one"] .type-chip').text()).toBe('住宅')
})

it('shows proactive promote button only for ready standbys and emits promote and favorite events', async () => {
  const wrapper = mount(PoolTable, { props: { rows, protocol: 'vless', busy: '', standbys } })
  // agw-main has a ready standby -> button shown
  const promoteBtn = wrapper.get('[data-standby-promote="agw-main"]')
  await promoteBtn.trigger('click')
  expect(wrapper.emitted('standby-promote')?.[0]).toEqual([rows[0], standbys[0]])
  // slot-one standby is waiting_manual -> button not shown
  expect(wrapper.find('[data-standby-promote="slot-one"]').exists()).toBe(false)

  await wrapper.get('[data-favorite-toggle="slot-one"]').trigger('click')
  expect(wrapper.emitted('toggle-favorite')?.[0]?.[0]).toMatchObject({
    exitIp: '203.0.113.10',
    countryCode: 'JP',
    isFavorite: false,
  })
})

it('renders candidate quality score, protocol badge, and localized reason tooltip', () => {
  const scoredRows = [
    ...rows,
    {
      id: 'cand-udp-good',
      countryCode: 'JP',
      countryName: '日本',
      proxyType: 'residential',
      qualityScore: 86.4,
      qualityReasons: ['proto:udp', 'speed:high', 'load:light', 'ip:residential'],
      proto: 'udp',
      status: 'standby',
      fixed: false,
      vlessPort: 0,
      mixedPort: 0,
      candidateIp: '198.51.100.88',
      exitIp: '198.51.100.88',
      candidateLatencyMs: 180,
      vlessLatencyMs: 0,
      socksLatencyMs: 0,
      version: 1,
    },
  ] as ProxyGroupPayload[]
  const wrapper = mount(PoolTable, { props: { rows: scoredRows, protocol: 'vless', busy: '', standbys } })
  const cell = wrapper.get('[data-row-quality="cand-udp-good"]')
  expect(cell.text()).toContain('86 分')
  expect(cell.text()).toContain('UDP')
  const title = cell.get('.quality-wrap').attributes('title') ?? ''
  expect(title).toContain('UDP 优先')
  expect(title).toContain('高带宽')
  expect(title).toContain('低拥堵')
})

it('renders quality score and protocol badge on active runtime cards and dedicated standbys', () => {
  const scoredRuntime = rows.map(item => (
    item.id === 'agw-main'
      ? { ...item, qualityScore: 91.2, qualityReasons: ['proto:udp', 'ip:residential'], proto: 'udp' }
      : { ...item, qualityScore: 68.5, qualityReasons: ['latency:good'], proto: 'tcp' }
  ))
  const scoredStandbys = standbys.map(sb => (
    sb.index === 0
      ? { ...sb, quality_score: 82.6, quality_reasons: ['proto:udp', 'load:light'], proto: 'udp' }
      : sb
  ))
  const wrapper = mount(PoolTable, {
    props: { rows: scoredRuntime, protocol: 'vless', busy: '', standbys: scoredStandbys },
  })
  const mainQuality = wrapper.get('[data-row-quality="agw-main"]')
  expect(mainQuality.text()).toContain('91 分')
  expect(mainQuality.text()).toContain('UDP')
  expect(mainQuality.attributes('title') ?? '').toContain('UDP 优先')

  const slotQuality = wrapper.get('[data-row-quality="slot-one"]')
  expect(slotQuality.text()).toContain('69 分')
  expect(slotQuality.text()).toContain('TCP')

  const standbyQuality = wrapper.get('[data-standby-quality="agw-main"]')
  expect(standbyQuality.text()).toContain('83 分')
  expect(standbyQuality.text()).toContain('UDP')
  expect(standbyQuality.attributes('title') ?? '').toContain('低拥堵')
})

it('renders speedtest telemetry, diagnosis chips, and emits speedtest events for active exits and ready standbys', async () => {
  localStorage.clear()
  const telemetryRows = rows.map(item => (
    item.id === 'slot-one'
      ? { ...item, ttfbMs: 480, downloadBps: 1_840_000, speedTestedAt: 1_700_000_000, dnsTimeouts15m: 0, speedDiagnosis: 'healthy' }
      : { ...item, dnsTimeouts15m: 4, speedDiagnosis: 'congested' }
  ))
  const telemetryStandbys = standbys.map(sb => (
    sb.index === 0
      ? { ...sb, node_id: 'sb-fav-0', is_favorite: true, ttfb_ms: 920, download_bps: 250_000, speed_tested_at: 1_700_000_000, dns_timeouts_15m: 1, speed_diagnosis: 'slow' }
      : sb
  ))
  const wrapper = mount(PoolTable, {
    props: { rows: telemetryRows, protocol: 'vless', busy: '', standbys: telemetryStandbys },
  })
  // Favorited standby must render strictly ONE star button (no duplicate star badge)
  const standbyRight = wrapper.get('[data-standby-cell="agw-main"] .standby-right')
  expect(standbyRight.text().match(/★/g)).toHaveLength(1)

  const slotStrip = wrapper.get('[data-row-speedtest="slot-one"]')
  expect(slotStrip.text()).toContain('480 ms')
  expect(slotStrip.text()).toContain('1.75 MB/s')
  expect(slotStrip.text()).toContain('畅通')

  const mainStrip = wrapper.get('[data-row-speedtest="agw-main"]')
  expect(mainStrip.text()).toContain('DNS超时 4次(15m)')
  expect(mainStrip.text()).toContain('拥堵/抖动')

  const standbyStrip = wrapper.get('[data-standby-speed-info="agw-main"]')
  expect(standbyStrip.text()).toContain('920 ms')
  expect(standbyStrip.text()).toContain('244 KB/s')
  expect(standbyStrip.text()).toContain('偏慢')

  await wrapper.get('[data-speedtest="slot-one"]').trigger('click')
  expect(wrapper.emitted('speedtest')?.[0]).toEqual([telemetryRows[1]])

  await wrapper.get('[data-standby-speedtest="agw-main"]').trigger('click')
  expect(wrapper.emitted('standby-speedtest')?.[0]).toEqual([telemetryRows[0], telemetryStandbys[0]])
  expect(wrapper.find('[data-standby-speedtest="slot-one"]').exists()).toBe(false)

  // Manual dismiss persists across remount (page reload) and re-shows upon re-trigger
  await wrapper.get('[data-speedtest-dismiss="slot-one"]').trigger('click')
  expect(wrapper.find('[data-row-speedtest="slot-one"]').exists()).toBe(false)
  await wrapper.get('[data-standby-speedtest-dismiss="agw-main"]').trigger('click')
  expect(wrapper.find('[data-standby-speed-info="agw-main"]').exists()).toBe(false)

  const remounted = mount(PoolTable, {
    props: { rows: telemetryRows, protocol: 'vless', busy: '', standbys: telemetryStandbys },
  })
  expect(remounted.find('[data-row-speedtest="slot-one"]').exists()).toBe(false)
  expect(remounted.find('[data-standby-speed-info="agw-main"]').exists()).toBe(false)

  await remounted.get('[data-speedtest="slot-one"]').trigger('click')
  expect(remounted.find('[data-row-speedtest="slot-one"]').exists()).toBe(true)
  await remounted.get('[data-standby-speedtest="agw-main"]').trigger('click')
  expect(remounted.find('[data-standby-speed-info="agw-main"]').exists()).toBe(true)
  localStorage.clear()
})

it('separates active exit replacement from standby replacement and pins extra favorites at top of candidate pool', async () => {
  const extraFavorites = [
    {
      id: 'fav_online_1',
      node_id: 'JP_131.129.255.200_29163_udp',
      ip: '131.129.255.200',
      exit_ip: '131.129.255.200',
      country_short: 'JP',
      country: 'Japan',
      proxy_type: 'residential',
      online: true,
      in_use_by: 'slot:2',
      quality_score: 86,
      proto: 'udp',
      created_at: 1_700_000_000,
      updated_at: 1_700_000_000,
      last_seen_at: 1_700_000_000,
    },
    {
      id: 'fav_offline_1',
      node_id: 'JP_180.53.88.29_1194_tcp',
      ip: '180.53.88.29',
      exit_ip: '180.53.88.29',
      country_short: 'JP',
      country: 'Japan',
      proxy_type: 'residential',
      online: false,
      created_at: 1_700_000_000,
      updated_at: 1_700_000_000,
      last_seen_at: 1_700_000_000,
    },
  ]
  const mixedRows = [
    ...rows,
    { id: 'cand-normal', countryCode: 'JP', countryName: '日本', proxyType: 'datacenter', status: 'standby', fixed: false, vlessPort: 0, mixedPort: 0, candidateIp: '198.51.100.99', exitIp: '198.51.100.99', candidateLatencyMs: 120, vlessLatencyMs: 0, socksLatencyMs: 0, version: 1 },
  ] as ProxyGroupPayload[]
  const wrapper = mount(PoolTable, {
    props: { rows: mixedRows, protocol: 'vless', busy: '', standbys, extraFavorites },
  })
  await wrapper.get('[data-replace-active="slot-one"]').trigger('click')
  expect(wrapper.emitted('replace-active')?.[0]).toEqual([mixedRows[1]])
  expect(wrapper.get('[data-standby-cell="slot-one"]').find('[data-standby-manual="slot-one"]').exists()).toBe(true)

  const tbodyRows = wrapper.findAll('tbody tr')
  expect(tbodyRows).toHaveLength(3)
  expect(tbodyRows[0].attributes('data-favorite-row-id')).toBe('fav_online_1')
  expect(tbodyRows[0].text()).toContain('出口位 3 使用中')
  expect(tbodyRows[1].attributes('data-favorite-row-id')).toBe('fav_offline_1')
  expect(tbodyRows[1].text()).toContain('暂离线')
  expect(tbodyRows[2].attributes('data-row-id')).toBe('cand-normal')

  // Candidate row supports single-node speedtest button
  await wrapper.get('[data-speedtest="cand-normal"]').trigger('click')
  expect(wrapper.emitted('speedtest')?.[0]).toEqual([mixedRows[2]])
})
