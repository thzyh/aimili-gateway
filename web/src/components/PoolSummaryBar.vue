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
  <section class="hud-strip" aria-label="核心状态概览">
    <div class="hud-item" :class="{ alert: activeFaults > 0 }">
      <span class="hud-dot" :class="activeFaults > 0 ? 'danger' : 'healthy'" />
      <span class="hud-label">运行出口</span>
      <strong class="hud-num mono">{{ activeReady }}/{{ activeTotal }}</strong>
      <span class="hud-tag" :class="activeFaults > 0 ? 'danger' : 'healthy'">
        {{ activeFaults > 0 ? `${activeFaults} 故障` : '健康' }}
      </span>
      <button
        v-if="activeFaults > 0"
        type="button"
        class="hud-jump"
        @click="$emit('focus-faults')"
      >
        定位
      </button>
    </div>

    <span class="hud-sep" aria-hidden="true" />

    <div class="hud-item" :class="{ alert: standbyManual > 0 }">
      <span class="hud-dot" :class="standbyManual > 0 ? 'danger' : standbyReady === standbyTotal && standbyTotal > 0 ? 'healthy' : 'neutral'" />
      <span class="hud-label">专属热备</span>
      <strong class="hud-num mono">{{ standbyReady }}/{{ standbyTotal }}</strong>
      <span class="hud-tag" :class="standbyManual > 0 ? 'danger' : standbyReady === standbyTotal && standbyTotal > 0 ? 'healthy' : 'neutral'">
        {{ standbyManual > 0 ? `${standbyManual} 待人工` : standbyTotal > 0 ? '就绪' : '未加载' }}
      </span>
    </div>

    <span class="hud-sep" aria-hidden="true" />

    <div class="hud-item">
      <span class="hud-label">有效池</span>
      <strong class="hud-num mono">{{ validCandidates }}</strong>
      <span class="hud-sub mono">/ 官方 {{ officialTotal }} · {{ countryCount }} 国</span>
    </div>

    <span class="hud-sep" aria-hidden="true" />

    <div class="hud-item hud-right">
      <span class="hud-tag" :class="stale ? 'warning' : subscriptionReady ? 'healthy' : 'neutral'">
        <AppIcon :name="stale ? 'alert' : 'activity'" :size="11" />
        <span>{{ stale ? '可能过期' : protocol === 'vless' ? (subscriptionReady ? '订阅就绪' : '同步中') : '已同步' }}</span>
      </span>
      <span class="hud-sub mono">{{ lastSyncedLabel || '刚刚' }}</span>
    </div>
  </section>
</template>

<style scoped>
.hud-strip {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 10px 14px;
  min-height: 38px;
  margin-bottom: 12px;
  padding: 6px 12px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--panel);
  box-shadow: var(--shadow-soft);
  font-size: 12px;
}

.hud-item {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.hud-right {
  margin-left: auto;
}

.hud-sep {
  width: 1px;
  height: 14px;
  background: var(--border);
  flex: none;
}

.hud-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  flex: none;
}

.hud-dot.healthy {
  background: var(--healthy);
  box-shadow: var(--healthy-glow);
}

.hud-dot.danger {
  background: var(--danger);
  box-shadow: 0 0 8px color-mix(in srgb, var(--danger) 65%, transparent);
}

.hud-dot.neutral {
  background: var(--muted-text);
}

.hud-label {
  color: var(--muted-text);
  font-weight: 600;
}

.hud-num {
  color: var(--text);
  font-size: 13px;
  font-weight: 750;
}

.hud-sub {
  color: var(--muted-text);
  font-size: 11.5px;
}

.hud-tag {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 1px 6px;
  border-radius: 999px;
  font-size: 10.5px;
  font-weight: 650;
  white-space: nowrap;
}

.hud-tag.healthy {
  background: var(--healthy-soft);
  color: var(--healthy);
}

.hud-tag.warning {
  background: var(--warning-soft);
  color: var(--warning);
}

.hud-tag.danger {
  background: var(--danger-soft);
  color: var(--danger);
}

.hud-tag.neutral {
  background: var(--subtle);
  color: var(--muted-text);
}

.hud-jump {
  min-height: 20px;
  height: 20px;
  padding: 0 6px;
  border: 1px solid color-mix(in srgb, var(--danger) 40%, var(--border));
  border-radius: 4px;
  background: var(--danger-soft);
  color: var(--danger);
  font-size: 10.5px;
}

@media (max-width: 860px) {
  .hud-sep {
    display: none;
  }
  .hud-right {
    margin-left: 0;
  }
}
</style>
