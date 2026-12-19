<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { APIError, apiFetch, type RecoveryPayload, type RecoverySettingsPayload } from '../api/client'

const state = ref<RecoveryPayload | null>(null)
const draft = ref<RecoverySettingsPayload | null>(null)
const busy = ref(false)
const message = ref('')
const failed = ref(false)
let alive = true
let retryTimer: ReturnType<typeof setTimeout> | undefined
let retryCount = 0
const maxLoadRetries = 4

const fieldGroups = [
  {
    title: '健康探测与故障判定',
    items: [
      ['failureThreshold', '活动出口连续失败次数', '连续失败才提升备用，避免瞬时抖动。'],
      ['healthIntervalSeconds', '活动出口检测间隔（秒）', '每条活动出口的真实出网检测周期。'],
      ['standbyIntervalSeconds', '备用检测间隔（秒）', '保持热备就绪；接替前仍再次验证。'],
      ['standbyFailureThreshold', '备用连续失败次数', '确认失效后开始重新补齐。'],
    ] as const,
  },
  {
    title: '拨号并发与新鲜度窗口',
    items: [
      ['dialTimeoutSeconds', '单次拨号超时（秒）', '候选 OpenVPN 握手等待上限。'],
      ['candidatesPerRound', '每轮候选上限', '逐个验证，住宅优先、机房兜底。'],
      ['maxConcurrentDials', '最多并发恢复数', '同时补齐的出口数，仍受 VPS 实时资源限制。'],
      ['freshnessSeconds', '检测新鲜度窗口（秒）', '国家“近期出网通过”统计使用的时间窗口。'],
    ] as const,
  },
  {
    title: '退避冷却与恢复预算',
    items: [
      ['retryInitialSeconds', '首次重试间隔（秒）', '失败后暂停，再开始下一轮。'],
      ['retryMaxSeconds', '最大重试间隔（秒）', '指数退避的上限。'],
      ['candidateCooldownSeconds', '失败候选冷却（秒）', '冷却期间不再自动选中同一候选（支持跨槽位分级退避）。'],
      ['recoveryBudgetSeconds', '恢复总时间预算（秒）', '达到预算后暂停并等待人工重试或冷却复评，不无限消耗资源。'],
    ] as const,
  },
]

function isTransientLoadError(error: unknown): boolean {
  if (error instanceof APIError && [502, 503, 504].includes(error.status)) return true
  if (error instanceof TypeError) return true
  if (error instanceof Error && ['connection_failed', 'timeout', 'invalid_error_response'].includes(error.message.trim())) return true
  return false
}

async function load() {
  if (!alive) return
  try {
    const result = await apiFetch<RecoveryPayload>('/api/v1/settings/recovery')
    if (!alive) return
    if (result?.settings) {
      state.value = result
      draft.value = {
        ...result.settings,
        autoPromoteFavoriteStandby: result.settings.autoPromoteFavoriteStandby ?? true,
        preferResidentialRefresh: result.settings.preferResidentialRefresh ?? true,
      }
      message.value = ''
      failed.value = false
      retryCount = 0
    }
  } catch (error) {
    if (!alive) return
    if (isTransientLoadError(error)) {
      if (retryCount < maxLoadRetries) {
        retryCount += 1
        message.value = '出口引擎正在重启或暂未就绪，将在几秒后自动重试…'
        failed.value = false
        retryTimer = setTimeout(() => void load(), 3000)
        return
      }
      message.value = '暂时无法连接出口引擎，请稍后刷新页面重试。'
      failed.value = true
      return
    }
    message.value = '当前出口引擎未提供恢复策略接口，请在检测更新中升级整套项目后重试。'
    failed.value = true
  }
}

async function save() {
  if (!draft.value || busy.value) return
  busy.value = true
  failed.value = false
  try {
    const result = await apiFetch<RecoveryPayload>('/api/v1/settings/recovery', {
      method: 'PUT',
      body: JSON.stringify({ settings: draft.value }),
    })
    state.value = result
    draft.value = { ...result.settings }
    message.value = '恢复策略已保存，后续检测与恢复使用新设置。'
  } catch {
    failed.value = true
    message.value = '保存失败：请检查数值范围、最大重试间隔是否小于首次间隔，以及恢复预算是否小于拨号超时。原设置未被替换。'
  } finally {
    busy.value = false
  }
}

onMounted(() => void load())
onUnmounted(() => {
  alive = false
  if (retryTimer) clearTimeout(retryTimer)
})
</script>

<template>
  <section class="recovery-panel" data-recovery-settings>
    <header>
      <div>
        <p class="eyebrow">RECOVERY POLICY</p>
        <h2>故障恢复与专属热备</h2>
      </div>
      <strong v-if="state" class="counts mono">{{ state.activeTargetCount }} 活动 / {{ state.standbyTargetCount }} 备用</strong>
    </header>
    <p class="description">每条活动出口自动绑定一个专属备用。故障时先提升已验证热备，再后台补齐；当前国家优先，住宅优先，资源压力大时延后拨号。</p>
    <p class="quality">IP 质量检测暂未启用，合格数量为未知。活动数量在“运行容量”中修改，备用数量随活动数量自动对应。</p>
    <p v-if="message" role="status" class="status-banner" :class="{ error: failed }">{{ message }}</p>

    <form v-if="draft && state" @submit.prevent="save">
      <div class="group-stack">
        <fieldset v-for="group in fieldGroups" :key="group.title" class="field-group">
          <legend>{{ group.title }}</legend>
          <div class="fields">
            <label v-for="[key, label, help] in group.items" :key="key">
              <span>{{ label }}</span>
              <input
                v-model.number="draft[key]"
                :data-recovery-field="key"
                type="number"
                step="1"
                :min="state.bounds[key]?.[0]"
                :max="state.bounds[key]?.[1]"
                required
              />
              <small>{{ help }}<span v-if="state.bounds[key]"> 范围 {{ state.bounds[key][0] }}–{{ state.bounds[key][1] }}。</span></small>
            </label>
          </div>
        </fieldset>
      </div>

      <div class="toggles">
        <label class="toggle-item">
          <input v-model="draft.allowCrossCountry" type="checkbox" />
          <span>本国候选耗尽后允许跨国兜底</span>
        </label>
        <label class="toggle-item">
          <input v-model="draft.allowDatacenter" type="checkbox" />
          <span>住宅候选耗尽后允许机房兜底</span>
        </label>
        <label class="toggle-item">
          <input v-model="draft.autoPromoteFavoriteStandby" data-recovery-field="autoPromoteFavoriteStandby" type="checkbox" />
          <span>收藏节点重新上线时，自动优先占位非收藏热备（同策略且受内存与 30 分钟防抖保护）</span>
        </label>
        <label class="toggle-item">
          <input v-model="draft.preferResidentialRefresh" data-recovery-field="preferResidentialRefresh" type="checkbox" />
          <span>刷新与保留优先住宅节点（拨号前预分类住宅优先；新住宅自动顶替旧机房，剩余空位允许高分机房补齐）</span>
        </label>
      </div>

      <footer>
        <span>停止或删除出口会释放它的备用；现有活动连接不会因资源上限下降而被删除。</span>
        <button :disabled="busy">{{ busy ? '正在保存…' : '保存恢复策略' }}</button>
      </footer>
    </form>
  </section>
</template>

<style scoped>
.recovery-panel {
  grid-column: 1 / -1;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--panel);
  padding: 24px;
  min-width: 0;
  box-shadow: var(--shadow-soft);
}

header,
footer {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 16px;
}

.eyebrow {
  margin: 0 0 5px;
  color: var(--accent);
  font-size: 10px;
  letter-spacing: 0.14em;
  font-weight: 800;
}

h2 {
  margin: 0;
  font-size: 18px;
}

.counts {
  white-space: nowrap;
  padding: 4px 10px;
  border-radius: 999px;
  background: var(--healthy-soft);
  color: var(--healthy);
  font-size: 12px;
}

.description,
.quality,
small,
footer span {
  font-size: 12px;
  line-height: 1.6;
  color: var(--muted-text);
}

.quality {
  padding: 10px 12px;
  background: var(--subtle);
  border-radius: 9px;
}

.status-banner {
  padding: 10px 12px;
  border-radius: 9px;
  background: var(--healthy-soft);
  color: var(--healthy);
  font-size: 12px;
  font-weight: 650;
}

.status-banner.error {
  background: var(--danger-soft);
  color: var(--danger);
}

.group-stack {
  display: grid;
  gap: 16px;
  margin: 18px 0;
}

.field-group {
  margin: 0;
  padding: 16px;
  border: 1px solid var(--border-soft);
  border-radius: 10px;
  background: color-mix(in srgb, var(--subtle) 45%, var(--panel));
}

.field-group legend {
  padding: 0 8px;
  color: var(--text-secondary);
  font-size: 12px;
  font-weight: 750;
}

.fields {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 14px;
}

.fields label {
  display: grid;
  align-content: start;
  gap: 6px;
  font-size: 12px;
  font-weight: 700;
}

.fields input {
  width: 100%;
  min-width: 0;
  height: 38px;
  padding: 0 10px;
  border: 1px solid var(--border);
  border-radius: 8px;
  background: var(--input);
  color: var(--text);
  font: inherit;
}

small {
  font-weight: 400;
}

.toggles {
  display: flex;
  flex-wrap: wrap;
  gap: 16px;
  margin: 16px 0;
}

.toggle-item {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  border: 1px solid var(--border);
  border-radius: 9px;
  background: var(--subtle);
  font-size: 13px;
  font-weight: 600;
  cursor: pointer;
}

footer {
  border-top: 1px solid var(--border-soft);
  padding-top: 16px;
}

button {
  flex-shrink: 0;
}

@media (max-width: 1120px) {
  .fields {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (max-width: 640px) {
  .fields {
    grid-template-columns: 1fr;
  }

  header,
  footer {
    align-items: flex-start;
    flex-direction: column;
  }
}
</style>
