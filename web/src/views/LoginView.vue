<script setup lang="ts">
import { ref } from 'vue'
import { useRouter } from 'vue-router'
import { Eye, EyeOff, Lock, Radio } from 'lucide-vue-next'
import { v2Api } from '../api/v2'
import { useGateway } from '../composables/useGateway'

const router = useRouter()
const { state, loadAll } = useGateway()

const username = ref('admin')
const password = ref('')
const showPassword = ref(false)
const submitting = ref(false)
const errorMsg = ref('')

async function onSubmit() {
  if (!username.value.trim() || !password.value) {
    errorMsg.value = '请输入管理员账号和密码'
    return
  }
  submitting.value = true
  errorMsg.value = ''
  try {
    const res = await v2Api.login(username.value.trim(), password.value)
    state.authed = true
    state.authChecked = true
    state.username = res.username
    await loadAll()
    await router.replace('/')
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : '登录失败，请检查账号密码'
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <div class="cyber-canvas flex min-h-screen items-center justify-center px-4 py-12">
    <div class="hud-card w-full max-w-sm p-7">
      <div class="mb-6 flex flex-col items-center text-center">
        <div class="mb-3 flex h-12 w-12 items-center justify-center rounded-2xl border border-[#00F0FF]/45 bg-[#00F0FF]/12 text-[#00F0FF]">
          <Radio class="h-6 w-6" />
        </div>
        <h1 class="text-lg font-bold tracking-wide text-[#EAF6FF]">Aimili 网关</h1>
        <p class="mt-1 text-xs text-[#8EA9C9]">智能多出口控制中心</p>
      </div>

      <form class="flex flex-col gap-4" @submit.prevent="onSubmit">
        <label class="flex flex-col gap-1.5 text-xs">
          <span class="text-[#8EA9C9]">管理员账号</span>
          <input
            v-model="username"
            type="text"
            autocomplete="username"
            required
            class="h-10 rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 px-3.5 text-sm text-[#EAF6FF] outline-none focus:border-[#00F0FF]"
          />
        </label>

        <label class="flex flex-col gap-1.5 text-xs">
          <span class="text-[#8EA9C9]">管理员密码</span>
          <div class="relative flex items-center">
            <input
              v-model="password"
              :type="showPassword ? 'text' : 'password'"
              autocomplete="current-password"
              required
              placeholder="请输入登录密码"
              class="h-10 w-full rounded-lg border border-[#00F0FF]/25 bg-[#040814]/85 pr-10 pl-3.5 text-sm text-[#EAF6FF] placeholder-[#5B7699] outline-none focus:border-[#00F0FF]"
            />
            <button
              type="button"
              :aria-label="showPassword ? '隐藏密码' : '显示密码'"
              :title="showPassword ? '隐藏密码' : '显示密码'"
              class="absolute right-2 inline-flex h-7 w-7 cursor-pointer items-center justify-center rounded-md text-[#8EA9C9] transition hover:bg-[#00F0FF]/12 hover:text-[#00F0FF]"
              @click="showPassword = !showPassword"
            >
              <EyeOff v-if="showPassword" class="h-4 w-4" />
              <Eye v-else class="h-4 w-4" />
            </button>
          </div>
        </label>

        <div
          v-if="errorMsg"
          role="alert"
          class="rounded-lg border border-[#FF4D7D]/45 bg-[#FF4D7D]/12 px-3 py-2 text-xs text-[#FFD6E1]"
        >
          {{ errorMsg }}
        </div>

        <button
          type="submit"
          :disabled="submitting"
          class="mt-1 inline-flex h-10 cursor-pointer items-center justify-center gap-2 rounded-lg border border-[#00F0FF]/50 bg-[#00F0FF]/18 px-4 text-sm font-semibold text-[#00F0FF] transition hover:bg-[#00F0FF]/28 disabled:opacity-50"
        >
          <Lock class="h-4 w-4" />
          {{ submitting ? '正在验证…' : '安全登录控制台' }}
        </button>
      </form>
    </div>
  </div>
</template>
