<script setup lang="ts">
import type { CandidateCountryPayload } from '../api/client'
import { countryDisplayName } from './errorMessages'

defineProps<{ rows: CandidateCountryPayload[] }>()
</script>

<template>
  <details v-if="rows.length" class="country-availability">
    <summary>
      <span>国家可用性明细</span>
      <span class="count-pill">{{ rows.length }} 国</span>
    </summary>
    <p class="hint">已排除占用和冷却候选，并按出口 IP 去重。近期检测通过不等于永久可用，接替前仍需真实出网验证。</p>
    <div class="table-wrap">
      <table>
        <thead>
          <tr>
            <th>国家</th>
            <th>官方候选</th>
            <th>可拨号</th>
            <th>近期出网通过</th>
            <th>住宅 / 机房</th>
            <th>IP 质量合格</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="row in rows" :key="row.code" :data-country-availability="row.code">
            <td><strong>{{ countryDisplayName(row.code, rows) }}</strong></td>
            <td class="mono">{{ row.candidateCount }}</td>
            <td class="mono">{{ row.dialableCount ?? '未知' }}</td>
            <td class="mono">{{ row.freshEgressCount ?? '未知' }}</td>
            <td class="mono">{{ row.residentialCount ?? '—' }} / {{ row.datacenterCount ?? '—' }}</td>
            <td class="muted">{{ row.ipQualityPassCount == null ? '暂未启用' : row.ipQualityPassCount }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </details>
</template>

<style scoped>
.country-availability {
  margin-bottom: 16px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  padding: 12px 16px;
  background: var(--panel);
  font-size: 12px;
  box-shadow: var(--shadow-soft);
}

summary {
  display: flex;
  align-items: center;
  gap: 8px;
  cursor: pointer;
  font-weight: 700;
  color: var(--text);
  list-style: none;
}

summary::before {
  content: "▸";
  color: var(--muted-text);
  transition: transform 0.15s ease;
}

.country-availability[open] summary::before {
  transform: rotate(90deg);
}

.count-pill {
  padding: 2px 8px;
  border-radius: 999px;
  background: var(--subtle);
  color: var(--muted-text);
  font-size: 11px;
  font-weight: 700;
}

.hint {
  margin: 10px 0 12px;
  color: var(--muted-text);
  line-height: 1.6;
}

.table-wrap {
  max-height: 280px;
  overflow: auto;
  border: 1px solid var(--border-soft);
  border-radius: var(--radius-sm);
}

table {
  border-collapse: collapse;
  width: 100%;
  white-space: nowrap;
  text-align: left;
}

th,
td {
  padding: 9px 14px;
  border-bottom: 1px solid var(--border-soft);
}

th {
  background: var(--subtle);
  font-weight: 700;
  color: var(--muted-text);
}

tbody tr:last-child td {
  border-bottom: 0;
}

.muted {
  color: var(--muted-text);
}
</style>
