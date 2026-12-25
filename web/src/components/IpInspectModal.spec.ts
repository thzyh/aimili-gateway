import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import IpInspectModal from './IpInspectModal.vue'
import { v2Api } from '../api/v2'

describe('IpInspectModal', () => {
  it('renders 5-source cross-verified IP report, divergence warning, and external review links', async () => {
    const spy = vi.spyOn(v2Api, 'inspectIP').mockResolvedValue({
      ip: '221.29.9.12',
      consensus_country: '日本',
      consensus_country_code: 'JP',
      consensus_region: 'Tokyo',
      consensus_city: 'Tokyo',
      geo_consistent: false,
      geo_divergence_note: '各库国家一致（日本），但城市定位有差异：Minato / Tokyo',
      isp: 'SoftBank Corp.',
      asn: 'AS17676 SoftBank Corp.',
      hostname: 'softbank221029009012.bbtec.net',
      network_type: 'residential',
      network_type_label: '住宅家宽',
      composite_risk_score: 33,
      risk_level: 'medium',
      risk_level_label: '中风险 · 含代理历史或波动',
      proxy_hits: 1,
      datacenter_hits: 0,
      sources_total: 5,
      sources_ok: 5,
      sources: [
        {
          source: 'ip-api.com',
          ok: true,
          latency_ms: 4,
          country: '日本',
          country_code: 'JP',
          region: '东京都',
          city: 'Minato',
          is_proxy: false,
          is_datacenter: false,
        },
        {
          source: 'proxycheck.io',
          ok: true,
          latency_ms: 62,
          country: 'Japan',
          country_code: 'JP',
          region: 'Tokyo',
          city: 'Tokyo',
          risk_score: 66,
          is_proxy: true,
          proxy_type: 'Shadowsocks',
          used_api_key: true,
          key_label: '备号 (back••••2222)',
          quota_remaining: 888,
          quota_limit: 1000,
          quota_period: 'daily',
          quota_exact: true,
          rotated_from_exhausted: true,
        },
        {
          source: 'ipquery.io',
          ok: true,
          latency_ms: 320,
          country: 'Japan',
          country_code: 'JP',
          city: 'Tokyo',
          risk_score: 0,
          is_proxy: false,
          is_datacenter: false,
        },
      ],
      ping0_url: 'https://ping0.cc/ip/221.29.9.12',
      scamalytics_url: 'https://scamalytics.com/ip/221.29.9.12',
      cached: false,
      checked_at: '2026-12-25T03:00:00Z',
    })

    const wrapper = mount(IpInspectModal, {
      props: {
        initialIp: '221.29.9.12',
        initialLabel: '出口 1',
      },
    })
    await flushPromises()

    expect(spy).toHaveBeenCalledWith('221.29.9.12', false)
    const text = wrapper.text()
    expect(text).toContain('多源代理 IP 深度体检')
    expect(text).toContain('住宅家宽')
    expect(text).toContain('33')
    expect(text).toContain('各库国家一致（日本），但城市定位有差异：港区 / 东京')
    expect(text).toContain('ProxyCheck 风控库')
    expect(text).toContain('66 / 100')
    expect(text).toContain('API Key')
    expect(text).toContain('备号 (back••••2222)')
    expect(text).toContain('已自动轮换')
    expect(text).toContain('剩余 888 / 1000（今日 · 实时）')
    expect(text).toContain('免 Key 公开源')
    expect(text).toContain('仅标定属性')
    expect(text).toContain('ping0.cc 复核')
    expect(text).not.toContain('undefined')
    expect(text).not.toContain('NaN')
    expect(text).not.toContain('Invalid Date')
  })
})
