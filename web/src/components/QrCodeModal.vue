<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { Check, Copy, X } from 'lucide-vue-next'
import LocalQrCode from './LocalQrCode.vue'

const props = defineProps<{
  title: string
  subtitle?: string
  uri: string
}>()

const emit = defineEmits<{
  close: []
}>()

const copied = ref(false)

async function copyUri() {
  if (!props.uri) return
  try {
    await navigator.clipboard.writeText(props.uri)
    copied.value = true
    setTimeout(() => {
      copied.value = false
    }, 1800)
  } catch {
    // ignore
  }
}

function onKeydown(evt: KeyboardEvent) {
  if (evt.key === 'Escape') emit('close')
}

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-[#020612]/78 p-4 backdrop-blur-sm"
    role="dialog"
    aria-modal="true"
    @click.self="emit('close')"
  >
    <div class="hud-card w-full max-w-md p-5 shadow-2xl">
      <div class="mb-4 flex items-start justify-between gap-3">
        <div>
          <h3 class="text-sm font-semibold text-[#EAF6FF]">{{ title }}</h3>
          <p v-if="subtitle" class="mt-0.5 text-xs text-[#8EA9C9]">{{ subtitle }}</p>
        </div>
        <button
          type="button"
          aria-label="关闭弹窗"
          class="inline-flex h-8 w-8 cursor-pointer items-center justify-center rounded-lg border border-[#00F0FF]/20 bg-[#040814]/80 text-[#8EA9C9] transition hover:border-[#00F0FF]/60 hover:text-[#EAF6FF]"
          @click="emit('close')"
        >
          <X class="h-4 w-4" />
        </button>
      </div>

      <div class="mb-4 flex flex-col items-center justify-center rounded-xl border border-[#00F0FF]/18 bg-[#040814]/70 py-5">
        <LocalQrCode :value="uri" :size="184" />
        <p class="mt-2.5 text-[11px] text-[#8EA9C9]">使用客户端扫描上方二维码，或复制下方链接</p>
      </div>

      <div class="flex items-center gap-2">
        <input
          type="text"
          readonly
          :value="uri"
          class="tabular-nums h-9 w-full truncate rounded-lg border border-[#00F0FF]/22 bg-[#040814]/85 px-3 text-xs text-[#8EA9C9] outline-none"
          aria-label="节点分享链接"
        />
        <button
          type="button"
          class="inline-flex h-9 shrink-0 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/40 bg-[#00F0FF]/15 px-3.5 text-xs font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/25"
          @click="copyUri"
        >
          <Check v-if="copied" class="h-3.5 w-3.5 text-[#00FF9D]" />
          <Copy v-else class="h-3.5 w-3.5" />
          {{ copied ? '已复制' : '复制' }}
        </button>
      </div>
    </div>
  </div>
</template>
