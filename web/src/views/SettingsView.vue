<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import {
  Check,
  ChevronDown,
  ChevronRight,
  CloudDownload,
  ExternalLink,
  Eye,
  EyeOff,
  FlaskConical,
  Lock,
  LogOut,
  Monitor,
  Plus,
  RefreshCw,
  RotateCcw,
  Save,
  Server,
  ShieldCheck,
  SlidersHorizontal,
  Smartphone,
  Sparkles,
  Trash2,
  X,
} from 'lucide-vue-next'
import CyberShell from '../components/CyberShell.vue'
import { useGateway } from '../composables/useGateway'
import {
  humanizeError,
  v2Api,
  type ActiveSessionItem,
  type CFPreferredItem,
  type CFPreferredResponse,
  type IPIntelKeyView,
  type IPKeysPoolResponse,
  type IPKeyTestResult,
  type IPProviderPoolView,
  type RecoveryPolicyPayload,
  type UpdateStatusPayload,
} from '../api/v2'

const route = useRoute()
const { state, loadAll, pushNotice, recordOverview } = useGateway()

const slotCount = ref(4)
const standbyMode = ref<'shared' | 'dedicated'>('shared')
const sharedStandbySize = ref(2)
const poolCapacity = ref(72)
const savingRouter = ref(false)

// Cloudflare CDN 优选 IP 加速与 Hysteria2 带宽调优
const cfEnabled = ref(false)
const cfDomain = ref('')
const cfCleanIP = ref('')
const hy2UpMbps = ref(100)
const hy2DownMbps = ref(100)
const savingAccel = ref(false)

// Cloudflare 自动优选查询面板
type CFPreferredTab = 'speed' | 'ct' | 'cu' | 'cmcc' | 'domain' | 'all'
const showCFPicker = ref(false)
const loadingCFPreferred = ref(false)
const cfPreferredError = ref('')
const cfPreferredData = ref<CFPreferredResponse | null>(null)
const cfPreferredTab = ref<CFPreferredTab>('speed')

const cfTabCounts = computed(() => {
  const items = cfPreferredData.value?.items ?? []
  const domains = cfPreferredData.value?.domains ?? []
  return {
    speed: items.filter((i) => i.isp === 'speed').length,
    ct: items.filter((i) => i.isp === 'ct').length,
    cu: items.filter((i) => i.isp === 'cu').length,
    cmcc: items.filter((i) => i.isp === 'cmcc').length,
    domain: domains.length,
    all: items.length,
  }
})

const cfVisibleEntries = computed<CFPreferredItem[]>(() => {
  const data = cfPreferredData.value
  if (!data) return []
  if (cfPreferredTab.value === 'domain') return data.domains ?? []
  if (cfPreferredTab.value === 'all') return data.items ?? []
  return (data.items ?? []).filter((i) => i.isp === cfPreferredTab.value)
})

const cfFetchedTimeLabel = computed(() => {
  const raw = cfPreferredData.value?.fetched_at
  if (!raw) return '—'
  const dt = new Date(raw)
  if (Number.isNaN(dt.getTime())) return '—'
  return dt.toLocaleTimeString('zh-CN', { hour12: false })
})

async function fetchCFPreferred(forceRefresh = false) {
  showCFPicker.value = true
  loadingCFPreferred.value = true
  cfPreferredError.value = ''
  try {
    const res = await v2Api.cfPreferredIPs('all', forceRefresh, cfDomain.value.trim())
    cfPreferredData.value = res
    // 如果当前默认 Tab 恰好为空，自动切到有数据的首个 Tab
    if (cfVisibleEntries.value.length === 0) {
      const order: CFPreferredTab[] = ['speed', 'ct', 'cu', 'cmcc', 'domain', 'all']
      const firstNonEmpty = order.find((t) => cfTabCounts.value[t] > 0)
      if (firstNonEmpty) cfPreferredTab.value = firstNonEmpty
    }
    if ((res.items?.length ?? 0) === 0 && (res.domains?.length ?? 0) === 0) {
      cfPreferredError.value = res.precheck_performed
        ? '未筛选出通过防 1034 预检的 Cloudflare 优选地址，请稍后刷新重试或手动填写'
        : '暂未从上游拉取到可用的 Cloudflare 官方优选地址，请稍后重试或手动填写'
    }
  } catch (err) {
    cfPreferredError.value = humanizeError(err, '自动查询 Cloudflare 优选 IP 失败')
  } finally {
    loadingCFPreferred.value = false
  }
}

function toggleCFPicker() {
  if (showCFPicker.value && cfPreferredData.value) {
    showCFPicker.value = false
    return
  }
  if (!cfPreferredData.value) {
    void fetchCFPreferred(false)
  } else {
    showCFPicker.value = true
  }
}

function applyCFPreferredItem(item: CFPreferredItem) {
  cfCleanIP.value = item.address
  pushNotice(
    'success',
    `已填入${item.isp_label}优选地址 ${item.address}，点击「保存加速配置并更新订阅」即可生效`,
  )
}

function ispBadgeClass(isp: string): string {
  switch (isp) {
    case 'ct':
      return 'border-[#00F0FF]/35 bg-[#00F0FF]/12 text-[#00F0FF]'
    case 'cu':
      return 'border-[#FFB84D]/35 bg-[#FFB84D]/12 text-[#FFB84D]'
    case 'cmcc':
      return 'border-[#A78BFA]/35 bg-[#A78BFA]/12 text-[#C4B5FD]'
    case 'domain':
      return 'border-[#00FF9D]/40 bg-[#00FF9D]/14 text-[#00FF9D]'
    default:
      return 'border-[#38BDF8]/35 bg-[#38BDF8]/12 text-[#7DD3FC]'
  }
}

// 修改管理员密码 & 活跃登录设备管理
const curPass = ref('')
const newPass = ref('')
const confirmPass = ref('')
const showPassFields = ref(false)
const savingPass = ref(false)
const usingInitialPassword = ref(false)

const activeSessions = ref<ActiveSessionItem[]>([])
const loadingSessions = ref(false)
const revokingSessionId = ref<number | null>(null)
const revokingOtherSessions = ref(false)

const otherSessionsCount = computed(() => activeSessions.value.filter((s) => !s.is_current).length)

function formatSessionTime(raw?: string): string {
  if (!raw) return '—'
  const dt = new Date(raw)
  if (Number.isNaN(dt.getTime())) return '—'
  return dt.toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false,
  })
}

function isMobileDeviceLabel(label: string): boolean {
  return /iPhone|iPad|Android/i.test(label)
}

async function fetchActiveSessions(silent = true) {
  loadingSessions.value = true
  try {
    const res = await v2Api.sessions()
    activeSessions.value = res.sessions ?? []
  } catch (err) {
    if (!silent) {
      pushNotice('error', humanizeError(err, '刷新活跃登录设备失败'))
    }
  } finally {
    loadingSessions.value = false
  }
}

async function revokeSingleSession(item: ActiveSessionItem) {
  if (item.is_current) return
  revokingSessionId.value = item.id
  try {
    await v2Api.revokeSession(item.id)
    activeSessions.value = activeSessions.value.filter((s) => s.id !== item.id)
    pushNotice('success', `已强制下线设备：${item.device_label}（${item.client_ip || '未知 IP'}）`)
  } catch (err) {
    pushNotice('error', humanizeError(err, '下线设备失败'))
  } finally {
    revokingSessionId.value = null
  }
}

async function revokeAllOtherSessions() {
  if (otherSessionsCount.value === 0) return
  revokingOtherSessions.value = true
  try {
    const res = await v2Api.revokeOtherSessions()
    await fetchActiveSessions(true)
    pushNotice('success', `已下线其他 ${res.revoked ?? 0} 台登录设备，仅保留当前设备在线`)
  } catch (err) {
    pushNotice('error', humanizeError(err, '批量下线其他设备失败'))
  } finally {
    revokingOtherSessions.value = false
  }
}

// 检查更新与在线升级
const updStatus = ref<UpdateStatusPayload | null>(null)
const checkingUpd = ref(false)
const applyingUpd = ref(false)

// 可选：IP 情报 API Key 多 Key 池配置（默认折叠，支持多 Key 自动轮换 + 在线测试）
const showIPKeys = ref(false)
const showIPKeyPlain = ref(false)
const ipKeysPool = ref<IPKeysPoolResponse | null>(null)
const draftKeyInputs = ref<Record<string, string>>({
  ipapi_is: '',
  proxycheck: '',
  scamalytics: '',
  ip2location: '',
})
const draftUserInputs = ref<Record<string, string>>({
  scamalytics: '',
})
const draftTestResults = ref<Record<string, IPKeyTestResult | null>>({})
const savedKeyTestResults = ref<Record<string, IPKeyTestResult | null>>({})
const testingDraftProvider = ref('')
const testingSavedKeyId = ref('')
const addingProvider = ref('')
const deletingKeyId = ref('')

// 高级恢复、防老化与流量配额策略（默认折叠；由主面板「配额」入口跳转时自动展开）
const showAdvanced = ref(route.query.section === 'quota')
const recovery = ref<RecoveryPolicyPayload>({
  max_session_age_min: 45,
  healthy_interval_sec: 90,
  degraded_interval_sec: 20,
  fail_threshold: 2,
  cooldown_base_min: 15,
  max_idle_noise_kbps: 35,
  traffic_quota_gb: 500,
  traffic_billing_mode: 'bidirectional',
  traffic_reset_day: 1,
  vps_api_provider: '',
  vps_api_username: '',
  vps_api_public_key: '',
  vps_api_private_key_configured: false,
  vps_api_private_key_masked: '',
  vps_api_server_id: '',
})
const vpsApiPrivateKeyDraft = ref('')
const testingOfficialTraffic = ref(false)
const officialTrafficTestResult = ref<import('../api/v2').OfficialTrafficSummary | null>(null)
const savingRecovery = ref(false)

const routerHydrated = ref(false)
const subHydrated = ref(false)

function syncRouterFromState(force = false) {
  const r = state.overview?.router
  if (!r || (!force && routerHydrated.value)) return
  slotCount.value = r.active_slot_count || 4
  standbyMode.value = r.standby_mode || 'shared'
  sharedStandbySize.value = r.shared_standby_size || 2
  const cap = state.overview?.candidate_stats?.capacity
  if (typeof cap === 'number' && Number.isFinite(cap) && cap >= 16) {
    poolCapacity.value = cap
  }
  routerHydrated.value = true
}

function syncSubFromState(force = false) {
  if (!state.subInfo || (!force && subHydrated.value)) return
  cfEnabled.value = Boolean(state.subInfo.cf_enabled)
  cfDomain.value = state.subInfo.cf_domain || ''
  cfCleanIP.value = state.subInfo.cf_clean_ip || ''
  hy2UpMbps.value = state.subInfo.hy2_up_mbps || 100
  hy2DownMbps.value = state.subInfo.hy2_down_mbps || 100
  subHydrated.value = true
}

watch(() => state.overview, () => syncRouterFromState(false), { immediate: true })
watch(() => state.subInfo, () => syncSubFromState(false), { immediate: true })

onMounted(async () => {
  if (!state.overview) {
    await loadAll()
  }
  syncRouterFromState(false)
  syncSubFromState(false)
  const [rec, upd, ipk, meInfo, sessResp] = await Promise.all([
    v2Api.getRecovery().catch(() => null),
    v2Api.updatesStatus().catch(() => null),
    v2Api.getIPKeys().catch(() => null),
    v2Api.me().catch(() => null),
    v2Api.sessions().catch(() => null),
  ])
  if (rec) {
    recovery.value = {
      ...recovery.value,
      ...rec,
      max_idle_noise_kbps: rec.max_idle_noise_kbps ?? 35,
      traffic_quota_gb: rec.traffic_quota_gb ?? 500,
      traffic_billing_mode: rec.traffic_billing_mode ?? 'bidirectional',
      traffic_reset_day: rec.traffic_reset_day ?? 1,
      vps_api_provider: rec.vps_api_provider ?? '',
      vps_api_username: rec.vps_api_username ?? '',
      vps_api_public_key: rec.vps_api_public_key ?? '',
      vps_api_private_key_configured: Boolean(rec.vps_api_private_key_configured),
      vps_api_private_key_masked: rec.vps_api_private_key_masked ?? '',
      vps_api_server_id: rec.vps_api_server_id ?? '',
    }
  }
  if (upd) {
    updStatus.value = upd
  }
  if (ipk) {
    ipKeysPool.value = ipk
  }
  if (meInfo) {
    usingInitialPassword.value = Boolean(meInfo.using_initial_password)
  }
  if (sessResp) {
    activeSessions.value = sessResp.sessions ?? []
  }
})

function splitBatchKeys(raw: string): string[] {
  return raw
    .split(/[\r\n,;]+/)
    .map((s) => s.trim())
    .filter(Boolean)
}

function ipKeyPeriodLabel(period?: string): string {
  return period === 'monthly' ? '本月' : '今日'
}

function ipKeyStatusMeta(status: string): { label: string; cls: string } {
  switch (status) {
    case 'valid':
      return {
        label: '有效',
        cls: 'border-[#00FF9D]/40 bg-[#00FF9D]/12 text-[#00FF9D]',
      }
    case 'exhausted':
      return {
        label: '已耗尽',
        cls: 'border-[#FFB84D]/45 bg-[#FFB84D]/15 text-[#FFB84D]',
      }
    case 'invalid':
      return {
        label: '无效',
        cls: 'border-[#FF4D7D]/45 bg-[#FF4D7D]/15 text-[#FF85A5]',
      }
    default:
      return {
        label: '未测试',
        cls: 'border-[#00F0FF]/25 bg-[#071124] text-[#8EA9C9]',
      }
  }
}

function testResultBannerClass(res: IPKeyTestResult): string {
  if (res.ok) return 'border-[#00FF9D]/35 bg-[#00FF9D]/10 text-[#A7F3D0]'
  if (res.status === 'exhausted') return 'border-[#FFB84D]/40 bg-[#FFB84D]/12 text-[#FDE68A]'
  return 'border-[#FF4D7D]/40 bg-[#FF4D7D]/12 text-[#FECDD3]'
}

async function testDraftIPKey(pv: IPProviderPoolView) {
  const keys = splitBatchKeys(draftKeyInputs.value[pv.provider] ?? '')
  const firstKey = keys[0] ?? ''
  const username = (draftUserInputs.value[pv.provider] ?? '').trim()
  if (!firstKey) {
    pushNotice('error', `请先在 ${pv.name} 输入框中粘贴要测试的 API Key`)
    return
  }
  if (pv.requires_username && !username) {
    pushNotice('error', `${pv.name} 需要同时填写 API 用户名与 API Key`)
    return
  }
  testingDraftProvider.value = pv.provider
  draftTestResults.value[pv.provider] = null
  try {
    const res = await v2Api.testIPKey({
      provider: pv.provider,
      username: pv.requires_username ? username : '',
      api_key: firstKey,
    })
    draftTestResults.value[pv.provider] = res
    pushNotice(res.ok ? 'success' : 'error', `${pv.name}：${res.message}`)
  } catch (err) {
    const msg = humanizeError(err, `测试 ${pv.name} API Key 失败`)
    draftTestResults.value[pv.provider] = {
      ok: false,
      status: 'error',
      message: msg,
      latency_ms: 0,
      quota_limit: pv.quota_limit,
      quota_period: pv.quota_period,
      quota_exact: false,
    }
    pushNotice('error', msg)
  } finally {
    testingDraftProvider.value = ''
  }
}

async function addProviderIPKeys(pv: IPProviderPoolView) {
  const keys = splitBatchKeys(draftKeyInputs.value[pv.provider] ?? '')
  const username = (draftUserInputs.value[pv.provider] ?? '').trim()
  if (keys.length === 0) {
    pushNotice('error', `请至少填写 1 个 ${pv.name} 的 API Key`)
    return
  }
  if (pv.requires_username && !username) {
    pushNotice('error', `${pv.name} 需要同时填写 API 用户名与 API Key`)
    return
  }
  addingProvider.value = pv.provider
  try {
    const res = await v2Api.addIPKeys({
      provider: pv.provider,
      keys: keys.map((apiKey) => ({
        username: pv.requires_username ? username : '',
        api_key: apiKey,
      })),
    })
    ipKeysPool.value = res
    draftKeyInputs.value[pv.provider] = ''
    if (pv.requires_username) {
      draftUserInputs.value[pv.provider] = ''
    }
    draftTestResults.value[pv.provider] = null
    const added = res.added ?? 0
    const skipped = res.skipped ?? 0
    if (added > 0 && skipped > 0) {
      pushNotice('success', `已向 ${pv.name} 添加 ${added} 把 Key（跳过 ${skipped} 把重复），体检缓存已刷新`)
    } else if (added > 0) {
      pushNotice('success', `已向 ${pv.name} 添加 ${added} 把 API Key，超出额度将自动轮换下一把`)
    } else {
      pushNotice('info', `${pv.name} 输入的 Key 已存在于池中，未重复添加`)
    }
  } catch (err) {
    pushNotice('error', humanizeError(err, `添加 ${pv.name} API Key 失败`))
  } finally {
    addingProvider.value = ''
  }
}

async function testSavedIPKey(pv: IPProviderPoolView, keyItem: IPIntelKeyView) {
  testingSavedKeyId.value = keyItem.id
  savedKeyTestResults.value[keyItem.id] = null
  try {
    const res = await v2Api.testIPKey({ key_id: keyItem.id })
    savedKeyTestResults.value[keyItem.id] = res
    ipKeysPool.value = await v2Api.getIPKeys().catch(() => ipKeysPool.value)
    pushNotice(res.ok ? 'success' : 'error', `${pv.name} ${keyItem.label}：${res.message}`)
  } catch (err) {
    pushNotice('error', humanizeError(err, `测试 ${pv.name} ${keyItem.label} 失败`))
  } finally {
    testingSavedKeyId.value = ''
  }
}

async function removeSavedIPKey(pv: IPProviderPoolView, keyItem: IPIntelKeyView) {
  deletingKeyId.value = keyItem.id
  try {
    const res = await v2Api.deleteIPKey(keyItem.id)
    ipKeysPool.value = res
    delete savedKeyTestResults.value[keyItem.id]
    pushNotice('success', `已删除 ${pv.name} 的 ${keyItem.label}，体检缓存已刷新`)
  } catch (err) {
    pushNotice('error', humanizeError(err, `删除 ${pv.name} API Key 失败`))
  } finally {
    deletingKeyId.value = ''
  }
}

async function saveRouterSettings() {
  savingRouter.value = true
  try {
    const saved = await v2Api.updateStandbyAndCapacity({
      slot_count: slotCount.value,
      standby_mode: standbyMode.value,
      shared_standby_size: sharedStandbySize.value,
      pool_capacity: poolCapacity.value,
    })
    if (typeof saved.pool_capacity === 'number' && saved.pool_capacity >= 16) {
      poolCapacity.value = saved.pool_capacity
    }
    recordOverview(await v2Api.overview())
    syncRouterFromState(true)
    state.subInfo = await v2Api.subscriptionInfo().catch(() => state.subInfo)
    pushNotice('success', '出口容量与热备策略已保存并即时生效')
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '保存路由设置失败')
  } finally {
    savingRouter.value = false
  }
}

async function saveAccelSettings() {
  if (cfEnabled.value && !cfDomain.value.trim()) {
    pushNotice('error', '启用 Cloudflare CDN 加速时，请填写已开启橙云的域名')
    return
  }
  savingAccel.value = true
  try {
    await v2Api.updateSubscriptionSettings({
      cf_enabled: cfEnabled.value,
      cf_domain: cfDomain.value.trim(),
      cf_clean_ip: cfCleanIP.value.trim(),
      hy2_up_mbps: hy2UpMbps.value,
      hy2_down_mbps: hy2DownMbps.value,
    })
    state.subInfo = await v2Api.subscriptionInfo()
    cfEnabled.value = Boolean(state.subInfo.cf_enabled)
    cfDomain.value = state.subInfo.cf_domain || ''
    cfCleanIP.value = state.subInfo.cf_clean_ip || ''
    hy2UpMbps.value = state.subInfo.hy2_up_mbps || 100
    hy2DownMbps.value = state.subInfo.hy2_down_mbps || 100
    pushNotice(
      'success',
      cfEnabled.value
        ? 'Cloudflare 优选 IP 与 Hysteria2 加速参数已生效，请更新客户端订阅获取「CF优选」节点'
        : '加速参数已保存并即时生效',
    )
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '保存加速配置失败')
  } finally {
    savingAccel.value = false
  }
}

async function submitChangePassword() {
  if (!curPass.value || !newPass.value) {
    pushNotice('error', '请填写当前密码与新密码')
    return
  }
  if (newPass.value.length < 8) {
    pushNotice('error', '新密码长度不能少于 8 位')
    return
  }
  if (newPass.value !== confirmPass.value) {
    pushNotice('error', '两次输入的新密码不一致')
    return
  }
  savingPass.value = true
  try {
    await v2Api.changePassword(curPass.value, newPass.value)
    curPass.value = ''
    newPass.value = ''
    confirmPass.value = ''
    usingInitialPassword.value = false
    await fetchActiveSessions(true)
    pushNotice('success', '管理员密码已修改，初始密码备份已清理且其他终端会话已失效')
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '修改密码失败')
  } finally {
    savingPass.value = false
  }
}

async function handleCheckUpdates() {
  checkingUpd.value = true
  try {
    const res = await v2Api.checkUpdates()
    updStatus.value = res
    if (res.last_error) {
      pushNotice('info', res.last_error)
    } else if (res.has_update) {
      pushNotice('success', `发现新版本 ${res.latest_version}，可点击「立即在线升级」`)
    } else {
      pushNotice('success', `当前已是最新版本 ${res.current_version}`)
    }
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '检查更新失败')
  } finally {
    checkingUpd.value = false
  }
}

async function handleApplyUpdate() {
  applyingUpd.value = true
  pushNotice('info', '正在下载、校验 SHA256 并冒烟自检新版本，请勿刷新页面…')
  try {
    const res = await v2Api.applyUpdate()
    updStatus.value = res
    pushNotice('success', '新版本已安装，网关将在 2 秒内自动重启，请稍后刷新页面')
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '在线升级失败，当前版本未受影响')
  } finally {
    applyingUpd.value = false
  }
}

async function handleRollbackUpdate() {
  applyingUpd.value = true
  try {
    const res = await v2Api.rollbackUpdate()
    updStatus.value = res
    pushNotice('success', '已回滚至上一版本，网关即将自动重启生效')
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '回滚失败')
  } finally {
    applyingUpd.value = false
  }
}

async function handleTestOfficialTraffic() {
  if (!recovery.value.vps_api_provider) {
    pushNotice('error', '请先选择 VPS 官方流量 API 厂商（如 Evoxt）')
    return
  }
  testingOfficialTraffic.value = true
  officialTrafficTestResult.value = null
  try {
    const res = await v2Api.testOfficialTraffic({
      vps_api_provider: recovery.value.vps_api_provider,
      vps_api_username: (recovery.value.vps_api_username || '').trim(),
      vps_api_public_key: (recovery.value.vps_api_public_key || '').trim(),
      vps_api_private_key: vpsApiPrivateKeyDraft.value.trim(),
      vps_api_server_id: (recovery.value.vps_api_server_id || '').trim(),
    })
    officialTrafficTestResult.value = res
    if (res.available) {
      pushNotice('success', `官方 API 连通成功：已用 ${res.used_gb} GB / 总配额 ${res.quota_gb} GB`)
    } else {
      pushNotice('error', res.error || '官方流量 API 测试失败')
    }
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '官方流量 API 测试失败')
  } finally {
    testingOfficialTraffic.value = false
  }
}

async function saveRecoveryPolicy() {
  savingRecovery.value = true
  try {
    const payload: RecoveryPolicyPayload = {
      ...recovery.value,
      vps_api_provider: (recovery.value.vps_api_provider || '').trim(),
      vps_api_username: (recovery.value.vps_api_username || '').trim(),
      vps_api_public_key: (recovery.value.vps_api_public_key || '').trim(),
      vps_api_server_id: (recovery.value.vps_api_server_id || '').trim(),
    }
    if (vpsApiPrivateKeyDraft.value.trim()) {
      payload.vps_api_private_key = vpsApiPrivateKeyDraft.value.trim()
    }
    const saved = await v2Api.updateRecovery(payload)
    recovery.value = {
      ...recovery.value,
      ...saved,
      vps_api_provider: saved.vps_api_provider ?? '',
      vps_api_username: saved.vps_api_username ?? '',
      vps_api_public_key: saved.vps_api_public_key ?? '',
      vps_api_private_key_configured: Boolean(saved.vps_api_private_key_configured),
      vps_api_private_key_masked: saved.vps_api_private_key_masked ?? '',
      vps_api_server_id: saved.vps_api_server_id ?? '',
    }
    vpsApiPrivateKeyDraft.value = ''
    recordOverview(await v2Api.overview())
    pushNotice('success', '高级恢复、降噪与 VPS 流量策略已保存并生效')
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '保存高级参数失败')
  } finally {
    savingRecovery.value = false
  }
}
</script>

<template>
  <CyberShell>
    <div class="mx-auto flex max-w-5xl flex-col gap-5">
      <div>
        <h1 class="text-base font-semibold text-[#EAF6FF]">系统设置</h1>
        <p class="mt-0.5 text-xs text-[#8EA9C9]">
          调整出口容量、热备架构、Cloudflare 优选提速、管理员安全密码及单二进制在线更新
        </p>
      </div>

      <!-- 1. 出口容量与热备设置 -->
      <section class="hud-card p-5">
        <div class="mb-4 flex items-center gap-2">
          <Server class="h-4 w-4 text-[#00F0FF]" />
          <h2 class="text-sm font-semibold text-[#EAF6FF]">出口数量与热备模式</h2>
        </div>

        <form class="grid grid-cols-1 gap-4 sm:grid-cols-2" @submit.prevent="saveRouterSettings">
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">活跃出口槽位数（推荐 512 MiB 小机 3～5 条）</span>
            <input
              v-model.number="slotCount"
              type="number"
              min="1"
              max="8"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">热备运行模式</span>
            <select
              v-model="standbyMode"
              class="h-10 cursor-pointer rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            >
              <option value="shared">共享热备池（最省内存，推荐）</option>
              <option value="dedicated">1:1 专属热备（每条出口独立热备）</option>
            </select>
          </label>

          <label v-if="standbyMode === 'shared'" class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">共享热备池预热条数</span>
            <input
              v-model.number="sharedStandbySize"
              type="number"
              min="1"
              max="4"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">候选节点池容量上限</span>
            <input
              v-model.number="poolCapacity"
              type="number"
              min="16"
              max="200"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <div class="sm:col-span-2">
            <button
              type="submit"
              :disabled="savingRouter"
              class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/45 bg-[#00FF9D]/15 px-4 text-xs font-semibold text-[#00FF9D] transition hover:bg-[#00FF9D]/25 disabled:opacity-50"
            >
              <Save class="h-3.5 w-3.5" />
              {{ savingRouter ? '保存中…' : '保存并立即生效' }}
            </button>
          </div>
        </form>
      </section>

      <!-- 2. 高速加速：Cloudflare CDN 优选 IP（VLESS+WS 复用 443）与 Hysteria2 带宽调优 -->
      <section class="hud-card p-5">
        <div class="mb-4 flex flex-wrap items-center justify-between gap-2">
          <div class="flex items-center gap-2">
            <Server class="h-4 w-4 text-[#00FF9D]" />
            <h2 class="text-sm font-semibold text-[#EAF6FF]">Cloudflare CDN 优选 IP 与 Hysteria2 提速</h2>
          </div>
          <label class="inline-flex cursor-pointer items-center gap-2 text-xs">
            <input v-model="cfEnabled" type="checkbox" class="h-4 w-4 accent-[#00FF9D]" />
            <span :class="cfEnabled ? 'font-medium text-[#00FF9D]' : 'text-[#8EA9C9]'">
              {{ cfEnabled ? '已启用 CF 优选节点' : '启用 CF 优选 CDN 节点' }}
            </span>
          </label>
        </div>

        <p class="mb-4 rounded-lg border border-[#00F0FF]/15 bg-[#040814]/60 px-3 py-2 text-[11px] leading-relaxed text-[#8EA9C9]">
          推荐在 Cloudflare 为 VPS IP 单独解析一个橙云子域名（例如 <code class="text-[#EAF6FF]">cdn.你的域名</code>，SSL 模式选「完全 / Full」）。可点击右侧
          <strong class="text-[#00F0FF]">「自动查询优选」</strong>一键获取经 Cloudflare 官方 IP 段校验的国内三网优选 IP 或免维护优选域名（如需针对本机宽带极限调优，也可手填 CloudflareST 实测 IP）。开启后，同一订阅将同时保留原有直连节点并附加
          <strong class="text-[#00FF9D]">VLESS+WS (CF优选)</strong> 节点（共 8 条，同一订阅内自由切换，复用 443 端口且不冲突直连 REALITY / Hysteria2）。
        </p>

        <form class="grid grid-cols-1 gap-4 sm:grid-cols-2" @submit.prevent="saveAccelSettings">
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">Cloudflare 橙云域名（写入 SNI 与 Host）</span>
            <input
              v-model="cfDomain"
              type="text"
              placeholder="例如 cdn.example.com"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <div class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">Cloudflare 优选 IP 或优选域名（留空则直连橙云域名）</span>
            <div class="flex items-center gap-2">
              <input
                v-model="cfCleanIP"
                type="text"
                placeholder="例如 104.18.x.x 或 cf.090227.xyz"
                class="tabular-nums h-10 min-w-0 flex-1 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
              />
              <button
                type="button"
                :disabled="loadingCFPreferred"
                class="inline-flex h-10 shrink-0 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/40 bg-[#00F0FF]/12 px-3 text-xs font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/22 disabled:opacity-50"
                @click="toggleCFPicker"
              >
                <RefreshCw v-if="loadingCFPreferred" class="h-3.5 w-3.5 animate-spin" />
                <Sparkles v-else class="h-3.5 w-3.5" />
                <span>{{ loadingCFPreferred ? '查询中…' : '自动查询优选' }}</span>
              </button>
            </div>
          </div>

          <!-- 自动查询 Cloudflare 优选 IP / 优选域名面板 -->
          <div
            v-if="showCFPicker"
            class="rounded-xl border border-[#00F0FF]/25 bg-[#040814]/85 p-3.5 sm:col-span-2"
          >
            <div class="flex flex-wrap items-center justify-between gap-2 border-b border-[#00F0FF]/12 pb-2.5">
              <div class="flex flex-wrap items-center gap-1.5">
                <button
                  v-for="tab in ([
                    { key: 'speed', label: '三网测速榜' },
                    { key: 'ct', label: '电信' },
                    { key: 'cu', label: '联通' },
                    { key: 'cmcc', label: '移动' },
                    { key: 'domain', label: '优选域名（免维护）' },
                    { key: 'all', label: '全部 IP' },
                  ] as const)"
                  :key="tab.key"
                  type="button"
                  class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border px-2.5 text-[11px] font-medium transition"
                  :class="
                    cfPreferredTab === tab.key
                      ? 'border-[#00F0FF]/55 bg-[#00F0FF]/18 text-[#00F0FF]'
                      : 'border-[#00F0FF]/14 bg-[#071022]/80 text-[#8EA9C9] hover:border-[#00F0FF]/35 hover:text-[#EAF6FF]'
                  "
                  @click="cfPreferredTab = tab.key"
                >
                  <span>{{ tab.label }}</span>
                  <span class="tabular-nums opacity-75">({{ cfTabCounts[tab.key] }})</span>
                </button>
              </div>

              <div class="flex items-center gap-1.5">
                <button
                  type="button"
                  :disabled="loadingCFPreferred"
                  class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border border-[#00F0FF]/25 bg-[#071022]/90 px-2.5 text-[11px] text-[#8EA9C9] transition hover:border-[#00F0FF]/50 hover:text-[#00F0FF] disabled:opacity-50"
                  @click="fetchCFPreferred(true)"
                >
                  <RefreshCw class="h-3 w-3" :class="{ 'animate-spin': loadingCFPreferred }" />
                  <span>刷新</span>
                </button>
                <button
                  type="button"
                  aria-label="关闭优选列表"
                  class="inline-flex h-7 w-7 cursor-pointer items-center justify-center rounded-md border border-[#00F0FF]/20 bg-[#071022]/90 text-[#8EA9C9] transition hover:border-[#00F0FF]/50 hover:text-[#EAF6FF]"
                  @click="showCFPicker = false"
                >
                  <X class="h-3.5 w-3.5" />
                </button>
              </div>
            </div>

            <!-- 官方段校验与防 1034 预检状态栏 -->
            <div
              v-if="cfPreferredData"
              class="mt-2.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] text-[#8EA9C9]"
            >
              <span class="inline-flex items-center gap-1 text-[#00FF9D]">
                <ShieldCheck class="h-3.5 w-3.5" />
                已严格校验 Cloudflare 官方 {{ cfPreferredData.cidr_count }} 个 IPv4 网段
              </span>
              <span
                v-if="cfPreferredData.precheck_performed"
                class="rounded border border-[#00FF9D]/35 bg-[#00FF9D]/10 px-1.5 py-0.5 text-[10px] text-[#00FF9D]"
              >
                已对 {{ cfPreferredData.precheck_domain }} 完成防 1034 实时预检
              </span>
              <span
                v-else
                class="rounded border border-[#00F0FF]/25 bg-[#00F0FF]/8 px-1.5 py-0.5 text-[10px] text-[#8EA9C9]"
              >
                已过滤常见 1034 受限段（填写橙云域名后刷新可开启实时预检）
              </span>
              <span
                v-if="(cfPreferredData.filtered_1034 ?? 0) > 0"
                class="rounded border border-[#FF4D7D]/35 bg-[#FF4D7D]/10 px-1.5 py-0.5 text-[10px] text-[#FF85A5]"
              >
                已拦截 {{ cfPreferredData.filtered_1034 }} 个 CF 1034 受限 IP
              </span>
              <span
                v-if="cfPreferredData.filtered_non_cf > 0"
                class="rounded border border-[#FFB84D]/30 bg-[#FFB84D]/10 px-1.5 py-0.5 text-[10px] text-[#FFB84D]"
              >
                已自动拦截 {{ cfPreferredData.filtered_non_cf }} 个非官方第三方反代 IP
              </span>
              <span class="tabular-nums text-[#5B7699]">
                更新 {{ cfFetchedTimeLabel }}{{ cfPreferredData.cached ? '（10分钟缓存）' : '（实时）' }}
              </span>
            </div>

            <p
              v-if="cfPreferredError"
              class="mt-2.5 rounded-lg border border-[#FF4D7D]/30 bg-[#FF4D7D]/10 px-3 py-2 text-xs text-[#FF85A5]"
            >
              {{ cfPreferredError }}
            </p>

            <div
              v-else-if="loadingCFPreferred && !cfPreferredData"
              class="flex items-center justify-center gap-2 py-6 text-xs text-[#8EA9C9]"
            >
              <RefreshCw class="h-4 w-4 animate-spin text-[#00F0FF]" />
              <span>正在并行聚合国内三网优选源并校验 Cloudflare 官方网段…</span>
            </div>

            <div
              v-else-if="cfVisibleEntries.length === 0"
              class="py-5 text-center text-xs text-[#5B7699]"
            >
              当前分类暂无可用条目，可切换其他运营商或点击「刷新」重试
            </div>

            <div v-else class="mt-2.5 max-h-60 space-y-1.5 overflow-y-auto pr-1">
              <div
                v-for="item in cfVisibleEntries"
                :key="`${item.isp}-${item.address}`"
                class="flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-2 text-xs transition"
                :class="
                  cfCleanIP.trim() === item.address
                    ? 'border-[#00FF9D]/45 bg-[#00FF9D]/8'
                    : 'border-[#00F0FF]/12 bg-[#071022]/75 hover:border-[#00F0FF]/30'
                "
              >
                <div class="min-w-0 flex-1">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <span class="tabular-nums font-mono text-xs font-semibold text-[#EAF6FF]">
                      {{ item.address }}
                    </span>
                    <span
                      class="inline-flex h-5 items-center rounded border px-1.5 text-[10px] font-medium"
                      :class="ispBadgeClass(item.isp)"
                    >
                      {{ item.isp_label }}
                    </span>
                    <span
                      v-if="item.official_verified"
                      class="inline-flex h-5 items-center rounded border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-1.5 text-[10px] text-[#00FF9D]"
                    >
                      官方 CF 段
                    </span>
                    <span
                      v-if="item.precheck_ok"
                      class="tabular-nums inline-flex h-5 items-center rounded border border-[#00FF9D]/45 bg-[#00FF9D]/15 px-1.5 text-[10px] font-medium text-[#00FF9D]"
                    >
                      防1034通过{{ item.precheck_rtt_ms ? ` · 服务端 ${item.precheck_rtt_ms}ms` : '' }}
                    </span>
                    <span
                      v-if="item.metric"
                      class="tabular-nums text-[11px] font-medium text-[#00F0FF]"
                    >
                      {{ item.metric }}
                    </span>
                  </div>
                  <div class="mt-0.5 truncate text-[11px] text-[#5B7699]">
                    来源：{{ item.source }}<template v-if="item.note"> · {{ item.note }}</template>
                  </div>
                </div>

                <button
                  type="button"
                  class="inline-flex h-7 shrink-0 cursor-pointer items-center gap-1 rounded-md border px-2.5 text-[11px] font-medium transition"
                  :class="
                    cfCleanIP.trim() === item.address
                      ? 'border-[#00FF9D]/50 bg-[#00FF9D]/18 text-[#00FF9D]'
                      : 'border-[#00F0FF]/35 bg-[#00F0FF]/12 text-[#00F0FF] hover:bg-[#00F0FF]/24'
                  "
                  @click="applyCFPreferredItem(item)"
                >
                  <Check v-if="cfCleanIP.trim() === item.address" class="h-3 w-3" />
                  <span>{{ cfCleanIP.trim() === item.address ? '已填入' : '填入' }}</span>
                </button>
              </div>
            </div>
          </div>

          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">Hysteria2 上行目标带宽（Mbps，10～1000）</span>
            <input
              v-model.number="hy2UpMbps"
              type="number"
              min="10"
              max="1000"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">Hysteria2 下行目标带宽（Mbps，10～1000）</span>
            <input
              v-model.number="hy2DownMbps"
              type="number"
              min="10"
              max="1000"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <div class="sm:col-span-2">
            <button
              type="submit"
              :disabled="savingAccel"
              class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/45 bg-[#00FF9D]/15 px-4 text-xs font-semibold text-[#00FF9D] transition hover:bg-[#00FF9D]/25 disabled:opacity-50"
            >
              <Save class="h-3.5 w-3.5" />
              {{ savingAccel ? '应用中…' : '保存加速配置并更新订阅' }}
            </button>
          </div>
        </form>
      </section>

      <!-- 3. 修改管理员密码 -->
      <section class="hud-card p-5">
        <div class="mb-4 flex items-center justify-between gap-2">
          <div class="flex items-center gap-2">
            <Lock class="h-4 w-4 text-[#00F0FF]" />
            <h2 class="text-sm font-semibold text-[#EAF6FF]">修改管理员密码</h2>
          </div>
          <button
            type="button"
            class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border border-[#00F0FF]/20 bg-[#040814]/80 px-2.5 text-[11px] text-[#8EA9C9] transition hover:border-[#00F0FF]/50 hover:text-[#00F0FF]"
            @click="showPassFields = !showPassFields"
          >
            <EyeOff v-if="showPassFields" class="h-3.5 w-3.5" />
            <Eye v-else class="h-3.5 w-3.5" />
            <span>{{ showPassFields ? '隐藏明文' : '显示明文' }}</span>
          </button>
        </div>

        <div
          v-if="usingInitialPassword"
          class="mb-4 rounded-lg border border-[#FFB84D]/45 bg-[#FFB84D]/12 px-3 py-2 text-xs text-[#FDE68A]"
        >
          检测到服务器仍保留首次部署生成的初始密码文件（<code class="font-mono">initial-admin.txt</code>），建议立即修改为强密码；修改成功后将自动清除明文备份并下线其他终端。
        </div>

        <form class="grid grid-cols-1 gap-4 sm:grid-cols-3" @submit.prevent="submitChangePassword">
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">当前密码</span>
            <input
              v-model="curPass"
              :type="showPassFields ? 'text' : 'password'"
              autocomplete="current-password"
              placeholder="输入当前登录密码"
              class="h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
            />
          </label>
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">新密码（至少 8 位）</span>
            <input
              v-model="newPass"
              :type="showPassFields ? 'text' : 'password'"
              autocomplete="new-password"
              placeholder="输入新密码"
              class="h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
            />
          </label>
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">确认新密码</span>
            <input
              v-model="confirmPass"
              :type="showPassFields ? 'text' : 'password'"
              autocomplete="new-password"
              placeholder="再次输入新密码"
              class="h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <div class="sm:col-span-3">
            <button
              type="submit"
              :disabled="savingPass"
              class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/45 bg-[#00F0FF]/15 px-4 text-xs font-semibold text-[#00F0FF] transition hover:bg-[#00F0FF]/25 disabled:opacity-50"
            >
              <Lock class="h-3.5 w-3.5" />
              {{ savingPass ? '更新中…' : '更新登录密码' }}
            </button>
          </div>
        </form>
      </section>

      <!-- 3.5. 活跃登录设备管理 -->
      <section class="hud-card p-5">
        <div class="mb-4 flex flex-wrap items-center justify-between gap-2">
          <div class="flex flex-wrap items-center gap-2">
            <Monitor class="h-4 w-4 text-[#00F0FF]" />
            <h2 class="text-sm font-semibold text-[#EAF6FF]">活跃登录设备管理</h2>
            <span class="tabular-nums inline-flex h-6 items-center rounded-full border border-[#00F0FF]/30 bg-[#00F0FF]/10 px-2.5 text-[11px] font-medium text-[#00F0FF]">
              当前在线 {{ activeSessions.length }} 台
            </span>
          </div>

          <div class="flex flex-wrap items-center gap-2">
            <button
              type="button"
              :disabled="loadingSessions"
              class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/30 bg-[#040814]/80 px-3 text-xs text-[#8EA9C9] transition hover:border-[#00F0FF]/60 hover:text-[#00F0FF] disabled:opacity-50"
              @click="fetchActiveSessions(false)"
            >
              <RefreshCw class="h-3.5 w-3.5" :class="{ 'animate-spin': loadingSessions }" />
              <span>刷新列表</span>
            </button>

            <button
              v-if="otherSessionsCount > 0"
              type="button"
              :disabled="revokingOtherSessions || loadingSessions"
              class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#FF4D7D]/45 bg-[#FF4D7D]/12 px-3 text-xs font-medium text-[#FF85A5] transition hover:bg-[#FF4D7D]/22 disabled:opacity-50"
              @click="revokeAllOtherSessions"
            >
              <LogOut class="h-3.5 w-3.5" />
              <span>{{ revokingOtherSessions ? '处理中…' : `下线其他全部设备 (${otherSessionsCount})` }}</span>
            </button>
          </div>
        </div>

        <div
          v-if="loadingSessions && activeSessions.length === 0"
          class="flex items-center justify-center gap-2 py-6 text-xs text-[#8EA9C9]"
        >
          <RefreshCw class="h-4 w-4 animate-spin text-[#00F0FF]" />
          <span>正在加载活跃登录设备…</span>
        </div>

        <div
          v-else-if="activeSessions.length === 0"
          class="rounded-lg border border-dashed border-[#00F0FF]/18 bg-[#040814]/60 py-6 text-center text-xs text-[#5B7699]"
        >
          暂无活跃会话记录
        </div>

        <div v-else class="flex flex-col gap-2">
          <div
            v-for="sess in activeSessions"
            :key="sess.id"
            class="flex flex-wrap items-center justify-between gap-3 rounded-lg border px-3.5 py-2.5 text-xs transition"
            :class="
              sess.is_current
                ? 'border-[#00FF9D]/40 bg-[#00FF9D]/[0.06]'
                : 'border-[#00F0FF]/14 bg-[#040814]/70 hover:border-[#00F0FF]/30'
            "
          >
            <div class="flex min-w-0 flex-1 items-start gap-2.5">
              <div
                class="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border"
                :class="
                  sess.is_current
                    ? 'border-[#00FF9D]/35 bg-[#00FF9D]/12 text-[#00FF9D]'
                    : 'border-[#00F0FF]/20 bg-[#071124] text-[#00F0FF]'
                "
              >
                <Smartphone v-if="isMobileDeviceLabel(sess.device_label)" class="h-4 w-4" />
                <Monitor v-else class="h-4 w-4" />
              </div>

              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <span class="font-semibold text-[#EAF6FF]">{{ sess.device_label }}</span>
                  <span
                    v-if="sess.is_current"
                    class="inline-flex items-center rounded border border-[#00FF9D]/45 bg-[#00FF9D]/15 px-1.5 py-0.5 text-[10px] font-medium text-[#00FF9D]"
                  >
                    当前设备
                  </span>
                  <span class="tabular-nums font-mono text-[11px] text-[#00F0FF]">
                    {{ sess.client_ip || '未知来源 IP' }}
                  </span>
                </div>
                <div class="tabular-nums mt-1 flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-[#8EA9C9]">
                  <span>登录时间：{{ formatSessionTime(sess.created_at) }}</span>
                  <span>最近活跃：{{ formatSessionTime(sess.last_active_at) }}</span>
                  <span class="text-[#5B7699]">到期：{{ formatSessionTime(sess.expires_at) }}</span>
                </div>
              </div>
            </div>

            <button
              v-if="!sess.is_current"
              type="button"
              :disabled="revokingSessionId === sess.id || revokingOtherSessions"
              class="inline-flex h-8 shrink-0 cursor-pointer items-center gap-1 rounded-lg border border-[#FF4D7D]/40 bg-[#FF4D7D]/10 px-3 text-xs font-medium text-[#FF85A5] transition hover:bg-[#FF4D7D]/20 disabled:opacity-50"
              @click="revokeSingleSession(sess)"
            >
              <LogOut class="h-3.5 w-3.5" />
              <span>{{ revokingSessionId === sess.id ? '下线中…' : '强制下线' }}</span>
            </button>
          </div>
        </div>
      </section>

      <!-- 4. 检查更新与在线升级/回滚 -->
      <section class="hud-card p-5">
        <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
          <div class="flex items-center gap-2">
            <CloudDownload class="h-4 w-4 text-[#00F0FF]" />
            <h2 class="text-sm font-semibold text-[#EAF6FF]">检查更新与在线升级</h2>
            <span class="tabular-nums inline-flex h-6 items-center rounded-full border border-[#00F0FF]/30 bg-[#00F0FF]/10 px-2.5 text-[11px] font-medium text-[#00F0FF]">
              {{ updStatus?.current_version || 'dev' }}
            </span>
          </div>

          <div class="flex flex-wrap items-center gap-2">
            <button
              type="button"
              :disabled="checkingUpd || applyingUpd"
              class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/40 bg-[#00F0FF]/15 px-3.5 text-xs font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/25 disabled:opacity-50"
              @click="handleCheckUpdates"
            >
              <RefreshCw class="h-3.5 w-3.5" :class="{ 'animate-spin': checkingUpd }" />
              {{ checkingUpd ? '检查中…' : '检查更新' }}
            </button>

            <button
              v-if="updStatus?.has_update && updStatus?.asset_name"
              type="button"
              :disabled="applyingUpd || !updStatus?.writable"
              class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/45 bg-[#00FF9D]/15 px-3.5 text-xs font-semibold text-[#00FF9D] transition hover:bg-[#00FF9D]/25 disabled:opacity-45"
              @click="handleApplyUpdate"
            >
              <CloudDownload class="h-3.5 w-3.5" />
              {{ applyingUpd ? '升级中…' : `升级到 ${updStatus.latest_version}` }}
            </button>

            <button
              v-if="updStatus?.can_rollback"
              type="button"
              :disabled="applyingUpd || !updStatus?.writable"
              class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-lg border border-[#FFB84D]/40 bg-[#FFB84D]/12 px-3.5 text-xs font-medium text-[#FFB84D] transition hover:bg-[#FFB84D]/22 disabled:opacity-45"
              @click="handleRollbackUpdate"
            >
              <RotateCcw class="h-3.5 w-3.5" />
              回滚至 {{ updStatus.prev_version || '上一版本' }}
            </button>

            <a
              href="/api/v2/system/backup"
              class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/28 bg-[#040814]/80 px-3.5 text-xs font-medium text-[#8EA9C9] transition hover:border-[#00F0FF]/60 hover:text-[#00F0FF]"
            >
              <Save class="h-3.5 w-3.5" />
              导出配置备份 (.db)
            </a>
          </div>
        </div>

        <div class="grid grid-cols-1 gap-3 text-xs sm:grid-cols-3">
          <div class="rounded-lg border border-[#00F0FF]/14 bg-[#040814]/65 p-3">
            <div class="text-[11px] text-[#8EA9C9]">当前提交 / 构建时间</div>
            <div class="tabular-nums mt-1 truncate font-medium text-[#EAF6FF]">
              {{ updStatus?.current_commit || 'dev' }} · {{ updStatus?.build_time || '—' }}
            </div>
          </div>
          <div class="rounded-lg border border-[#00F0FF]/14 bg-[#040814]/65 p-3">
            <div class="text-[11px] text-[#8EA9C9]">最新发布版本</div>
            <div class="tabular-nums mt-1 font-semibold" :class="updStatus?.has_update ? 'text-[#00FF9D]' : 'text-[#EAF6FF]'">
              {{ updStatus?.latest_version || '尚未检查' }}
            </div>
          </div>
          <div class="rounded-lg border border-[#00F0FF]/14 bg-[#040814]/65 p-3">
            <div class="text-[11px] text-[#8EA9C9]">自更新目录状态</div>
            <div class="mt-1 font-medium" :class="updStatus?.writable ? 'text-[#00FF9D]' : 'text-[#FFB84D]'">
              {{ updStatus?.writable ? '可安全原子替换' : '只读（需目录权限）' }}
            </div>
          </div>
        </div>

        <p v-if="updStatus?.writable_note" class="mt-2.5 text-[11px] text-[#FFB84D]">
          {{ updStatus.writable_note }}
        </p>
        <p v-if="updStatus?.last_error" class="mt-2.5 rounded-lg border border-[#FFB84D]/30 bg-[#FFB84D]/10 px-3 py-2 text-xs text-[#FFB84D]">
          {{ updStatus.last_error }}
        </p>

        <div
          v-if="updStatus?.release_notes"
          class="mt-3 max-h-40 overflow-y-auto whitespace-pre-wrap rounded-lg border border-[#00F0FF]/14 bg-[#040814]/70 p-3 text-xs text-[#8EA9C9]"
        >
          {{ updStatus.release_notes }}
        </div>
      </section>

      <!-- 4.5. 可选：IP 情报 API Key 多 Key 池配置（支持在线测试 + 用尽自动轮换） -->
      <section class="hud-card p-5">
        <button
          type="button"
          class="flex w-full cursor-pointer items-center justify-between text-left"
          @click="showIPKeys = !showIPKeys"
        >
          <div class="flex flex-wrap items-center gap-2">
            <ShieldCheck class="h-4 w-4 text-[#00FF9D]" />
            <h2 class="text-sm font-semibold text-[#EAF6FF]">IP 情报 API Key 配置（支持多 Key 自动轮换）</h2>
            <span class="tabular-nums rounded-full border border-[#00F0FF]/25 bg-[#00F0FF]/10 px-2 py-0.5 text-[11px] text-[#00F0FF]">
              已配置 {{ ipKeysPool?.configured_count ?? 0 }} / 4 源 · 共 {{ ipKeysPool?.total_keys ?? 0 }} 把 Key
            </span>
            <span class="text-xs text-[#5B7699]">（不填默认自动走免 Key 模式）</span>
          </div>
          <ChevronDown v-if="showIPKeys" class="h-4 w-4 text-[#8EA9C9]" />
          <ChevronRight v-else class="h-4 w-4 text-[#8EA9C9]" />
        </button>

        <div v-if="showIPKeys" class="mt-4 border-t border-[#00F0FF]/14 pt-4">
          <div class="mb-4 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[#00F0FF]/14 bg-[#040814]/60 px-3 py-2 text-[11px] text-[#8EA9C9]">
            <span>
              同一情报源可添加<strong class="text-[#00F0FF]">多把 API Key</strong>（支持每行或逗号分隔批量添加）；当某把 Key 额度耗尽时自动标记并在同一次查询内无缝轮换下一把，次日/次月自动复位。
            </span>
            <button
              type="button"
              class="inline-flex h-7 shrink-0 cursor-pointer items-center gap-1 rounded-md border border-[#00F0FF]/20 bg-[#071124] px-2.5 text-[11px] text-[#8EA9C9] transition hover:border-[#00F0FF]/50 hover:text-[#00F0FF]"
              @click="showIPKeyPlain = !showIPKeyPlain"
            >
              <EyeOff v-if="showIPKeyPlain" class="h-3 w-3" />
              <Eye v-else class="h-3 w-3" />
              <span>{{ showIPKeyPlain ? '隐藏输入明文' : '显示输入明文' }}</span>
            </button>
          </div>

          <div class="grid grid-cols-1 gap-4 lg:grid-cols-2">
            <div
              v-for="pv in (ipKeysPool?.providers ?? [])"
              :key="pv.provider"
              class="flex flex-col justify-between gap-3 rounded-xl border border-[#00F0FF]/18 bg-[#040814]/75 p-4"
            >
              <!-- 头部：提供商名称 + 总剩余额度 + 申请链接 -->
              <div class="flex flex-col gap-1.5">
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <div class="flex items-center gap-2">
                    <span class="text-sm font-semibold text-[#EAF6FF]">{{ pv.name }}</span>
                    <a
                      v-if="pv.register_url"
                      :href="pv.register_url"
                      target="_blank"
                      rel="noopener noreferrer"
                      class="inline-flex items-center gap-0.5 text-[11px] text-[#00F0FF]/80 transition hover:text-[#00F0FF]"
                    >
                      <span>免费申请</span>
                      <ExternalLink class="h-3 w-3" />
                    </a>
                  </div>

                  <span
                    class="tabular-nums inline-flex items-center rounded-full border px-2 py-0.5 text-[10px] font-medium"
                    :class="
                      pv.active_keys > 0
                        ? 'border-[#00FF9D]/35 bg-[#00FF9D]/12 text-[#00FF9D]'
                        : pv.total_keys > 0
                          ? 'border-[#FFB84D]/40 bg-[#FFB84D]/12 text-[#FFB84D]'
                          : 'border-[#00F0FF]/18 bg-[#071124] text-[#8EA9C9]'
                    "
                  >
                    <template v-if="pv.total_keys > 0">
                      可用 {{ pv.active_keys }}/{{ pv.total_keys }} · 剩余 {{ pv.total_remaining }} / {{ pv.total_quota }}（{{ ipKeyPeriodLabel(pv.quota_period) }}）
                    </template>
                    <template v-else>免 Key 模式</template>
                  </span>
                </div>
                <p class="text-[11px] leading-relaxed text-[#8EA9C9]">{{ pv.free_note }}</p>
              </div>

              <!-- 已保存 Key 列表 -->
              <div class="flex flex-col gap-2">
                <div
                  v-if="pv.keys.length === 0"
                  class="rounded-lg border border-dashed border-[#00F0FF]/15 bg-[#071124]/50 px-3 py-2.5 text-center text-[11px] text-[#5B7699]"
                >
                  暂未添加 API Key，当前走免 Key 模式
                </div>

                <div
                  v-for="k in pv.keys"
                  :key="k.id"
                  class="rounded-lg border border-[#00F0FF]/14 bg-[#071124]/85 px-3 py-2 text-xs"
                >
                  <div class="flex flex-wrap items-center justify-between gap-2">
                    <div class="min-w-0 flex-1">
                      <div class="flex flex-wrap items-center gap-1.5">
                        <span class="font-medium text-[#EAF6FF]">{{ k.label }}</span>
                        <span class="font-mono text-[11px] text-[#8EA9C9]">{{ k.masked_key }}</span>
                        <span
                          v-if="k.username"
                          class="rounded border border-[#00F0FF]/20 bg-[#040814]/80 px-1.5 py-0.5 font-mono text-[10px] text-[#8EA9C9]"
                        >
                          用户: {{ k.username }}
                        </span>
                        <span
                          class="inline-flex items-center rounded border px-1.5 py-0.5 text-[10px] font-medium"
                          :class="ipKeyStatusMeta(k.last_status).cls"
                        >
                          {{ ipKeyStatusMeta(k.last_status).label }}
                        </span>
                      </div>
                      <div class="tabular-nums mt-1 flex flex-wrap items-center gap-x-2.5 gap-y-0.5 text-[11px] text-[#8EA9C9]">
                        <span :class="k.remaining > 0 ? 'text-[#00F0FF]' : 'text-[#FFB84D]'">
                          剩余 {{ k.remaining }} / {{ k.quota_limit }}（{{ ipKeyPeriodLabel(k.quota_period) }}{{ k.quota_exact ? ' · 实时' : '' }}）
                        </span>
                        <span class="text-[#5B7699]">已用 {{ k.used_count }} 次</span>
                      </div>
                      <div v-if="k.last_error" class="mt-0.5 text-[10px] text-[#FFB84D]">
                        {{ k.last_error }}
                      </div>
                    </div>

                    <div class="flex shrink-0 items-center gap-1.5">
                      <button
                        type="button"
                        :disabled="testingSavedKeyId === k.id || deletingKeyId === k.id"
                        class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border border-[#00F0FF]/35 bg-[#00F0FF]/12 px-2 text-[11px] font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/22 disabled:opacity-50"
                        @click="testSavedIPKey(pv, k)"
                      >
                        <RefreshCw v-if="testingSavedKeyId === k.id" class="h-3 w-3 animate-spin" />
                        <FlaskConical v-else class="h-3 w-3" />
                        <span>{{ testingSavedKeyId === k.id ? '测试中' : '测试' }}</span>
                      </button>

                      <button
                        type="button"
                        :disabled="deletingKeyId === k.id"
                        aria-label="删除此 Key"
                        class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border border-[#FF4D7D]/35 bg-[#FF4D7D]/10 px-2 text-[11px] text-[#FF85A5] transition hover:bg-[#FF4D7D]/20 disabled:opacity-50"
                        @click="removeSavedIPKey(pv, k)"
                      >
                        <Trash2 class="h-3 w-3" />
                        <span>删除</span>
                      </button>
                    </div>
                  </div>

                  <div
                    v-if="savedKeyTestResults[k.id]"
                    class="mt-2 rounded border px-2 py-1 text-[11px]"
                    :class="testResultBannerClass(savedKeyTestResults[k.id]!)"
                  >
                    {{ savedKeyTestResults[k.id]!.message }}
                    <span v-if="savedKeyTestResults[k.id]!.sample_summary" class="ml-1 opacity-85">
                      · {{ savedKeyTestResults[k.id]!.sample_summary }}
                    </span>
                    <span v-if="savedKeyTestResults[k.id]!.latency_ms > 0" class="tabular-nums ml-1 opacity-75">
                      ({{ savedKeyTestResults[k.id]!.latency_ms }} ms)
                    </span>
                  </div>
                </div>
              </div>

              <!-- 添加新 Key（支持先测试再入池） -->
              <div class="flex flex-col gap-2 border-t border-[#00F0FF]/12 pt-3">
                <div v-if="pv.requires_username" class="flex items-center gap-2">
                  <input
                    v-model="draftUserInputs[pv.provider]"
                    type="text"
                    placeholder="API 用户名"
                    class="h-9 w-32 shrink-0 rounded-lg border border-[#00F0FF]/25 bg-[#071124] px-2.5 text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
                  />
                  <input
                    v-model="draftKeyInputs[pv.provider]"
                    :type="showIPKeyPlain ? 'text' : 'password'"
                    placeholder="输入 Scamalytics API Key"
                    class="h-9 min-w-0 flex-1 rounded-lg border border-[#00F0FF]/25 bg-[#071124] px-2.5 text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
                  />
                </div>
                <div v-else>
                  <input
                    v-if="!showIPKeyPlain"
                    v-model="draftKeyInputs[pv.provider]"
                    type="password"
                    :placeholder="`粘贴 ${pv.name} API Key（多把可用英文逗号分隔）`"
                    class="h-9 w-full rounded-lg border border-[#00F0FF]/25 bg-[#071124] px-2.5 text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
                  />
                  <textarea
                    v-else
                    v-model="draftKeyInputs[pv.provider]"
                    rows="2"
                    :placeholder="`粘贴 ${pv.name} API Key（支持每行一把或逗号分隔批量添加）`"
                    class="w-full resize-none rounded-lg border border-[#00F0FF]/25 bg-[#071124] px-2.5 py-2 text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
                  />
                </div>

                <div class="flex flex-wrap items-center gap-2">
                  <button
                    type="button"
                    :disabled="testingDraftProvider === pv.provider || addingProvider === pv.provider"
                    class="inline-flex h-8 cursor-pointer items-center gap-1 rounded-lg border border-[#00F0FF]/40 bg-[#00F0FF]/12 px-3 text-xs font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/22 disabled:opacity-50"
                    @click="testDraftIPKey(pv)"
                  >
                    <RefreshCw v-if="testingDraftProvider === pv.provider" class="h-3.5 w-3.5 animate-spin" />
                    <FlaskConical v-else class="h-3.5 w-3.5" />
                    <span>{{ testingDraftProvider === pv.provider ? '测试中…' : '测试 Key' }}</span>
                  </button>

                  <button
                    type="button"
                    :disabled="addingProvider === pv.provider || testingDraftProvider === pv.provider"
                    class="inline-flex h-8 cursor-pointer items-center gap-1 rounded-lg border border-[#00FF9D]/45 bg-[#00FF9D]/14 px-3 text-xs font-semibold text-[#00FF9D] transition hover:bg-[#00FF9D]/24 disabled:opacity-50"
                    @click="addProviderIPKeys(pv)"
                  >
                    <Plus class="h-3.5 w-3.5" />
                    <span>{{ addingProvider === pv.provider ? '添加中…' : '添加到 Key 池' }}</span>
                  </button>
                </div>

                <div
                  v-if="draftTestResults[pv.provider]"
                  class="rounded-lg border px-2.5 py-1.5 text-[11px] leading-snug"
                  :class="testResultBannerClass(draftTestResults[pv.provider]!)"
                >
                  {{ draftTestResults[pv.provider]!.message }}
                  <span v-if="draftTestResults[pv.provider]!.sample_summary" class="ml-1 opacity-85">
                    · {{ draftTestResults[pv.provider]!.sample_summary }}
                  </span>
                  <span v-if="draftTestResults[pv.provider]!.latency_ms > 0" class="tabular-nums ml-1 opacity-75">
                    ({{ draftTestResults[pv.provider]!.latency_ms }} ms)
                  </span>
                </div>
              </div>
            </div>
          </div>
        </div>
      </section>

      <!-- 5. 高级恢复与防老化参数（默认折叠，符合任务减法原则） -->
      <section class="hud-card p-5">
        <button
          type="button"
          class="flex w-full cursor-pointer items-center justify-between text-left"
          @click="showAdvanced = !showAdvanced"
        >
          <div class="flex items-center gap-2">
            <SlidersHorizontal class="h-4 w-4 text-[#00F0FF]" />
            <h2 class="text-sm font-semibold text-[#EAF6FF]">高级恢复、降噪阈值与 VPS 流量配额</h2>
            <span class="text-xs text-[#5B7699]">（支持调节空载降噪门槛与月流量统计口径）</span>
          </div>
          <ChevronDown v-if="showAdvanced" class="h-4 w-4 text-[#8EA9C9]" />
          <ChevronRight v-else class="h-4 w-4 text-[#8EA9C9]" />
        </button>

        <form
          v-if="showAdvanced"
          class="mt-4 grid grid-cols-1 gap-4 border-t border-[#00F0FF]/14 pt-4 sm:grid-cols-2"
          @submit.prevent="saveRecoveryPolicy"
        >
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">主动防老化刷新周期（分钟，15～120，默认 45）</span>
            <input
              v-model.number="recovery.max_session_age_min"
              type="number"
              min="15"
              max="120"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">健康出口巡检间隔（秒，30～600，默认 90）</span>
            <input
              v-model.number="recovery.healthy_interval_sec"
              type="number"
              min="30"
              max="600"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">异常波动重检间隔（秒，10～180，默认 20）</span>
            <input
              v-model.number="recovery.degraded_interval_sec"
              type="number"
              min="10"
              max="180"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">连续失败切换阈值（次，1～10，默认 2）</span>
            <input
              v-model.number="recovery.fail_threshold"
              type="number"
              min="1"
              max="10"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">节点失败基础冷却时长（分钟，5～120，封顶 24 小时）</span>
            <input
              v-model.number="recovery.cooldown_base_min"
              type="number"
              min="5"
              max="120"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">空载背景噪声驱逐阈值（kB/s，5～80，默认 35，在用出口自动放宽至 2 倍）</span>
            <input
              v-model.number="recovery.max_idle_noise_kbps"
              type="number"
              min="5"
              max="80"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">VPS 月流量总配额（GB，0 表示不限，默认 500）</span>
            <input
              v-model.number="recovery.traffic_quota_gb"
              type="number"
              min="0"
              max="100000"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">VPS 流量计费口径</span>
            <select
              v-model="recovery.traffic_billing_mode"
              class="h-10 cursor-pointer rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            >
              <option value="bidirectional">双向计费（入站 + 出站，如 Evoxt；自动优先 OpenVPN 零广播省流）</option>
              <option value="outbound">单向出站计费（仅出站，如 DigitalOcean；SoftEther 优先）</option>
            </select>
          </label>
          <label class="flex flex-col gap-1.5 text-xs sm:col-span-2">
            <span class="text-[#8EA9C9]">每月流量账期重置日（1～28 号，默认每月 1 号）</span>
            <input
              v-model.number="recovery.traffic_reset_day"
              type="number"
              min="1"
              max="28"
              class="tabular-nums h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <!-- 可选：官方 VPS 流量统计 API 校准 -->
          <div class="flex flex-col gap-3 rounded-xl border border-[#00F0FF]/18 bg-[#040814]/65 p-3.5 sm:col-span-2">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex items-center gap-2 text-xs font-semibold text-[#EAF6FF]">
                <span>可选：VPS 官方 API 精确流量统计</span>
                <span class="rounded border border-[#00FF9D]/30 bg-[#00FF9D]/10 px-1.5 py-0.5 text-[10px] font-normal text-[#00FF9D]">
                  已接入时主面板优先显示官方已用/剩余
                </span>
              </div>
              <span class="text-[11px] text-[#5B7699]">
                未支持的厂商（如 DigitalOcean）保持不启用，自动使用本机网卡实测
              </span>
            </div>

            <label class="flex flex-col gap-1.5 text-xs">
              <span class="text-[#8EA9C9]">官方流量数据源</span>
              <select
                v-model="recovery.vps_api_provider"
                class="h-10 cursor-pointer rounded-lg border border-[#00F0FF]/25 bg-[#071124] px-3 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
              >
                <option value="">不启用（仅使用本机 Linux 网卡实测）</option>
                <option value="evoxt">Evoxt 官方 API（GET /listserver 精确已用与剩余流量）</option>
              </select>
            </label>

            <template v-if="recovery.vps_api_provider === 'evoxt'">
              <p class="rounded-lg border border-[#00F0FF]/20 bg-[#071124]/90 px-3 py-2 text-[11px] leading-relaxed text-[#8EA9C9]">
                请在 Evoxt 控制台「API 凭据」生成 Public Key / Private Key，并将本机公网 IP
                <code v-if="state.subInfo?.public_host" class="mx-1 rounded bg-[#00F0FF]/12 px-1.5 py-0.5 font-mono text-[#00F0FF]">{{ state.subInfo.public_host }}</code>
                加入 Evoxt API IP 白名单。Private Key 保存后仅存本机，绝不回传明文。
              </p>

              <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <label class="flex flex-col gap-1.5 text-xs">
                  <span class="text-[#8EA9C9]">Evoxt 账号用户名 / 邮箱（username）</span>
                  <input
                    v-model="recovery.vps_api_username"
                    type="text"
                    placeholder="例如 yourname@example.com"
                    class="h-9 rounded-lg border border-[#00F0FF]/25 bg-[#071124] px-3 text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
                  />
                </label>

                <label class="flex flex-col gap-1.5 text-xs">
                  <span class="text-[#8EA9C9]">服务器 Service ID 或公网 IP（选填，留空自动匹配本机 IP）</span>
                  <input
                    v-model="recovery.vps_api_server_id"
                    type="text"
                    :placeholder="state.subInfo?.public_host ? `留空自动使用 ${state.subInfo.public_host}` : '例如 1012638'"
                    class="h-9 rounded-lg border border-[#00F0FF]/25 bg-[#071124] px-3 text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
                  />
                </label>

                <label class="flex flex-col gap-1.5 text-xs">
                  <span class="text-[#8EA9C9]">API Public Key</span>
                  <input
                    v-model="recovery.vps_api_public_key"
                    type="text"
                    placeholder="粘贴 Evoxt API Public Key"
                    class="h-9 rounded-lg border border-[#00F0FF]/25 bg-[#071124] px-3 font-mono text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
                  />
                </label>

                <label class="flex flex-col gap-1.5 text-xs">
                  <span class="text-[#8EA9C9]">
                    API Private Key
                    <span v-if="recovery.vps_api_private_key_configured" class="ml-1 text-[10px] text-[#00FF9D]">
                      （已保存 {{ recovery.vps_api_private_key_masked || '****' }}）
                    </span>
                  </span>
                  <input
                    v-model="vpsApiPrivateKeyDraft"
                    type="password"
                    :placeholder="recovery.vps_api_private_key_configured ? '留空保持已保存密钥不变' : '粘贴 Evoxt API Private Key'"
                    class="h-9 rounded-lg border border-[#00F0FF]/25 bg-[#071124] px-3 font-mono text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
                  />
                </label>
              </div>

              <div class="flex flex-wrap items-center gap-2.5">
                <button
                  type="button"
                  :disabled="testingOfficialTraffic"
                  class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/40 bg-[#00F0FF]/12 px-3 text-xs font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/22 disabled:opacity-50"
                  @click="handleTestOfficialTraffic"
                >
                  <RefreshCw v-if="testingOfficialTraffic" class="h-3.5 w-3.5 animate-spin" />
                  <FlaskConical v-else class="h-3.5 w-3.5" />
                  <span>{{ testingOfficialTraffic ? '测试连接中…' : '测试并拉取官方流量' }}</span>
                </button>
                <span class="text-[11px] text-[#5B7699]">测试通过后记得点击下方「保存高级策略」持久化生效</span>
              </div>

              <div
                v-if="officialTrafficTestResult"
                class="rounded-lg border px-3 py-2 text-[11px] leading-relaxed"
                :class="
                  officialTrafficTestResult.available
                    ? 'border-[#00FF9D]/35 bg-[#00FF9D]/10 text-[#00FF9D]'
                    : 'border-[#FF4D7D]/40 bg-[#FF4D7D]/12 text-[#FF85A5]'
                "
              >
                <template v-if="officialTrafficTestResult.available">
                  连接成功 · {{ officialTrafficTestResult.server_name || '已匹配服务器' }} ·
                  官方已用 <strong>{{ officialTrafficTestResult.used_gb }} GB</strong> /
                  剩余 <strong>{{ officialTrafficTestResult.remaining_gb }} GB</strong>（总配额 {{ officialTrafficTestResult.quota_gb }} GB<template v-if="officialTrafficTestResult.next_reset_date"> · 重置日 {{ officialTrafficTestResult.next_reset_date }}</template>）
                </template>
                <template v-else>
                  {{ officialTrafficTestResult.error || '拉取官方流量失败' }}
                </template>
              </div>
            </template>
          </div>

          <div class="sm:col-span-2">
            <button
              type="submit"
              :disabled="savingRecovery"
              class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/45 bg-[#00FF9D]/15 px-4 text-xs font-semibold text-[#00FF9D] transition hover:bg-[#00FF9D]/25 disabled:opacity-50"
            >
              <Save class="h-3.5 w-3.5" />
              {{ savingRecovery ? '保存中…' : '保存高级策略' }}
            </button>
          </div>
        </form>
      </section>
    </div>
  </CyberShell>
</template>
