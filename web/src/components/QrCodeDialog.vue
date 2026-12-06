<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { encodeQrMatrix, qrToSvgPath } from '../utils/qrcode'
import AppIcon from './AppIcon.vue'

const props = defineProps<{
  title: string
  subtitle?: string
  uri: string
}>()

const emit = defineEmits<{ close: [] }>()
const copied = ref(false)

const svgData = computed(() => {
  try {
    return { ok: true as const, ...qrToSvgPath(encodeQrMatrix(props.uri)) }
  } catch {
    return { ok: false as const, viewBox: '', path: '' }
  }
})

async function copyUri(): Promise<void> {
  try {
    await navigator.clipboard.writeText(props.uri)
    copied.value = true
    setTimeout(() => { copied.value = false }, 2000)
  } catch { /* ignore */ }
}

function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape') emit('close')
}

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <div class="qr-backdrop" @click.self="emit('close')">
    <section
      data-qr-dialog
      class="qr-dialog"
      role="dialog"
      aria-modal="true"
      aria-labelledby="qr-dialog-title"
    >
      <header class="qr-header">
        <div>
          <p class="eyebrow">LOCAL QR CODE</p>
          <h2 id="qr-dialog-title">{{ title }}</h2>
          <p v-if="subtitle" class="qr-sub">{{ subtitle }}</p>
        </div>
        <button type="button" class="close-btn" aria-label="关闭二维码" @click="emit('close')">
          <AppIcon name="close" :size="18" />
        </button>
      </header>

      <div class="qr-stage">
        <svg
          v-if="svgData.ok"
          data-qr-svg
          :viewBox="svgData.viewBox"
          class="qr-svg"
          role="img"
          :aria-label="`${title} 节点二维码`"
          shape-rendering="crispEdges"
        >
          <rect width="100%" height="100%" fill="#ffffff" />
          <path :d="svgData.path" fill="#0f172a" />
        </svg>
        <p v-else class="qr-error">当前连接地址过长，请直接使用下方复制按钮导入客户端。</p>
      </div>

      <p class="qr-security-note">
        <AppIcon name="shield" :size="14" />
        <span>二维码仅在浏览器本地生成，连接参数不会上传至第三方服务或保存在本地存储中。</span>
      </p>

      <footer class="qr-actions">
        <button type="button" class="secondary" @click="emit('close')">关闭</button>
        <button data-qr-copy type="button" @click="copyUri">
          <AppIcon :name="copied ? 'check' : 'copy'" :size="14" />
          <span>{{ copied ? '已复制链接' : '复制节点链接' }}</span>
        </button>
      </footer>
    </section>
  </div>
</template>

<style scoped>
.qr-backdrop {
  position: fixed;
  inset: 0;
  z-index: 60;
  display: grid;
  place-items: center;
  padding: 20px;
  background: rgba(15, 23, 42, 0.56);
  backdrop-filter: blur(4px);
}

.qr-dialog {
  width: min(380px, 100%);
  padding: 22px;
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  background: var(--panel);
  box-shadow: var(--shadow);
  display: grid;
  gap: 16px;
}

.qr-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
}

.eyebrow {
  margin: 0 0 4px;
  color: var(--accent);
  font-size: 10px;
  font-weight: 800;
  letter-spacing: 0.14em;
}

.qr-header h2 {
  margin: 0;
  font-size: 18px;
}

.qr-sub {
  margin: 4px 0 0;
  color: var(--muted-text);
  font-size: 12px;
}

.close-btn {
  width: 32px;
  height: 32px;
  min-height: 32px;
  padding: 0;
  border: 1px solid var(--border);
  border-radius: 8px;
  background: transparent;
  color: var(--muted-text);
}

.qr-stage {
  display: grid;
  place-items: center;
  padding: 18px;
  border: 1px solid var(--border-soft);
  border-radius: var(--radius-md);
  background: #ffffff;
}

.qr-svg {
  width: min(240px, 100%);
  height: auto;
  display: block;
}

.qr-error {
  margin: 0;
  color: var(--danger);
  font-size: 13px;
  text-align: center;
}

.qr-security-note {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  margin: 0;
  padding: 10px 12px;
  border-radius: 9px;
  background: var(--subtle);
  color: var(--muted-text);
  font-size: 11px;
  line-height: 1.5;
}

.qr-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}
</style>
