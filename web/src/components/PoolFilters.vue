<script setup lang="ts">
import type { ProxyType } from '../api/client'
import AppIcon from './AppIcon.vue'
import type { PoolStatusGroup } from './poolStatus'

defineProps<{
  countries: { code: string; name: string; count: number }[]
  officialCountries: { code: string; name: string; count: number }[]
  country: string
  supplementCountry: string
  proxyType: '' | ProxyType
  status: '' | PoolStatusGroup
  sort: string
  search?: string
  favoritesOnly?: boolean
  favoritesCount?: number
}>()

const emit = defineEmits<{
  country: [value: string]
  supplementCountry: [value: string]
  proxyType: [value: '' | ProxyType]
  status: [value: '' | PoolStatusGroup]
  sort: [value: string]
  search: [value: string]
  'update:favoritesOnly': [value: boolean]
  'open-favorites': []
}>()
</script>

<template>
  <div class="filters" aria-label="节点筛选">
    <label class="search-box">
      <AppIcon name="search" :size="14" class="search-icon" />
      <input
        data-search-filter
        type="search"
        :value="search ?? ''"
        placeholder="搜索 IP / 国家 / ID"
        aria-label="关键词搜索节点"
        @input="emit('search', ($event.target as HTMLInputElement).value)"
      />
    </label>
    <select
      data-country-filter
      class="country-filter"
      :value="country"
      aria-label="现有国家"
      @change="emit('country', ($event.target as HTMLSelectElement).value)"
    >
      <option value="">现有国家：全部</option>
      <option v-for="item in countries" :key="item.code" :value="item.code">
        {{ item.name || item.code }}（{{ item.count }} 个节点）
      </option>
    </select>
    <select
      data-country-supplement
      class="country-filter"
      :value="supplementCountry"
      aria-label="补充国家"
      @change="emit('supplementCountry', ($event.target as HTMLSelectElement).value)"
    >
      <option value="">补充国家</option>
      <option v-for="item in officialCountries" :key="item.code" :value="item.code">
        {{ item.name || item.code }}（{{ item.count }} 个官方节点）
      </option>
    </select>
    <select
      :value="proxyType"
      aria-label="IP 类型"
      @change="emit('proxyType', ($event.target as HTMLSelectElement).value as '' | ProxyType)"
    >
      <option value="">全部类型</option>
      <option value="residential">住宅</option>
      <option value="datacenter">公开代理 / 机房</option>
    </select>
    <select
      data-status-filter
      :value="status"
      aria-label="状态"
      @change="emit('status', ($event.target as HTMLSelectElement).value as '' | PoolStatusGroup)"
    >
      <option value="">全部状态</option>
      <option value="standby">可选节点</option>
      <option value="ready">已启用</option>
      <option value="processing">处理中</option>
      <option value="fault">故障</option>
    </select>
    <select
      data-sort-filter
      :value="sort"
      aria-label="排序"
      @change="emit('sort', ($event.target as HTMLSelectElement).value)"
    >
      <option value="latency">延迟从低到高</option>
      <option value="quality">按优选评分排序</option>
      <option value="country">按国家排序</option>
      <option value="updated">最近检测优先</option>
    </select>
    <button
      type="button"
      data-favorites-only
      :class="['fav-filter-btn', { active: favoritesOnly }]"
      :aria-pressed="!!favoritesOnly"
      title="只显示已收藏的候选节点"
      @click="emit('update:favoritesOnly', !favoritesOnly)"
    >
      ★ 仅看收藏
    </button>
    <button
      type="button"
      data-open-favorites
      class="fav-manage-btn"
      title="查看与管理全部收藏节点（含当前离线收藏）"
      @click="emit('open-favorites')"
    >
      收藏管理<span v-if="typeof favoritesCount === 'number'" class="mono"> ({{ favoritesCount }})</span>
    </button>
  </div>
</template>

<style scoped>
.filters {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  min-width: 0;
  flex: 1;
}

.search-box {
  position: relative;
  display: flex;
  align-items: center;
  flex: 1 1 170px;
  min-width: 150px;
}

.search-icon {
  position: absolute;
  left: 10px;
  color: var(--muted-text);
  pointer-events: none;
}

.search-box input {
  width: 100%;
  height: 36px;
  padding: 0 10px 0 32px;
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
  background: var(--input);
  color: var(--text);
  font: inherit;
  font-size: 13px;
}

.fav-filter-btn,
.fav-manage-btn {
  height: 36px;
  padding: 0 11px;
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
  background: var(--panel);
  color: var(--text);
  font: inherit;
  font-size: 12.5px;
  font-weight: 600;
  white-space: nowrap;
  cursor: pointer;
}

.fav-filter-btn.active {
  border-color: var(--warning);
  background: color-mix(in srgb, var(--warning) 15%, var(--panel));
  color: var(--warning);
}

.filters select {
  height: 36px;
  min-width: 112px;
  padding: 0 26px 0 11px;
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
  background: var(--input);
  color: var(--text);
  font: inherit;
  font-size: 13px;
}

.filters select.country-filter {
  flex: 1 1 168px;
  min-width: 140px;
}

@media (max-width: 640px) {
  .filters {
    display: grid;
    grid-template-columns: 1fr 1fr;
  }

  .search-box {
    grid-column: 1 / -1;
  }

  .filters select {
    min-width: 0;
    width: 100%;
  }
}
</style>
