<script setup lang="ts">
import { computed } from 'vue'
import type { UiNoticeData } from './errorMessages'
import AppIcon, { type IconName } from './AppIcon.vue'

const props = defineProps<{ notice: UiNoticeData }>()
defineEmits<{ close: [] }>()

const iconName = computed<IconName>(() => {
  if (props.notice.kind === 'success') return 'check'
  if (props.notice.kind === 'error') return 'alert'
  if (props.notice.kind === 'progress') return 'refresh'
  return 'activity'
})
</script>

<template>
  <section
    class="ui-notice"
    :data-notice-kind="notice.kind"
    :role="notice.kind === 'error' ? 'alert' : 'status'"
  >
    <span class="notice-icon" aria-hidden="true">
      <AppIcon :name="iconName" :size="15" />
    </span>
    <div class="notice-body">
      <strong>{{ notice.title }}</strong>
      <p v-if="notice.message">{{ notice.message }}</p>
    </div>
    <button
      type="button"
      class="notice-close"
      aria-label="关闭提示"
      title="关闭提示"
      @click="$emit('close')"
    >
      <AppIcon name="close" :size="15" />
    </button>
  </section>
</template>

<style scoped>
.ui-notice {
  display: grid;
  grid-template-columns: 24px minmax(0, 1fr) 30px;
  align-items: start;
  gap: 10px;
  margin: 0;
  padding: 12px 14px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--panel);
  font-size: 13px;
  box-shadow: var(--shadow-soft);
}

.notice-icon {
  display: grid;
  place-items: center;
  width: 24px;
  height: 24px;
  border-radius: 7px;
  background: var(--subtle);
  color: var(--muted-text);
}

.notice-body strong {
  display: block;
  color: var(--text);
  font-size: 13px;
  font-weight: 700;
  line-height: 1.4;
}

.notice-body p {
  margin: 3px 0 0;
  color: var(--text-secondary);
  line-height: 1.5;
  font-size: 12px;
}

.notice-close {
  width: 28px;
  height: 28px;
  min-height: 28px;
  padding: 0;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--muted-text);
}

.notice-close:hover:not(:disabled) {
  background: var(--subtle);
  color: var(--text);
}

.ui-notice[data-notice-kind="success"] {
  border-color: color-mix(in srgb, var(--healthy) 40%, var(--border));
  background: color-mix(in srgb, var(--healthy) 8%, var(--panel));
}

.ui-notice[data-notice-kind="success"] .notice-icon {
  background: var(--healthy-soft);
  color: var(--healthy);
}

.ui-notice[data-notice-kind="error"] {
  border-color: color-mix(in srgb, var(--danger) 42%, var(--border));
  background: color-mix(in srgb, var(--danger) 8%, var(--panel));
}

.ui-notice[data-notice-kind="error"] .notice-icon {
  background: var(--danger-soft);
  color: var(--danger);
}

.ui-notice[data-notice-kind="progress"] {
  border-color: color-mix(in srgb, var(--accent) 40%, var(--border));
  background: color-mix(in srgb, var(--accent) 7%, var(--panel));
}

.ui-notice[data-notice-kind="progress"] .notice-icon {
  background: var(--accent-soft);
  color: var(--accent);
}
</style>
