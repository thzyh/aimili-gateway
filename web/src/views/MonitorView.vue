<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { apiFetch, type SystemMonitorPayload } from '../api/client'
import AppIcon from '../components/AppIcon.vue'
import AppShell from '../components/AppShell.vue'
import UiNotice from '../components/UiNotice.vue'
import type { UiNoticeData } from '../components/errorMessages'

const monitor = ref<SystemMonitorPayload | null>(null)
const loading = ref(true)
const refreshing = ref(false)
const notice = ref<UiNoticeData | null>(null)
let timer: ReturnType<typeof setTimeout> | undefined
let alive = true

const layerOrder = [
  { key: 'publicEntrance', label: '1. 公网入口可达性', desc: '客户端 → 域名 / 端口 / 防火墙' },
  { key: 'proxyService', label: '2. 3x-ui / Xray 代理服务', desc: '入站监听、路由与凭据同步' },
  { key: 'vpnTunnel', label: '3. VPN 隧道层', desc: 'OpenVPN 进程、TUN 网卡与策略路由' },
  { key: 'realEgress', label: '4. 真实出口链路', desc: '经指定隧道的 SOCKS 实测连通性' },
] as const

const statusLabel = (status?: string) => ({
  healthy: '正常',
  degraded: '降级',
  unavailable: '不可用',
  unverified: '未验证',
  unknown: '未检测',
}[status ?? 'unknown'] ?? '未知')

const memPercent = computed(() => {
  const r = monitor.value?.resources
  if (!r || !r.memoryTotalBytes) return 0
  const used = Math.max(0, r.memoryTotalBytes - r.memoryAvailableBytes)
  return Math.min(100, Math.round((used / r.memoryTotalBytes) * 100))
})

const swapPercent = computed(() => {
  const r = monitor.value?.resources
  if (!r || !r.swapTotalBytes) return 0
  return Math.min(100, Math.round((r.swapUsedBytes / r.swapTotalBytes) * 100))
})

const diskPercent = computed(() => {
  const r = monitor.value?.resources
  if (!r || !r.diskTotalBytes) return 0
  const used = Math.max(0, r.diskTotalBytes - r.diskFreeBytes)
  return Math.min(100, Math.round((used / r.diskTotalBytes) * 100))
})

const conntrackPercent = computed(() => {
  const r = monitor.value?.resources
  if (!r || r.conntrackCount < 0 || r.conntrackMax <= 0) return null
  return Math.min(100, Math.round((r.conntrackCount / r.conntrackMax) * 100))
})

const fdPercent = computed(() => {
  const r = monitor.value?.resources
  if (!r || r.fdCount < 0 || !r.fdLimit) return null
  return Math.min(100, Math.round((r.fdCount / r.fdLimit) * 100))
})

function formatMiB(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 MiB'
  if (bytes >= 1024 ** 3) return `${(bytes / 1024 ** 3).toFixed(1)} GiB`
  return `${Math.round(bytes / 1048576)} MiB`
}

function formatTime(value?: string): string {
  if (!value) return '—'
  const dt = new Date(value)
  if (Number.isNaN(dt.getTime())) return value
  return new Intl.DateTimeFormat('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  }).format(dt)
}

function barTone(percent: number): string {
  if (percent >= 85) return 'danger'
  if (percent >= 70) return 'warning'
  return 'healthy'
}

async function fetchMonitor(manual = false): Promise<void> {
  if (manual) refreshing.value = true
  try {
    monitor.value = await apiFetch<SystemMonitorPayload>('/api/v1/system/monitor')
    notice.value = null
  } catch {
    notice.value = {
      id: `mon-err-${Date.now()}`,
      kind: 'error',
      title: '运行监控数据读取失败',
      message: '暂时无法获取系统监控快照，请稍后重试。',
    }
  } finally {
    loading.value = false
    refreshing.value = false
    scheduleNext()
  }
}

function scheduleNext(): void {
  if (!alive) return
  if (timer) clearTimeout(timer)
  timer = setTimeout(() => {
    if (typeof document === 'undefined' || document.visibilityState !== 'hidden') {
      void fetchMonitor(false)
    } else {
      scheduleNext()
    }
  }, 10_000)
}

onMounted(() => { void fetchMonitor(false) })
onBeforeUnmount(() => {
  alive = false
  if (timer) clearTimeout(timer)
})
</script>

<template>
  <AppShell>
    <header class="monitor-header">
      <div>
        <p class="eyebrow">SYSTEM OBSERVABILITY</p>
        <h1>运行监控与事件</h1>
        <p class="subtitle">四层真实健康模型、VPS 宿主机资源水位、后台对账与恢复事件流（零伪造数据）。</p>
      </div>
      <div class="header-right">
        <span v-if="monitor" class="sampled-chip mono">采样：{{ formatTime(monitor.sampledAt) }}</span>
        <button data-monitor-refresh class="secondary" type="button" :disabled="refreshing" @click="fetchMonitor(true)">
          <AppIcon name="refresh" :size="14" />
          <span>{{ refreshing ? '刷新中…' : '立即刷新' }}</span>
        </button>
      </div>
    </header>

    <UiNotice v-if="notice" :notice="notice" @close="notice = null" />

    <div v-if="loading" class="loading-box">正在采集运行监控数据…</div>

    <div v-else-if="monitor" class="monitor-grid">
      <!-- 四层健康模型 -->
      <section class="panel full-span" aria-label="四层链路健康模型">
        <div class="panel-head">
          <div>
            <p class="eyebrow">FOUR-LAYER HEALTH MODEL</p>
            <h2>四层健康状态</h2>
          </div>
          <span class="version-chip mono">{{ monitor.version || 'dev' }}</span>
        </div>
        <div class="layers-grid">
          <article
            v-for="item in layerOrder"
            :key="item.key"
            class="layer-card"
            :data-layer="item.key"
            :data-layer-status="monitor.layers[item.key]?.status ?? 'unknown'"
          >
            <div class="layer-top">
              <strong>{{ item.label }}</strong>
              <span class="layer-badge" :data-status="monitor.layers[item.key]?.status ?? 'unknown'">
                {{ statusLabel(monitor.layers[item.key]?.status) }}
              </span>
            </div>
            <p class="layer-summary">{{ monitor.layers[item.key]?.summary ?? '未检测' }}</p>
            <small class="layer-desc">{{ monitor.layers[item.key]?.detail || item.desc }}</small>
          </article>
        </div>
      </section>

      <!-- VPS 资源监控 -->
      <section class="panel" aria-label="宿主机资源监控">
        <div class="panel-head">
          <div>
            <p class="eyebrow">HOST RESOURCES</p>
            <h2>VPS 资源水位</h2>
          </div>
          <span class="mono muted" v-if="monitor.resources.available">
            {{ monitor.resources.cpuCount }} vCPU · Load {{ monitor.resources.load1.toFixed(2) }}
          </span>
        </div>

        <div v-if="monitor.resources.available" class="metrics-list">
          <div class="bar-row">
            <div class="bar-label">
              <span>物理内存（RAM）</span>
              <span class="mono">可用 {{ formatMiB(monitor.resources.memoryAvailableBytes) }} / 总计 {{ formatMiB(monitor.resources.memoryTotalBytes) }} ({{ memPercent }}%)</span>
            </div>
            <div class="bar-track"><div class="bar-fill" :class="barTone(memPercent)" :style="{ width: `${memPercent}%` }" /></div>
          </div>

          <div v-if="monitor.resources.swapTotalBytes > 0" class="bar-row">
            <div class="bar-label">
              <span>交换分区（Swap）</span>
              <span class="mono">已用 {{ formatMiB(monitor.resources.swapUsedBytes) }} / {{ formatMiB(monitor.resources.swapTotalBytes) }} ({{ swapPercent }}%)</span>
            </div>
            <div class="bar-track"><div class="bar-fill" :class="barTone(swapPercent)" :style="{ width: `${swapPercent}%` }" /></div>
          </div>

          <div v-if="monitor.resources.diskTotalBytes > 0" class="bar-row">
            <div class="bar-label">
              <span>磁盘空间</span>
              <span class="mono">可用 {{ formatMiB(monitor.resources.diskFreeBytes) }} / {{ formatMiB(monitor.resources.diskTotalBytes) }} ({{ diskPercent }}%)</span>
            </div>
            <div class="bar-track"><div class="bar-fill" :class="barTone(diskPercent)" :style="{ width: `${diskPercent}%` }" /></div>
          </div>

          <div v-if="conntrackPercent !== null" class="bar-row">
            <div class="bar-label">
              <span>内核 Conntrack 连接跟踪</span>
              <span class="mono">{{ monitor.resources.conntrackCount }} / {{ monitor.resources.conntrackMax }} ({{ conntrackPercent }}%)</span>
            </div>
            <div class="bar-track"><div class="bar-fill" :class="barTone(conntrackPercent)" :style="{ width: `${conntrackPercent}%` }" /></div>
          </div>

          <div v-if="fdPercent !== null" class="bar-row">
            <div class="bar-label">
              <span>控制面文件描述符（FD）</span>
              <span class="mono">{{ monitor.resources.fdCount }} / {{ monitor.resources.fdLimit }} ({{ fdPercent }}%)</span>
            </div>
            <div class="bar-track"><div class="bar-fill" :class="barTone(fdPercent)" :style="{ width: `${fdPercent}%` }" /></div>
          </div>
        </div>
        <p v-else class="muted-empty">当前宿主机操作系统未提供 `/proc` 系统资源指标；部署至 Linux VPS 后将自动采集真实水位。</p>
      </section>

      <!-- 出口汇总与后台对账 -->
      <section class="panel" aria-label="出口与后台同步状态">
        <div class="panel-head">
          <div>
            <p class="eyebrow">RECONCILIATION &amp; SYNC</p>
            <h2>出口汇总与后台对账</h2>
          </div>
        </div>
        <dl class="sync-dl">
          <div>
            <dt>活动固定出口</dt>
            <dd class="mono">{{ monitor.exits.activeReady }} / {{ monitor.exits.activeTotal }} 就绪</dd>
          </div>
          <div>
            <dt>专属热备用</dt>
            <dd class="mono">{{ monitor.exits.standbyReady }} / {{ monitor.exits.standbyTotal }} 就绪{{ monitor.exits.standbyManual ? `（${monitor.exits.standbyManual} 待人工）` : '' }}</dd>
          </div>
          <div>
            <dt>候选池节点</dt>
            <dd class="mono">{{ monitor.exits.poolCandidates }} 个</dd>
          </div>
          <div>
            <dt>最近后台对账</dt>
            <dd class="mono">{{ formatTime(monitor.sync?.lastSyncedAt) }}</dd>
          </div>
          <div>
            <dt>订阅延迟同步队列</dt>
            <dd :class="monitor.sync?.pendingSubscriptionSync ? 'warn-text' : 'ok-text'">
              {{ monitor.sync?.pendingSubscriptionSync ? `待自动重试（失败 ${monitor.sync.syncFailureCount} 次）` : '已同步' }}
            </dd>
          </div>
        </dl>
      </section>

      <!-- 事件流 -->
      <section class="panel full-span" aria-label="近期运行与恢复事件">
        <div class="panel-head">
          <div>
            <p class="eyebrow">RUNTIME EVENT LOG</p>
            <h2>近期切换与同步事件</h2>
          </div>
          <span class="muted mono">{{ monitor.events.length }} 条</span>
        </div>
        <div v-if="monitor.events.length" class="events-list">
          <article v-for="(ev, idx) in monitor.events" :key="`${ev.timestamp}-${idx}`" class="event-row" :data-severity="ev.severity">
            <span class="event-time mono">{{ formatTime(ev.timestamp) }}</span>
            <span class="event-target mono">{{ ev.target }}</span>
            <span class="event-phase">{{ ev.phase }}</span>
            <span class="event-msg">{{ ev.message }}</span>
          </article>
        </div>
        <p v-else class="muted-empty">暂无运行切换或异常事件，系统运行平稳。</p>
      </section>
    </div>
  </AppShell>
</template>

<style scoped>
.monitor-header {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 18px;
}

.eyebrow {
  margin: 0 0 4px;
  color: var(--accent);
  font-size: 10px;
  font-weight: 800;
  letter-spacing: 0.14em;
}

.monitor-header h1 {
  margin: 0;
  font-size: 26px;
  letter-spacing: -0.03em;
}

.subtitle {
  margin: 6px 0 0;
  color: var(--muted-text);
  font-size: 13px;
}

.header-right {
  display: flex;
  align-items: center;
  gap: 10px;
}

.sampled-chip,
.version-chip {
  padding: 5px 10px;
  border: 1px solid var(--border);
  border-radius: 999px;
  background: var(--panel);
  color: var(--muted-text);
  font-size: 11px;
}

.loading-box {
  padding: 20px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--panel);
  color: var(--muted-text);
}

.monitor-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

.panel {
  position: relative;
  padding: 14px 16px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--panel);
  box-shadow: var(--shadow-soft);
  overflow: hidden;
}

.panel::before {
  content: '';
  position: absolute;
  top: 0;
  left: 0;
  right: 0;
  height: 2px;
  background: linear-gradient(90deg, var(--accent), var(--accent-2));
  opacity: 0.65;
}

.full-span {
  grid-column: 1 / -1;
}

.panel-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-bottom: 10px;
}

.panel-head h2 {
  margin: 0;
  font-size: 14.5px;
}

.layers-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 10px;
}

.layer-card {
  display: grid;
  gap: 5px;
  padding: 10px 12px;
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
  background: var(--subtle);
}

.layer-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.layer-top strong {
  font-size: 13px;
}

.layer-badge {
  padding: 2px 8px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 700;
  background: var(--muted-bg);
  color: var(--muted-text);
  white-space: nowrap;
}

.layer-badge[data-status="healthy"] {
  background: var(--healthy-soft);
  color: var(--healthy);
}

.layer-badge[data-status="degraded"],
.layer-badge[data-status="unverified"] {
  background: var(--warning-soft);
  color: var(--warning);
}

.layer-badge[data-status="unavailable"] {
  background: var(--danger-soft);
  color: var(--danger);
}

.layer-summary {
  margin: 0;
  font-size: 13px;
  font-weight: 650;
}

.layer-desc {
  color: var(--muted-text);
  font-size: 11px;
  line-height: 1.45;
}

.metrics-list {
  display: grid;
  gap: 14px;
}

.bar-row {
  display: grid;
  gap: 6px;
}

.bar-label {
  display: flex;
  justify-content: space-between;
  gap: 8px;
  font-size: 12px;
}

.bar-track {
  height: 5px;
  border-radius: 999px;
  background: var(--muted-bg);
  overflow: hidden;
}

.bar-fill {
  height: 100%;
  border-radius: 999px;
  transition: width 0.25s ease;
}

.bar-fill.healthy { background: var(--healthy); }
.bar-fill.warning { background: var(--warning); }
.bar-fill.danger { background: var(--danger); }

.sync-dl {
  display: grid;
  gap: 10px;
  margin: 0;
}

.sync-dl div {
  display: flex;
  justify-content: space-between;
  gap: 12px;
  padding-bottom: 10px;
  border-bottom: 1px solid var(--border-soft);
  font-size: 13px;
}

.sync-dl div:last-child {
  border-bottom: 0;
  padding-bottom: 0;
}

.sync-dl dt {
  color: var(--muted-text);
}

.sync-dl dd {
  margin: 0;
  font-weight: 700;
}

.ok-text { color: var(--healthy); }
.warn-text { color: var(--warning); }
.muted { color: var(--muted-text); font-size: 12px; }
.muted-empty { margin: 0; color: var(--muted-text); font-size: 13px; }

.events-list {
  display: grid;
  gap: 8px;
  max-height: 360px;
  overflow-y: auto;
}

.event-row {
  display: grid;
  grid-template-columns: 122px 104px 124px minmax(0, 1fr);
  gap: 8px;
  align-items: center;
  padding: 6px 10px;
  border-radius: 6px;
  border: 1px solid var(--border-soft);
  background: var(--subtle);
  font-size: 11.5px;
}

.event-row[data-severity="warning"] {
  border-left: 3px solid var(--warning);
}

.event-row[data-severity="error"] {
  border-left: 3px solid var(--danger);
}

.event-time { color: var(--muted-text); font-size: 11px; }
.event-target { font-weight: 700; }
.event-phase { color: var(--accent); font-weight: 650; }
.event-msg { color: var(--text-secondary); }

@media (max-width: 1050px) {
  .layers-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .monitor-grid { grid-template-columns: 1fr; }
}

@media (max-width: 640px) {
  .monitor-header { flex-direction: column; align-items: flex-start; }
  .layers-grid { grid-template-columns: 1fr; }
  .event-row { grid-template-columns: 1fr; gap: 4px; }
}
</style>
