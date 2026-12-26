import { describe, expect, it, vi } from 'vitest'
import { nextTick, reactive } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { createRouter, createMemoryHistory } from 'vue-router'
import SettingsView from './SettingsView.vue'
import { humanizeErrorMessage, v2Api } from '../api/v2'

const mockState = reactive({
  overview: {
    host: {
      available: true,
      mem_total_mib: 458,
      mem_available_mib: 320,
      mem_used_mib: 138,
      swap_total_mib: 512,
      swap_used_mib: 0,
      process_rss_mib: 46.5,
      process_swap_mib: 0,
      heap_inuse_mib: 12.1,
      goroutines: 82,
      load1: 0.05,
      uptime_seconds: 3600,
    },
    router: {
      standby_mode: 'shared' as const,
      shared_standby_size: 2,
      active_slot_count: 4,
      slots: [],
      shared_standbys: [],
      draining_count: 0,
      updated_at: '2026-12-25T01:00:00Z',
    },
    inbound_by_slot: {},
    candidate_stats: { total: 72, capacity: 100, residential: 60, favorites: 0, verified_l2: 8 },
    has_acme: true,
    domain: 'gw.example.com',
    timestamp: '2026-12-25T01:00:00Z',
  },
  subInfo: {
    public_host: '203.0.113.10',
    domain: 'gw.example.com',
    has_acme: true,
    cf_enabled: false,
    cf_domain: 'fast.example.com',
    cf_clean_ip: '',
    hy2_up_mbps: 100,
    hy2_down_mbps: 100,
    urls: { v2ray: '', clash: '', shadowrocket: '' },
    node_count: 4,
  },
  notices: [],
})

vi.mock('../composables/useGateway', () => ({
  useGateway: () => ({
    state: mockState,
    loadAll: vi.fn(),
    pushNotice: vi.fn(),
    recordOverview: vi.fn(),
    dismissNotice: vi.fn(),
    logout: vi.fn(),
  }),
}))

describe('SettingsView Cloudflare Preferred IP Picker', () => {
  it('queries official CF preferred IPs, switches ISP/domain tabs, and fills input', async () => {
    vi.spyOn(v2Api, 'getRecovery').mockResolvedValue({
      max_session_age_min: 45,
      healthy_interval_sec: 90,
      degraded_interval_sec: 20,
      fail_threshold: 2,
      cooldown_base_min: 15,
    })
    vi.spyOn(v2Api, 'me').mockResolvedValue({
      username: 'admin',
      using_initial_password: true,
    })
    const sessionsSpy = vi.spyOn(v2Api, 'sessions').mockResolvedValue({
      current_session_id: 10,
      sessions: [
        {
          id: 10,
          is_current: true,
          device_label: 'Windows · Chrome',
          client_ip: '203.0.113.10',
          created_at: '2026-12-26T01:00:00Z',
          last_active_at: '2026-12-26T05:00:00Z',
          expires_at: '2027-01-02T01:00:00Z',
        },
        {
          id: 11,
          is_current: false,
          device_label: 'iPhone · Safari',
          client_ip: '198.51.100.22',
          created_at: '2026-12-25T10:00:00Z',
          last_active_at: '2026-12-26T04:00:00Z',
          expires_at: '2027-01-01T10:00:00Z',
        },
      ],
    })
    const revokeSpy = vi.spyOn(v2Api, 'revokeSession').mockResolvedValue({
      status: 'ok',
      revoked_id: 11,
    })
    vi.spyOn(v2Api, 'updatesStatus').mockResolvedValue({
      current_version: 'v2.3.7',
      current_commit: 'abc1234',
      build_time: '2026-12-25T01:30:00Z',
      repo: 'thzyh/aimili-gateway',
      has_token: false,
      binary_path: '/opt/aimili-gateway/bin/aimili-gateway-v2',
      writable: true,
      checking: false,
      updating: false,
      has_update: false,
      has_checksum: true,
      can_rollback: false,
    })
    vi.spyOn(v2Api, 'getIPKeys').mockResolvedValue({
      configured_count: 1,
      total_keys: 2,
      providers: [
        {
          provider: 'ipapi_is',
          name: 'ipapi.is',
          quota_limit: 1000,
          quota_period: 'daily',
          free_note: '1,000 次/天 · 解锁第 4 个独立风险分',
          requires_username: false,
          register_url: 'https://ipapi.is/',
          total_keys: 2,
          active_keys: 1,
          exhausted_keys: 1,
          invalid_keys: 0,
          total_remaining: 888,
          total_quota: 1000,
          keys: [
            {
              id: 'ipk_1',
              provider: 'ipapi_is',
              label: 'Key 1',
              masked_key: 'exha••••1111',
              quota_limit: 1000,
              quota_period: 'daily',
              used_count: 1000,
              remaining: 0,
              quota_exact: true,
              last_status: 'exhausted',
              last_error: '今日查询额度已耗尽',
              created_at: '2026-12-25T00:00:00Z',
            },
            {
              id: 'ipk_2',
              provider: 'ipapi_is',
              label: 'Key 2',
              masked_key: 'back••••2222',
              quota_limit: 1000,
              quota_period: 'daily',
              used_count: 112,
              remaining: 888,
              quota_exact: true,
              last_status: 'valid',
              created_at: '2026-12-25T00:01:00Z',
            },
          ],
        },
      ],
    })
    const testSpy = vi.spyOn(v2Api, 'testIPKey').mockResolvedValue({
      ok: true,
      status: 'valid',
      message: 'Key 有效！剩余 999 / 1000 次（今日，服务商实时返回）',
      latency_ms: 82,
      remaining: 999,
      quota_limit: 1000,
      quota_period: 'daily',
      quota_exact: true,
      sample_summary: '探测 1.1.1.1：AU · 风险分 0',
    })
    const addSpy = vi.spyOn(v2Api, 'addIPKeys').mockResolvedValue({
      configured_count: 1,
      total_keys: 3,
      added: 1,
      skipped: 0,
      providers: [],
    })
    const cfSpy = vi.spyOn(v2Api, 'cfPreferredIPs').mockResolvedValue({
      items: [
        {
          address: '104.18.45.170',
          kind: 'ip',
          isp: 'speed',
          isp_label: '三网测速榜',
          source: 'ip.164746.xyz',
          metric: '77.50 MB/s',
          note: '国内探针实测速率 77.50 MB/s',
          official_verified: true,
          precheck_ok: true,
          precheck_rtt_ms: 48,
        },
        {
          address: '172.66.0.172',
          kind: 'ip',
          isp: 'ct',
          isp_label: '电信',
          source: '090227/电信',
          note: '国内电信探针优选',
          official_verified: true,
          precheck_ok: true,
          precheck_rtt_ms: 52,
        },
      ],
      domains: [
        {
          address: 'cf.090227.xyz',
          kind: 'domain',
          isp: 'domain',
          isp_label: '优选域名',
          source: '090227 自动优选域名',
          metric: '104.21.71.249 等 2 个官方 IP',
          note: '三网自动轮换官方边缘 IP，无需手动维护',
          official_verified: true,
          precheck_ok: true,
          precheck_rtt_ms: 41,
        },
      ],
      total_returned: 2,
      filtered_non_cf: 2,
      filtered_1034: 5,
      precheck_domain: 'fast.example.com',
      precheck_performed: true,
      sources_ok: ['ip.164746.xyz', '090227/电信'],
      cidr_count: 15,
      cached: false,
      fetched_at: '2026-12-25T01:35:00Z',
    })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', component: { template: '<div />' } },
        { path: '/socks5h', component: { template: '<div />' } },
        { path: '/settings', component: SettingsView },
      ],
    })
    await router.push('/settings')
    await router.isReady()

    const wrapper = mount(SettingsView, {
      global: { plugins: [router] },
    })
    await flushPromises()

    // 验证已移除“原生 HTTPS 域名与订阅出口”及“更新源仓库与私有仓库 Token 配置”
    expect(wrapper.text()).not.toContain('原生 HTTPS 域名与订阅出口')
    expect(wrapper.text()).not.toContain('更新源仓库与私有仓库 Token 配置')

    // 验证初始密码提醒与活跃登录设备管理渲染与单设备强制下线闭环
    expect(sessionsSpy).toHaveBeenCalled()
    expect(wrapper.text()).toContain('initial-admin.txt')
    expect(wrapper.text()).toContain('活跃登录设备管理')
    expect(wrapper.text()).toContain('Windows · Chrome')
    expect(wrapper.text()).toContain('当前设备')
    expect(wrapper.text()).toContain('iPhone · Safari')
    expect(wrapper.text()).toContain('198.51.100.22')
    const kickBtn = wrapper.findAll('button').find((b) => b.text().trim() === '强制下线')
    expect(kickBtn).toBeTruthy()
    await kickBtn!.trigger('click')
    await flushPromises()
    expect(revokeSpy).toHaveBeenCalledWith(11)
    expect(wrapper.text()).not.toContain('iPhone · Safari')

    // 验证候选节点池容量上限从 overview.candidate_stats.capacity 正确回显为 100
    const numberInputs = wrapper.findAll('input[type="number"]')
    const poolCapInput = numberInputs.find((inp) => inp.attributes('min') === '16' && inp.attributes('max') === '200')
    expect(poolCapInput).toBeTruthy()
    expect((poolCapInput!.element as HTMLInputElement).value).toBe('100')

    const queryBtn = wrapper.findAll('button').find((b) => b.text().includes('自动查询优选'))
    expect(queryBtn).toBeTruthy()
    await queryBtn!.trigger('click')
    await flushPromises()

    expect(cfSpy).toHaveBeenCalledWith('all', false, 'fast.example.com')
    expect(wrapper.text()).toContain('104.18.45.170')
    expect(wrapper.text()).toContain('已对 fast.example.com 完成防 1034 实时预检')
    expect(wrapper.text()).toContain('已拦截 5 个 CF 1034 受限 IP')
    expect(wrapper.text()).toContain('防1034通过')
    expect(wrapper.text()).toContain('已自动拦截 2 个非官方第三方反代 IP')
    expect(wrapper.text()).not.toContain('undefined')
    expect(wrapper.text()).not.toContain('NaN')

    // 切换到「优选域名（免维护）」Tab 并一键填入
    const domainTab = wrapper.findAll('button').find((b) => b.text().includes('优选域名（免维护）'))
    expect(domainTab).toBeTruthy()
    await domainTab!.trigger('click')
    expect(wrapper.text()).toContain('cf.090227.xyz')

    const fillBtn = wrapper.findAll('button').find((b) => b.text().trim() === '填入')
    expect(fillBtn).toBeTruthy()
    await fillBtn!.trigger('click')

    const ipInput = wrapper.find('input[placeholder*="cf.090227.xyz"]')
    expect((ipInput.element as HTMLInputElement).value).toBe('cf.090227.xyz')

    // 模拟 3 秒后 SSE 推送新 overview 快照，确认未保存的输入不会被重置清空
    const domainInput = wrapper.find('input[placeholder*="cdn.example.com"]')
    await domainInput.setValue('cdn.example.com')
    mockState.overview = {
      ...mockState.overview,
      timestamp: '2026-12-25T01:00:03Z',
    }
    await nextTick()
    expect((ipInput.element as HTMLInputElement).value).toBe('cf.090227.xyz')
    expect((domainInput.element as HTMLInputElement).value).toBe('cdn.example.com')

    // 展开「IP 情报 API Key 配置」，测试草稿 Key 有效性与多 Key 添加
    const ipKeyToggle = wrapper.findAll('button').find((b) => b.text().includes('IP 情报 API Key 配置'))
    expect(ipKeyToggle).toBeTruthy()
    await ipKeyToggle!.trigger('click')
    await nextTick()

    expect(wrapper.text()).toContain('exha••••1111')
    expect(wrapper.text()).toContain('已耗尽')
    expect(wrapper.text()).toContain('剩余 888 / 1000（今日 · 实时）')

    const keyInput = wrapper.find('input[placeholder*="ipapi.is"]')
    await keyInput.setValue('new-valid-key-3333')
    const testKeyBtn = wrapper.findAll('button').find((b) => b.text().trim() === '测试 Key')
    expect(testKeyBtn).toBeTruthy()
    await testKeyBtn!.trigger('click')
    await flushPromises()
    expect(testSpy).toHaveBeenCalledWith({
      provider: 'ipapi_is',
      username: '',
      api_key: 'new-valid-key-3333',
    })
    expect(wrapper.text()).toContain('Key 有效！剩余 999 / 1000 次')

    const addKeyBtn = wrapper.findAll('button').find((b) => b.text().trim() === '添加到 Key 池')
    expect(addKeyBtn).toBeTruthy()
    await addKeyBtn!.trigger('click')
    await flushPromises()
    expect(addSpy).toHaveBeenCalledWith({
      provider: 'ipapi_is',
      keys: [{ username: '', api_key: 'new-valid-key-3333' }],
    })
  })

  it('translates browser native English fetch/network errors into Simplified Chinese', () => {
    expect(humanizeErrorMessage('Failed to fetch')).toContain('无法连接网关服务')
    expect(humanizeErrorMessage('NetworkError when attempting to fetch resource.')).toContain('无法连接网关服务')
    expect(humanizeErrorMessage('The user aborted a request')).toContain('请求超时')
    expect(humanizeErrorMessage('保存加速配置失败')).toBe('保存加速配置失败')
  })
})
