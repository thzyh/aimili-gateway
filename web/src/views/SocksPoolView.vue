<script setup lang="ts">
import { onMounted, ref } from 'vue'
import {
  Check,
  Copy,
  Download,
  Eye,
  EyeOff,
  KeyRound,
  Network,
  QrCode,
  RefreshCw,
  ShieldCheck,
  ShieldAlert,
} from 'lucide-vue-next'
import CyberShell from '../components/CyberShell.vue'
import CountryFlag from '../components/CountryFlag.vue'
import QrCodeModal from '../components/QrCodeModal.vue'
import { useGateway } from '../composables/useGateway'
import {
  countryLabel,
  formatMs,
  slotDisplayLabel,
  v2Api,
  type SocksPoolItem,
  type SocksPoolPayload,
} from '../api/v2'

const { state, loadAll, pushNotice } = useGateway()

const data = ref<SocksPoolPayload | null>(null)
const publicEnabled = ref(false)
const allowlist = ref('')
const showPass = ref(false)
const loading = ref(false)
const savingPolicy = ref(false)
const rotating = ref(false)
const copiedSlot = ref('')
const qrModal = ref<{ title: string; subtitle: string; uri: string } | null>(null)

async function loadSocksPool() {
  loading.value = true
  try {
    const res = await v2Api.socksPool()
    data.value = res
    publicEnabled.value = res.public_enabled
    allowlist.value = res.allowlist || ''
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '加载 SOCKS5H 代理池失败')
  } finally {
    loading.value = false
  }
}

onMounted(async () => {
  if (!state.overview) {
    await loadAll()
  }
  await loadSocksPool()
})

async function savePolicy() {
  savingPolicy.value = true
  try {
    await v2Api.updateSocksPolicy({
      public_enabled: publicEnabled.value,
      allowlist: allowlist.value.trim(),
    })
    pushNotice('success', publicEnabled.value ? 'SOCKS5H 公网访问策略已生效' : '已切换为仅本机回环访问')
    await loadSocksPool()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '保存来源策略失败')
  } finally {
    savingPolicy.value = false
  }
}

async function authorizeCurrentIP() {
  savingPolicy.value = true
  try {
    const res = await v2Api.authorizeCurrentSocks()
    pushNotice('success', `已开启公网访问并仅放行当前网络 IP：${res.client_ip}`)
    await loadSocksPool()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '授权当前网络失败')
  } finally {
    savingPolicy.value = false
  }
}

async function rotateCredentials() {
  rotating.value = true
  try {
    await v2Api.rotateSocksCreds()
    pushNotice('success', '已随机轮换 SOCKS5H 用户名与密码（零中断立即生效）')
    await loadSocksPool()
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '轮换凭据失败')
  } finally {
    rotating.value = false
  }
}

async function copyOne(item: SocksPoolItem) {
  try {
    await navigator.clipboard.writeText(item.uri)
    copiedSlot.value = item.slot_id
    pushNotice('success', `已复制 ${slotDisplayLabel(item.slot_id)} SOCKS5H 地址`)
    setTimeout(() => {
      if (copiedSlot.value === item.slot_id) copiedSlot.value = ''
    }, 1800)
  } catch {
    pushNotice('error', '复制失败，请检查浏览器剪贴板权限')
  }
}

async function copyAll() {
  try {
    const text = (await v2Api.socksExport()).trim()
    await navigator.clipboard.writeText(text)
    pushNotice('success', '已复制全部 SOCKS5H 代理地址')
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '复制全部失败')
  }
}

async function exportTxt() {
  try {
    const text = await v2Api.socksExport()
    const blob = new Blob([text], { type: 'text/plain;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = 'aimili-socks5h-pool.txt'
    a.click()
    URL.revokeObjectURL(url)
    pushNotice('success', '已导出 aimili-socks5h-pool.txt')
  } catch (err) {
    pushNotice('error', err instanceof Error ? err.message : '导出失败')
  }
}
</script>

<template>
  <CyberShell>
    <div class="flex flex-col gap-5">
      <!-- 顶部栏 -->
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div>
          <div class="flex items-center gap-2">
            <h1 class="text-base font-semibold text-[#EAF6FF]">SOCKS5H 代理池</h1>
            <span
              class="inline-flex h-6 items-center gap-1 rounded-full border px-2.5 text-[11px] font-medium"
              :class="
                data?.public_enabled
                  ? 'border-[#00FF9D]/35 bg-[#00FF9D]/10 text-[#00FF9D]'
                  : 'border-[#FFB84D]/35 bg-[#FFB84D]/10 text-[#FFB84D]'
              "
            >
              <ShieldCheck v-if="data?.public_enabled" class="h-3 w-3" />
              <ShieldAlert v-else class="h-3 w-3" />
              {{ data?.public_enabled ? '公网已放行' : '仅本机回环' }}
            </span>
          </div>
          <p class="mt-0.5 text-xs text-[#8EA9C9]">
            每条出口对应独立远程解析 SOCKS5H 端口（零本地 DNS 泄漏），支持零中断账密轮换与来源 IP 白名单
          </p>
        </div>

        <div class="flex flex-wrap items-center gap-2">
          <button
            type="button"
            :disabled="rotating"
            class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#FFB84D]/40 bg-[#FFB84D]/12 px-3 text-xs font-medium leading-none text-[#FFB84D] transition hover:bg-[#FFB84D]/22 disabled:opacity-50"
            @click="rotateCredentials"
          >
            <KeyRound class="h-3.5 w-3.5" />
            <span>{{ rotating ? '轮换中…' : '随机轮换账密' }}</span>
          </button>
          <button
            type="button"
            class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/35 bg-[#00F0FF]/12 px-3 text-xs font-medium leading-none text-[#00F0FF] transition hover:bg-[#00F0FF]/24"
            @click="copyAll"
          >
            <Copy class="h-3.5 w-3.5" />
            <span>复制全部</span>
          </button>
          <button
            type="button"
            class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/35 bg-[#00FF9D]/12 px-3 text-xs font-medium leading-none text-[#00FF9D] transition hover:bg-[#00FF9D]/22"
            @click="exportTxt"
          >
            <Download class="h-3.5 w-3.5" />
            <span>导出 TXT</span>
          </button>
          <button
            type="button"
            :disabled="loading"
            class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/80 px-3 text-xs text-[#EAF6FF] transition hover:border-[#00F0FF] hover:text-[#00F0FF] disabled:opacity-50"
            @click="loadSocksPool"
          >
            <RefreshCw class="h-3.5 w-3.5" :class="{ 'animate-spin': loading }" />
            <span>刷新</span>
          </button>
        </div>
      </div>

      <!-- 凭据 + 访问白名单对称双列卡片 -->
      <div class="grid grid-cols-1 items-stretch gap-5 lg:grid-cols-12">
        <!-- 左侧：当前认证信息 -->
        <section class="hud-card flex flex-col justify-between p-5 lg:col-span-5">
          <div>
            <div class="mb-4 flex items-center gap-2">
              <Network class="h-4 w-4 text-[#00F0FF]" />
              <h2 class="text-sm font-semibold text-[#EAF6FF]">SOCKS5H 统一凭据</h2>
            </div>

            <div class="grid grid-cols-1 gap-3 text-xs sm:grid-cols-2">
              <div class="rounded-lg border border-[#00F0FF]/14 bg-[#040814]/65 p-3">
                <div class="text-[11px] text-[#8EA9C9]">接入主机</div>
                <div class="tabular-nums mt-1 truncate font-semibold text-[#EAF6FF]">{{ data?.host || '—' }}</div>
              </div>
              <div class="rounded-lg border border-[#00F0FF]/14 bg-[#040814]/65 p-3">
                <div class="text-[11px] text-[#8EA9C9]">用户名</div>
                <div class="tabular-nums mt-1 truncate font-semibold text-[#00F0FF]">{{ data?.username || '—' }}</div>
              </div>
              <div class="rounded-lg border border-[#00F0FF]/14 bg-[#040814]/65 p-3 sm:col-span-2">
                <div class="flex items-center justify-between">
                  <span class="text-[11px] text-[#8EA9C9]">访问密码</span>
                  <button
                    type="button"
                    class="inline-flex cursor-pointer items-center gap-1 text-[11px] text-[#00F0FF] hover:underline"
                    @click="showPass = !showPass"
                  >
                    <EyeOff v-if="showPass" class="h-3 w-3" />
                    <Eye v-else class="h-3 w-3" />
                    {{ showPass ? '隐藏' : '显示' }}
                  </button>
                </div>
                <div class="tabular-nums mt-1 truncate font-semibold text-[#EAF6FF]">
                  {{ showPass ? (data?.password || '—') : '••••••••••••••••' }}
                </div>
              </div>
            </div>
          </div>

          <div class="mt-4 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[#00F0FF]/12 bg-[#040814]/55 px-3 py-2 text-[11px] text-[#8EA9C9]">
            <span>当前来访 IP：<strong class="tabular-nums text-[#00FF9D]">{{ data?.client_ip || '未知' }}</strong></span>
            <span>已拦截未授权连接：<strong class="tabular-nums text-[#FFB84D]">{{ data?.blocked_count ?? 0 }}</strong></span>
          </div>
        </section>

        <!-- 右侧：公网开关与来源 IP 白名单 -->
        <section class="hud-card flex flex-col justify-between p-5 lg:col-span-7">
          <div>
            <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
              <h2 class="text-sm font-semibold text-[#EAF6FF]">公网访问开关与来源 IP 白名单</h2>
              <label class="inline-flex cursor-pointer items-center gap-2 text-xs">
                <input
                  v-model="publicEnabled"
                  type="checkbox"
                  class="h-4 w-4 accent-[#00F0FF]"
                />
                <span :class="publicEnabled ? 'font-medium text-[#00FF9D]' : 'text-[#8EA9C9]'">
                  {{ publicEnabled ? '已启用公网访问' : '关闭公网（仅本机 127.0.0.1 可用）' }}
                </span>
              </label>
            </div>

            <label class="flex flex-col gap-1.5 text-xs">
              <span class="text-[#8EA9C9]">
                允许来源 IP 或 CIDR（每行一个或逗号分隔；留空表示所有通过账密认证的公网 IP 均可连接）
              </span>
              <textarea
                v-model="allowlist"
                rows="3"
                placeholder="例如：&#10;1.2.3.4&#10;10.0.0.0/24"
                class="tabular-nums w-full rounded-lg border border-[#00F0FF]/22 bg-[#040814]/85 p-3 text-xs text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
              />
            </label>
          </div>

          <div class="mt-3 flex flex-wrap items-center justify-between gap-2">
            <span class="text-[11px] text-[#5B7699]">
              零 root 进程内实时生效，无需修改系统防火墙，也不中断 VLESS / Hysteria2 连接。
            </span>
            <div class="flex flex-wrap items-center gap-2">
              <button
                type="button"
                :disabled="savingPolicy"
                class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00F0FF]/35 bg-[#00F0FF]/12 px-3.5 text-xs font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/24 disabled:opacity-50"
                @click="authorizeCurrentIP"
              >
                仅授权当前网络
              </button>
              <button
                type="button"
                :disabled="savingPolicy"
                class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-lg border border-[#00FF9D]/45 bg-[#00FF9D]/15 px-4 text-xs font-semibold text-[#00FF9D] transition hover:bg-[#00FF9D]/25 disabled:opacity-50"
                @click="savePolicy"
              >
                {{ savingPolicy ? '应用中…' : '保存访问策略' }}
              </button>
            </div>
          </div>
        </section>
      </div>

      <!-- SOCKS5H 出口列表 -->
      <section class="hud-card overflow-hidden">
        <div class="border-b border-[#00F0FF]/18 px-5 py-3.5">
          <h2 class="text-sm font-semibold text-[#EAF6FF]">活跃 SOCKS5H 代理端口列表</h2>
        </div>

        <div class="overflow-x-auto">
          <table class="w-full min-w-[780px] border-collapse text-left text-xs">
            <thead>
              <tr class="border-b border-[#00F0FF]/14 bg-[#040814]/60 text-[11px] text-[#8EA9C9]">
                <th class="px-4 py-2.5">对应出口</th>
                <th class="px-3 py-2.5">当前地区与出口 IP</th>
                <th class="px-3 py-2.5">监听端口</th>
                <th class="px-3 py-2.5">状态与延迟</th>
                <th class="px-3 py-2.5">代理地址（SOCKS5H）</th>
                <th class="px-4 py-2.5 text-right">操作</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-[#00F0FF]/10">
              <tr v-for="item in data?.items ?? []" :key="item.slot_id" class="hover:bg-[#00F0FF]/[0.04]">
                <td class="px-4 py-2.5 font-semibold text-[#EAF6FF]">{{ slotDisplayLabel(item.slot_id) }}</td>
                <td class="px-3 py-2.5">
                  <div v-if="item.country || item.exit_ip" class="flex items-center gap-2">
                    <CountryFlag :code="item.country" />
                    <span class="text-[#EAF6FF]">{{ countryLabel(item.country) }}</span>
                    <span class="tabular-nums text-[#8EA9C9]">{{ item.exit_ip || '—' }}</span>
                  </div>
                  <span v-else class="text-[#5B7699]">等待出口上线</span>
                </td>
                <td class="tabular-nums px-3 py-2.5 font-medium text-[#00F0FF]">:{{ item.port }}</td>
                <td class="px-3 py-2.5">
                  <span
                    class="tabular-nums rounded border px-2 py-0.5 text-[11px]"
                    :class="
                      item.health === 'healthy'
                        ? 'border-[#00FF9D]/35 bg-[#00FF9D]/10 text-[#00FF9D]'
                        : 'border-[#FFB84D]/35 bg-[#FFB84D]/10 text-[#FFB84D]'
                    "
                  >
                    {{ item.health === 'healthy' ? `在线 · ${formatMs(item.ttfb_ms)}` : '待就绪' }}
                  </span>
                </td>
                <td class="max-w-xs px-3 py-2.5">
                  <code class="tabular-nums block truncate rounded bg-[#040814]/80 px-2 py-1 text-[11px] text-[#8EA9C9]">
                    {{ showPass ? item.uri : `socks5h://${data?.username || 'aimili'}:••••••@${data?.host || ''}:${item.port}` }}
                  </code>
                </td>
                <td class="px-4 py-2.5 text-right">
                  <div class="inline-flex items-center gap-1.5">
                    <button
                      type="button"
                      class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border border-[#00F0FF]/35 bg-[#00F0FF]/12 px-2.5 text-[11px] font-medium text-[#00F0FF] transition hover:bg-[#00F0FF]/25"
                      @click="copyOne(item)"
                    >
                      <Check v-if="copiedSlot === item.slot_id" class="h-3 w-3 text-[#00FF9D]" />
                      <Copy v-else class="h-3 w-3" />
                      {{ copiedSlot === item.slot_id ? '已复制' : '复制' }}
                    </button>
                    <button
                      type="button"
                      class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border border-[#00F0FF]/22 bg-[#040814]/80 px-2 text-[11px] text-[#EAF6FF] transition hover:border-[#00F0FF] hover:text-[#00F0FF]"
                      @click="
                        qrModal = {
                          title: `${slotDisplayLabel(item.slot_id)} · SOCKS5H 二维码`,
                          subtitle: `端口 :${item.port} · ${countryLabel(item.country)}`,
                          uri: item.uri,
                        }
                      "
                    >
                      <QrCode class="h-3 w-3" />
                      二维码
                    </button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
    </div>

    <QrCodeModal
      v-if="qrModal"
      :title="qrModal.title"
      :subtitle="qrModal.subtitle"
      :uri="qrModal.uri"
      @close="qrModal = null"
    />
  </CyberShell>
</template>
