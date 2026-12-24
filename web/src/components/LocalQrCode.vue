<script setup lang="ts">
import { computed } from 'vue'
import { encodeQrMatrix, qrToSvgPath } from '../utils/qrcode'

const props = withDefaults(
  defineProps<{
    value: string
    size?: number
  }>(),
  {
    size: 164,
  },
)

const qr = computed(() => {
  const text = (props.value ?? '').trim()
  if (!text) return null
  try {
    const matrix = encodeQrMatrix(text)
    return qrToSvgPath(matrix, 3)
  } catch {
    return null
  }
})
</script>

<template>
  <div
    class="inline-flex aspect-square max-w-full items-center justify-center rounded-xl bg-white p-2.5 shadow-md"
    :style="{ width: `${size}px`, height: `${size}px` }"
  >
    <svg
      v-if="qr"
      :viewBox="qr.viewBox"
      class="h-full w-full"
      shape-rendering="crispEdges"
      role="img"
      aria-label="客户端订阅二维码"
    >
      <path :d="qr.path" fill="#040814" />
    </svg>
    <span v-else class="text-xs text-slate-500">暂无二维码</span>
  </div>
</template>
