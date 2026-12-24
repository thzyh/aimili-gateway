<script setup lang="ts">
import { onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { Save, Star, Trash2, X } from 'lucide-vue-next'
import CountryFlag from './CountryFlag.vue'
import { countryLabel, slotDisplayLabel, type FavoriteView } from '../api/v2'

const props = defineProps<{
  favorites: FavoriteView[]
  slotIds: string[]
  busy?: boolean
}>()

const emit = defineEmits<{
  close: []
  saveNote: [nodeId: string, note: string]
  remove: [fav: FavoriteView]
  assignSlot: [slotId: string, nodeId: string]
}>()

const drafts = reactive<Record<string, string>>({})
const targetSlot = ref(props.slotIds[0] || 'slot-1')

function noteValue(fav: FavoriteView): string {
  if (!(fav.node_id in drafts)) {
    drafts[fav.node_id] = fav.note || ''
  }
  return drafts[fav.node_id]
}

function onKeydown(evt: KeyboardEvent) {
  if (evt.key === 'Escape') emit('close')
}

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-[#020612]/80 p-4 backdrop-blur-sm"
    role="dialog"
    aria-modal="true"
    @click.self="emit('close')"
  >
    <div class="hud-card flex max-h-[82vh] w-full max-w-2xl flex-col overflow-hidden shadow-2xl">
      <div class="flex flex-wrap items-center justify-between gap-3 border-b border-[#00F0FF]/18 px-5 py-4">
        <div class="flex items-center gap-2">
          <Star class="h-4 w-4 fill-[#FFB84D] text-[#FFB84D]" />
          <h3 class="text-sm font-semibold text-[#EAF6FF]">收藏节点管理</h3>
          <span class="tabular-nums rounded-full border border-[#FFB84D]/35 bg-[#FFB84D]/10 px-2 py-0.5 text-xs text-[#FFB84D]">
            共 {{ favorites.length }} 条
          </span>
        </div>

        <div class="flex items-center gap-2">
          <select
            v-model="targetSlot"
            aria-label="指定应用出口"
            class="h-8 cursor-pointer rounded-lg border border-[#00F0FF]/25 bg-[#040814]/90 px-2.5 text-xs text-[#00F0FF] outline-none"
          >
            <option v-for="sid in slotIds" :key="sid" :value="sid">
              目标：{{ slotDisplayLabel(sid) }}
            </option>
          </select>
          <button
            type="button"
            aria-label="关闭弹窗"
            class="inline-flex h-8 w-8 cursor-pointer items-center justify-center rounded-lg border border-[#00F0FF]/20 bg-[#040814]/80 text-[#8EA9C9] transition hover:border-[#00F0FF]/60 hover:text-[#EAF6FF]"
            @click="emit('close')"
          >
            <X class="h-4 w-4" />
          </button>
        </div>
      </div>

      <div class="flex-1 overflow-y-auto px-5 py-4">
        <div v-if="favorites.length === 0" class="py-10 text-center text-xs text-[#8EA9C9]">
          暂无收藏节点。可在候选节点池点击星标收藏，收藏节点将置顶保护且支持离线查看与备注。
        </div>

        <div v-else class="flex flex-col gap-3">
          <div
            v-for="fav in favorites"
            :key="fav.node_id"
            class="rounded-xl border border-[#00F0FF]/15 bg-[#040814]/65 p-3.5"
          >
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex flex-wrap items-center gap-2">
                <CountryFlag :code="fav.country" />
                <span class="text-xs font-semibold text-[#EAF6FF]">{{ countryLabel(fav.country) }}</span>
                <span class="tabular-nums text-xs text-[#8EA9C9]">{{ fav.ip }}</span>
                <span
                  class="rounded border px-1.5 py-0.5 text-[10px]"
                  :class="
                    fav.online
                      ? 'border-[#00FF9D]/35 bg-[#00FF9D]/10 text-[#00FF9D]'
                      : 'border-[#5B7699]/35 bg-[#0A1428] text-[#8EA9C9]'
                  "
                >
                  {{ fav.online ? `在线 · ${fav.quality_score}分` : '暂时离线' }}
                </span>
              </div>

              <div class="flex items-center gap-1.5">
                <button
                  v-if="fav.online"
                  type="button"
                  :disabled="busy"
                  class="inline-flex h-7 cursor-pointer items-center rounded-md border border-[#00FF9D]/35 bg-[#00FF9D]/12 px-2.5 text-[11px] font-medium text-[#00FF9D] transition hover:bg-[#00FF9D]/25 disabled:opacity-50"
                  @click="emit('assignSlot', targetSlot, fav.node_id)"
                >
                  设为{{ slotDisplayLabel(targetSlot) }}
                </button>
                <button
                  type="button"
                  :disabled="busy"
                  class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border border-[#FF4D7D]/30 bg-[#FF4D7D]/10 px-2 text-[11px] text-[#FF4D7D] transition hover:bg-[#FF4D7D]/20 disabled:opacity-50"
                  @click="emit('remove', fav)"
                >
                  <Trash2 class="h-3 w-3" />
                  移除
                </button>
              </div>
            </div>

            <div class="mt-2.5 flex items-center gap-2">
              <input
                :value="noteValue(fav)"
                type="text"
                placeholder="输入备注（如：日本晚高峰稳定、可看流媒体）"
                class="h-8 w-full rounded-lg border border-[#00F0FF]/18 bg-[#040814]/90 px-2.5 text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
                @input="drafts[fav.node_id] = ($event.target as HTMLInputElement).value"
              />
              <button
                type="button"
                :disabled="busy"
                class="inline-flex h-8 shrink-0 cursor-pointer items-center gap-1 rounded-lg border border-[#00F0FF]/35 bg-[#00F0FF]/12 px-3 text-xs font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/24 disabled:opacity-50"
                @click="emit('saveNote', fav.node_id, drafts[fav.node_id] ?? '')"
              >
                <Save class="h-3.5 w-3.5" />
                保存备注
              </button>
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
