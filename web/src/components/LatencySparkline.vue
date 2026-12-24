<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(
  defineProps<{
    points: number[]
    healthy?: boolean
    height?: number
  }>(),
  {
    healthy: true,
    height: 44,
  },
)

const width = 220

const geometry = computed(() => {
  const vals = props.points.filter((n) => Number.isFinite(n) && n > 0)
  const h = props.height
  if (vals.length === 0) {
    const mid = h * 0.65
    return {
      line: `M 0 ${mid} L ${width} ${mid}`,
      area: `M 0 ${h} L 0 ${mid} L ${width} ${mid} L ${width} ${h} Z`,
    }
  }
  const series = vals.length === 1 ? [vals[0], vals[0]] : vals
  const min = Math.min(...series) * 0.8
  const max = Math.max(...series, min + 20) * 1.1
  const span = Math.max(max - min, 1)

  const coords = series.map((v, idx) => {
    const x = (idx / (series.length - 1)) * width
    const ratio = (v - min) / span
    const y = h - 6 - ratio * (h - 14)
    return { x: Number(x.toFixed(1)), y: Number(y.toFixed(1)) }
  })

  const line = coords
    .map((p, i) => (i === 0 ? `M ${p.x} ${p.y}` : `L ${p.x} ${p.y}`))
    .join(' ')
  const area = `${line} L ${width} ${h} L 0 ${h} Z`
  return { line, area }
})

const strokeColor = computed(() => (props.healthy ? '#00F0FF' : '#FFB84D'))
const gradId = computed(() => `spark-${props.healthy ? 'ok' : 'warn'}-${props.height}`)
</script>

<template>
  <svg
    :viewBox="`0 0 ${width} ${height}`"
    class="w-full overflow-visible"
    :style="{ height: `${height}px` }"
    preserveAspectRatio="none"
    aria-hidden="true"
  >
    <defs>
      <linearGradient :id="gradId" x1="0" y1="0" x2="0" y2="1">
        <stop offset="0%" :stop-color="strokeColor" stop-opacity="0.32" />
        <stop offset="100%" :stop-color="strokeColor" stop-opacity="0.01" />
      </linearGradient>
    </defs>
    <path :d="geometry.area" :fill="`url(#${gradId})`" />
    <path
      :d="geometry.line"
      fill="none"
      :stroke="strokeColor"
      stroke-width="2"
      stroke-linecap="round"
      stroke-linejoin="round"
    />
  </svg>
</template>
