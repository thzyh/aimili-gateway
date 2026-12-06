<script setup lang="ts">
import AppIcon from './AppIcon.vue'

defineProps<{
  activeReady: number
  activeTotal: number
  activeFaults: number
  standbyReady: number
  standbyTotal: number
  standbyManual: number
  validCandidates: number | string
  countryCount: number
  officialTotal: number
  subscriptionReady: boolean
  protocol: 'vless' | 'socks5h'
  stale?: boolean
  lastSyncedLabel?: string
}>()

defineEmits<{ 'focus-faults': [] }>()
</script>

<template>
  <section class="kpi-grid" aria-label="核心状态概览">
    <article class="kpi-card" :class="{ alert: activeFaults > 0 }">
      <div class="kpi-top">
        <span class="kpi-label">固定运行出口</span>
        <span class="kpi-badge" :class="activeFaults > 0 ? 'danger' : 'healthy'">
          {{ activeFaults > 0 ? `${activeFaults} 故障` : '全部健康' }}
        </span>
      </div>
      <div class="kpi-value mono">
        <strong>{{ activeReady }}</strong>
        <span>/ {{ activeTotal }}</span>
      </div>
      <div class="kpi-foot">
        <span>公网端口与固定入站保持不变</span>
        <button
          v-if="activeFaults > 0"
          type="button"
          class="kpi-link"
          @click="$emit('focus-faults')"
        >
          查看故障
        </button>
      </div>
    </article>

    <article class="kpi-card" :class="{ alert: standbyManual > 0 }">
      <div class="kpi-top">
        <span class="kpi-label">一对一专属热备</span>
        <span class="kpi-badge" :class="standbyManual > 0 ? 'danger' : standbyReady === standbyTotal && standbyTotal > 0 ? 'healthy' : 'neutral'">
          {{ standbyManual > 0 ? `${standbyManual} 待人工` : standbyTotal > 0 ? `${standbyReady}/${standbyTotal} 就绪` : '未加载' }}
        </span>
      </div>
      <div class="kpi-value mono">
        <strong>{{ standbyReady }}</strong>
        <span>/ {{ standbyTotal }}</span>
      </div>
      <div class="kpi-foot">
        <span>故障确认后优先晋升已验证热备</span>
      </div>
    </article>

    <article class="kpi-card">
      <div class="kpi-top">
        <span class="kpi-label">候选节点池</span>
        <span class="kpi-badge neutral">{{ countryCount }} 个国家</span>
      </div>
      <div class="kpi-value mono">
        <strong>{{ validCandidates }}</strong>
        <span>/ 官方 {{ officialTotal }}</span>
      </div>
      <div class="kpi-foot">
        <span>已去重并经过本机可用性探测</span>
      </div>
    </article>

    <article class="kpi-card">
      <div class="kpi-top">
        <span class="kpi-label">{{ protocol === 'vless' ? '订阅与同步' : '代理池同步' }}</span>
        <span class="kpi-badge" :class="stale ? 'warning' : subscriptionReady ? 'healthy' : 'neutral'">
          <AppIcon :name="stale ? 'alert' : 'activity'" :size="12" />
          <span>{{ stale ? '数据可能过期' : subscriptionReady ? '订阅就绪' : '同步中' }}</span>
        </span>
      </div>
      <div class="kpi-value kpi-sync">
        <strong>{{ lastSyncedLabel || '刚刚更新' }}</strong>
      </div>
      <div class="kpi-foot">
        <span>后台自动对账与动态间隔刷新</span>
      </div>
    </article>
  </section>
</template>

<style scoped>
.kpi-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 12px;
  margin-bottom: 18px;
}

.kpi-card {
  display: grid;
  gap: 8px;
  padding: 15px 16px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--panel);
  box-shadow: var(--shadow-soft);
}

.kpi-card.alert {
  border-color: color-mix(in srgb, var(--danger) 40%, var(--border));
}

.kpi-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.kpi-label {
  color: var(--muted-text);
  font-size: 12px;
  font-weight: 650;
}

.kpi-badge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 3px 8px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 700;
  white-space: nowrap;
}

.kpi-badge.healthy {
  background: var(--healthy-soft);
  color: var(--healthy);
}

.kpi-badge.warning {
  background: var(--warning-soft);
  color: var(--warning);
}

.kpi-badge.danger {
  background: var(--danger-soft);
  color: var(--danger);
}

.kpi-badge.neutral {
  background: var(--subtle);
  color: var(--muted-text);
}

.kpi-value {
  display: flex;
  align-items: baseline;
  gap: 5px;
}

.kpi-value strong {
  font-size: 26px;
  line-height: 1.1;
  letter-spacing: -0.03em;
  color: var(--text);
}

.kpi-value span {
  font-size: 13px;
  color: var(--muted-text);
  font-weight: 600;
}

.kpi-sync strong {
  font-size: 18px;
}

.kpi-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  color: var(--muted-text);
  font-size: 11px;
}

.kpi-link {
  min-height: 22px;
  padding: 0 7px;
  border: 1px solid color-mix(in srgb, var(--danger) 40%, var(--border));
  border-radius: 6px;
  background: var(--danger-soft);
  color: var(--danger);
  font-size: 11px;
}

@media (max-width: 1100px) {
  .kpi-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (max-width: 560px) {
  .kpi-grid {
    grid-template-columns: 1fr;
  }
}
</style>
