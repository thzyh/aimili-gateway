<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { KeyRound, Save, Server } from 'lucide-vue-next'
import CyberShell from '../components/CyberShell.vue'
import { useGateway } from '../composables/useGateway'
import { v2Api } from '../api/v2'

const { state, loadAll, pushNotice, recordOverview } = useGateway()

const slotCount = ref(4)
const standbyMode = ref<'shared' | 'dedicated'>('shared')
const sharedStandbySize = ref(2)
const poolCapacity = ref(72)
const savingRouter = ref(false)

const domain = ref('')
const publicHost = ref('')
const savingSub = ref(false)

function syncFromState() {
  const r = state.overview?.router
  if (r) {
    slotCount.value = r.active_slot_count || 4
    standbyMode.value = r.standby_mode || 'shared'
    sharedStandbySize.value = r.shared_standby_size || 2
  }
  if (state.subInfo) {
    domain.value = state.subInfo.domain || ''
    publicHost.value = state.subInfo.public_host || ''
  }
}

watch(() => [state.overview, state.subInfo], syncFromState, { immediate: true })

onMounted(async () => {
  if (!state.overview) {
    await loadAll()
  }
  syncFromState()
})

async function saveRouterSettings() {
  savingRouter.value = true
  try {
    await v2Api.updateStandbyAndCapacity({
      slot_count: slotCount.value,
      standby_mode: standbyMode.value,
      shared_standby_size: sharedStandbySize.value,
      pool_capacity: poolCapacity.value,
    })
    recordOverview(await v2Api.overview())
    state.subInfo = await v2Api.subscriptionInfo().catch(() => state.subInfo)
    pushNotice('success', '出口容量与热备策略已保存并即时生效')
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '保存路由设置失败')
  } finally {
    savingRouter.value = false
  }
}

async function saveSubSettings(rotateToken = false) {
  savingSub.value = true
  try {
    await v2Api.updateSubscriptionSettings({
      domain: domain.value.trim(),
      public_host: publicHost.value.trim(),
      rotate_token: rotateToken,
    })
    state.subInfo = await v2Api.subscriptionInfo()
    pushNotice('success', rotateToken ? '订阅密钥已轮换，请重新导入客户端订阅' : '域名与订阅地址配置已保存')
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '保存订阅配置失败')
  } finally {
    savingSub.value = false
  }
}
</script>

<template>
  <CyberShell>
    <div class="mx-auto flex max-w-4xl flex-col gap-5">
      <div>
        <h1 class="text-base font-semibold text-[#EAF6FF]">系统设置</h1>
        <p class="mt-0.5 text-xs text-[#8EA9C9]">
          调整活跃出口数量、热备架构以及原生 ACME 域名与三端订阅出口（零 3x-ui、零 Caddy）
        </p>
      </div>

      <!-- 出口容量与热备设置 -->
      <section class="hud-card p-5">
        <div class="mb-4 flex items-center gap-2">
          <Server class="h-4 w-4 text-[#00F0FF]" />
          <h2 class="text-sm font-semibold text-[#EAF6FF]">出口数量与热备模式</h2>
        </div>

        <form class="grid grid-cols-1 gap-4 sm:grid-cols-2" @submit.prevent="saveRouterSettings">
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">活跃出口槽位数（推荐 512 MiB 小机 3～5 条）</span>
            <input
              v-model.number="slotCount"
              type="number"
              min="1"
              max="8"
              class="tabular-nums rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 py-2 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">热备运行模式</span>
            <select
              v-model="standbyMode"
              class="cursor-pointer rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 py-2 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            >
              <option value="shared">共享热备池（最省内存，推荐）</option>
              <option value="dedicated">1:1 专属热备（每条出口独立热备）</option>
            </select>
          </label>

          <label v-if="standbyMode === 'shared'" class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">共享热备池预热条数</span>
            <input
              v-model.number="sharedStandbySize"
              type="number"
              min="1"
              max="4"
              class="tabular-nums rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 py-2 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">候选节点池容量上限</span>
            <input
              v-model.number="poolCapacity"
              type="number"
              min="16"
              max="200"
              class="tabular-nums rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 py-2 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <div class="sm:col-span-2">
            <button
              type="submit"
              :disabled="savingRouter"
              class="inline-flex cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/45 bg-[#00FF9D]/15 px-4 py-2 text-xs font-semibold text-[#00FF9D] transition hover:bg-[#00FF9D]/25 disabled:opacity-50"
            >
              <Save class="h-3.5 w-3.5" />
              {{ savingRouter ? '保存中…' : '保存并立即生效' }}
            </button>
          </div>
        </form>
      </section>

      <!-- 域名与三端订阅配置 -->
      <section class="hud-card p-5">
        <div class="mb-4 flex items-center gap-2">
          <KeyRound class="h-4 w-4 text-[#00F0FF]" />
          <h2 class="text-sm font-semibold text-[#EAF6FF]">原生 HTTPS 域名与订阅出口</h2>
        </div>

        <form class="grid grid-cols-1 gap-4 sm:grid-cols-2" @submit.prevent="saveSubSettings(false)">
          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">直连 ACME 域名（用于自动 HTTPS 与 Hysteria2 证书复用）</span>
            <input
              v-model="domain"
              type="text"
              placeholder="例如 xjp.zyhzyh.ccwu.cc"
              class="tabular-nums rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 py-2 text-sm text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <label class="flex flex-col gap-1.5 text-xs">
            <span class="text-[#8EA9C9]">回退公网 IP / 主机名（无域名时写入订阅）</span>
            <input
              v-model="publicHost"
              type="text"
              placeholder="例如 VPS 公网 IPv4"
              class="tabular-nums rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3 py-2 text-sm text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
            />
          </label>

          <div class="flex flex-wrap items-center gap-3 sm:col-span-2">
            <button
              type="submit"
              :disabled="savingSub"
              class="inline-flex cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/45 bg-[#00F0FF]/15 px-4 py-2 text-xs font-semibold text-[#00F0FF] transition hover:bg-[#00F0FF]/25 disabled:opacity-50"
            >
              <Save class="h-3.5 w-3.5" />
              {{ savingSub ? '保存中…' : '保存域名配置' }}
            </button>

            <button
              type="button"
              :disabled="savingSub"
              class="inline-flex cursor-pointer items-center gap-1.5 rounded-lg border border-[#FFB84D]/40 bg-[#FFB84D]/12 px-4 py-2 text-xs font-medium text-[#FFB84D] transition hover:bg-[#FFB84D]/22 disabled:opacity-50"
              @click="saveSubSettings(true)"
            >
              轮换订阅密钥
            </button>
          </div>
        </form>
      </section>
    </div>
  </CyberShell>
</template>
