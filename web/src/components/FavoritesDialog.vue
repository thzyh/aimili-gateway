<script setup lang="ts">
import { ref } from 'vue'
import type { FavoriteNodePayload } from '../api/client'
import AppIcon from './AppIcon.vue'
import { countryDisplayName } from './errorMessages'
import { qualityTier, qualityTooltip } from './qualityScore'

defineProps<{
  items: FavoriteNodePayload[]
  maxItems: number
  busy: boolean
}>()

const emit = defineEmits<{
  close: []
  'save-note': [id: string, note: string]
  remove: [id: string]
}>()

const editingId = ref('')
const editingNote = ref('')

function startEdit(item: FavoriteNodePayload): void {
  editingId.value = item.id
  editingNote.value = item.note || ''
}

function submitEdit(id: string): void {
  emit('save-note', id, editingNote.value.trim())
  editingId.value = ''
}

function formatTime(ts: number): string {
  if (!ts || ts <= 0) return '未知'
  return new Intl.DateTimeFormat('zh-CN', {
    month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
  }).format(new Date(ts * 1000))
}

function typeLabel(item: FavoriteNodePayload): string {
  if (item.proxy_type === 'residential') return '住宅'
  if (item.ip_quality === 'proxy') return '公开代理'
  return '机房'
}

function usageLabel(inUseBy?: string): string {
  if (!inUseBy) return ''
  if (inUseBy === 'main') return '主连接使用中'
  if (inUseBy.startsWith('slot:')) return `出口位 ${Number(inUseBy.split(':')[1]) + 1} 使用中`
  if (inUseBy.startsWith('standby:')) return `热备 ${Number(inUseBy.split(':')[1]) + 1} 占位中`
  return inUseBy
}
</script>

<template>
  <div class="dialog-backdrop" tabindex="-1" @keydown.esc="emit('close')" @click.self="emit('close')">
    <section
      data-favorites-dialog
      class="favorites-dialog"
      role="dialog"
      aria-modal="true"
      aria-labelledby="favorites-dialog-title"
      @keydown.esc="emit('close')"
    >
      <button class="dialog-close" type="button" aria-label="关闭" @click="emit('close')">
        <AppIcon name="close" :size="18" />
      </button>
      <p class="eyebrow">FAVORITE NODES</p>
      <h2 id="favorites-dialog-title">收藏节点管理 · {{ items.length }} / {{ maxItems }}</h2>
      <p class="dialog-desc">
        刷新节点池时优先探测已收藏节点并保护其不被容量裁剪；在满足国家、类型与内存护栏前提下优先参与选路和热备占位。
      </p>

      <div v-if="items.length === 0" class="empty-favs">
        暂无收藏节点。可在运行出口卡片、热备区域或候选池中点击星标 ★ 收藏优质节点。
      </div>

      <ul v-else class="fav-list">
        <li v-for="item in items" :key="item.id" class="fav-item" :data-favorite-item="item.id">
          <div class="fav-main">
            <div class="fav-head">
              <span class="country-pill">{{ item.country_short || '—' }}</span>
              <strong>{{ countryDisplayName(item.country_short, [{ code: item.country_short, name: item.country || item.country_short }]) }}</strong>
              <span class="type-pill">{{ typeLabel(item) }}</span>
              <span :class="['online-pill', item.online ? 'online' : 'offline']">
                {{ item.online ? (item.latency_ms ? `在线 · ${item.latency_ms}ms` : '在线') : '当前离线' }}
              </span>
              <span
                v-if="item.quality_score && item.quality_score > 0"
                class="fav-quality-wrap"
                :title="qualityTooltip(item.quality_score, item.quality_reasons, item.proto)"
              >
                <span :class="['quality-pill', 'mono', qualityTier(item.quality_score)]">{{ Math.round(item.quality_score) }} 分</span>
                <span v-if="item.proto" :class="['proto-pill', 'mono', item.proto]">{{ item.proto.toUpperCase() }}</span>
              </span>
              <span v-if="usageLabel(item.in_use_by)" class="usage-pill">{{ usageLabel(item.in_use_by) }}</span>
            </div>
            <div class="fav-meta mono">
              <span>IP：{{ item.exit_ip || item.ip || '—' }}</span>
              <span v-if="item.owner">· {{ item.owner }}</span>
              <span>· 最近在线：{{ formatTime(item.last_seen_at) }}</span>
            </div>
            <div v-if="editingId === item.id" class="note-editor">
              <input
                v-model="editingNote"
                data-favorite-note-input
                type="text"
                maxlength="120"
                placeholder="输入简短备注，例如：晚高峰很稳"
                @keydown.enter.prevent="submitEdit(item.id)"
              />
              <button type="button" class="btn-small primary" :disabled="busy" @click="submitEdit(item.id)">保存</button>
              <button type="button" class="btn-small" @click="editingId = ''">取消</button>
            </div>
            <div v-else class="fav-note">
              <span v-if="item.note" class="note-text">备注：{{ item.note }}</span>
              <span v-else class="note-empty">暂无备注</span>
              <button type="button" class="link-btn" :disabled="busy" @click="startEdit(item)">编辑备注</button>
            </div>
          </div>
          <button
            type="button"
            class="remove-btn"
            :data-favorite-remove="item.id"
            :disabled="busy"
            title="取消收藏"
            @click="emit('remove', item.id)"
          >
            移除
          </button>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.dialog-backdrop {
  position: fixed;
  inset: 0;
  z-index: 60;
  display: grid;
  place-items: center;
  padding: 20px;
  background: rgba(15, 23, 42, 0.56);
}
.favorites-dialog {
  position: relative;
  width: min(720px, 100%);
  max-height: 85vh;
  overflow-y: auto;
  padding: 22px;
  border: 1px solid var(--border);
  border-radius: var(--radius-lg, 14px);
  background: var(--panel);
  box-shadow: var(--shadow-soft);
}
.dialog-close {
  position: absolute;
  top: 14px;
  right: 14px;
  display: grid;
  place-items: center;
  width: 32px;
  height: 32px;
  border: 1px solid var(--border);
  border-radius: 8px;
  background: var(--subtle);
  color: var(--muted-text);
  cursor: pointer;
}
.eyebrow {
  margin: 0 0 4px;
  color: var(--accent);
  font-size: 10px;
  font-weight: 800;
  letter-spacing: 0.14em;
}
h2 {
  margin: 0;
  font-size: 19px;
}
.dialog-desc {
  margin: 8px 0 16px;
  color: var(--muted-text);
  font-size: 12.5px;
  line-height: 1.6;
}
.empty-favs {
  padding: 24px 16px;
  border: 1px dashed var(--border);
  border-radius: 10px;
  color: var(--muted-text);
  font-size: 13px;
  text-align: center;
}
.fav-list {
  display: grid;
  gap: 10px;
  margin: 0;
  padding: 0;
  list-style: none;
}
.fav-item {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 14px;
  border: 1px solid var(--border);
  border-radius: 10px;
  background: var(--subtle);
}
.fav-main {
  display: grid;
  gap: 6px;
  min-width: 0;
  flex: 1;
}
.fav-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  font-size: 13px;
}
.country-pill, .type-pill, .online-pill, .usage-pill {
  padding: 2px 7px;
  border-radius: 6px;
  font-size: 11px;
  font-weight: 650;
}
.country-pill { background: var(--panel); border: 1px solid var(--border); }
.type-pill { background: var(--panel); color: var(--muted-text); }
.online-pill.online { color: var(--healthy); background: color-mix(in srgb, var(--healthy) 12%, var(--panel)); }
.online-pill.offline { color: var(--muted-text); background: var(--panel); }
.usage-pill { color: var(--accent); background: color-mix(in srgb, var(--accent) 14%, var(--panel)); }
.fav-quality-wrap { display: inline-flex; align-items: center; gap: 4px; }
.quality-pill {
  padding: 2px 7px;
  border-radius: 6px;
  border: 1px solid var(--border);
  background: var(--panel);
  color: var(--muted-text);
  font-size: 11px;
  font-weight: 700;
}
.quality-pill.high {
  border-color: color-mix(in srgb, #10b981 42%, var(--border));
  background: color-mix(in srgb, #10b981 12%, var(--panel));
  color: #059669;
}
.quality-pill.mid {
  border-color: color-mix(in srgb, var(--accent) 42%, var(--border));
  background: color-mix(in srgb, var(--accent) 10%, var(--panel));
  color: var(--accent);
}
.proto-pill {
  padding: 1px 5px;
  border-radius: 4px;
  border: 1px solid var(--border);
  background: var(--panel);
  color: var(--muted-text);
  font-size: 10px;
  font-weight: 700;
}
.proto-pill.udp {
  border-color: color-mix(in srgb, #10b981 45%, var(--border));
  background: color-mix(in srgb, #10b981 12%, var(--panel));
  color: #059669;
}
.fav-meta {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  color: var(--muted-text);
  font-size: 11.5px;
}
.fav-note {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 12px;
}
.note-text { color: var(--text); }
.note-empty { color: var(--muted-text); }
.link-btn {
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--accent);
  font-size: 12px;
  cursor: pointer;
}
.note-editor {
  display: flex;
  gap: 6px;
  align-items: center;
}
.note-editor input {
  flex: 1;
  min-width: 0;
  height: 30px;
  padding: 0 8px;
  border: 1px solid var(--border);
  border-radius: 6px;
  background: var(--input);
  color: var(--text);
  font-size: 12px;
}
.btn-small, .remove-btn {
  height: 30px;
  padding: 0 10px;
  border: 1px solid var(--border);
  border-radius: 7px;
  background: var(--panel);
  color: var(--text);
  font-size: 12px;
  cursor: pointer;
}
.btn-small.primary {
  border-color: var(--accent);
  background: var(--accent);
  color: #fff;
}
.remove-btn {
  color: var(--danger);
  flex: none;
}
</style>
