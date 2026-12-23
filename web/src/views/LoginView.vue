<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'

import { APIError, apiFetch, type AuthOptionsPayload } from '../api/client'
import AppIcon, { type IconName } from '../components/AppIcon.vue'
import { useTheme } from '../composables/useTheme'

const router = useRouter()
const { preference, cycleTheme } = useTheme()

const username = ref('')
const password = ref('')
const totp = ref('')
const errorMessage = ref('')
const submitting = ref(false)
const optionsLoaded = ref(false)
const totpRequired = ref(false)

const themeIcon = computed<IconName>(() => {
  if (preference.value === 'light') return 'sun'
  if (preference.value === 'dark') return 'moon'
  return 'monitor'
})

function safeRedirectTarget(): string {
  const queryRedirect = router?.currentRoute?.value?.query?.redirect
  const searchRedirect = typeof window !== 'undefined' ? new URLSearchParams(window.location.search).get('redirect') : null
  const raw = queryRedirect ?? searchRedirect
  const candidate = Array.isArray(raw) ? raw[0] : raw
  if (typeof candidate !== 'string') return '/'
  if (!candidate.startsWith('/') || candidate.startsWith('//') || candidate.startsWith('/login')) {
    return '/'
  }
  return candidate
}

onMounted(async () => {
  try {
    const options = await apiFetch<AuthOptionsPayload>('/api/v1/auth/options')
    totpRequired.value = options.totpRequired
    optionsLoaded.value = true
  } catch {
    errorMessage.value = '暂时无法获取登录方式，请检查网关连接后稍后重试。'
  }
})

async function submit(): Promise<void> {
  if (!optionsLoaded.value) return
  errorMessage.value = ''
  if (totpRequired.value && !/^\d{6}$/.test(totp.value)) {
    errorMessage.value = '请输入 6 位动态验证码。'
    return
  }
  submitting.value = true
  try {
    const credentials: Record<string, string> = {
      username: username.value,
      password: password.value,
    }
    if (totpRequired.value) credentials.totp = totp.value
    await apiFetch('/api/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify(credentials),
    })
    await router.push(safeRedirectTarget())
  } catch (error) {
    if (error instanceof APIError) {
      if (error.status === 429) {
        errorMessage.value = '登录尝试过于频繁，已被临时限流，请稍后再试。'
      } else if (error.status >= 500) {
        errorMessage.value = '后端认证服务暂时异常，请稍后重试。'
      } else {
        errorMessage.value = totpRequired.value
          ? '登录失败，请检查账户、密码或动态验证码。'
          : '登录失败，请检查账户或密码。'
      }
    } else {
      errorMessage.value = '网络连接失败，无法访问 Aimili Gateway 控制面。'
    }
  } finally {
    password.value = ''
    totp.value = ''
    submitting.value = false
  }
}
</script>

<template>
  <main class="login-shell">
    <section class="login-panel" aria-labelledby="login-title">
      <div class="login-brand">
        <span class="brand-mark">A</span>
        <div>
          <p class="eyebrow">AIMILI GATEWAY</p>
          <h1 id="login-title">统一控制台</h1>
        </div>
      </div>
      <p class="intro">使用 Gateway 管理员账户登录。认证凭据仅通过安全会话提交，绝不保存在浏览器本地存储中。</p>
      <form @submit.prevent="submit">
        <label>
          用户名
          <input v-model="username" name="username" autocomplete="username" required />
        </label>
        <label>
          密码
          <input v-model="password" name="password" type="password" autocomplete="current-password" required />
        </label>
        <label v-if="totpRequired">
          动态验证码
          <input
            v-model="totp"
            name="totp"
            inputmode="numeric"
            autocomplete="one-time-code"
            maxlength="6"
            pattern="[0-9]{6}"
            required
          />
        </label>
        <p v-if="errorMessage" class="form-error" role="alert">{{ errorMessage }}</p>
        <button type="submit" class="submit-btn" :disabled="submitting || !optionsLoaded">
          {{ submitting ? '正在登录…' : '登录' }}
        </button>
      </form>
    </section>

    <button
      data-theme-toggle
      type="button"
      class="ghost-button login-theme"
      aria-label="切换明暗主题"
      @click="cycleTheme"
    >
      <AppIcon :name="themeIcon" :size="16" />
    </button>
  </main>
</template>

<style scoped>
.login-shell {
  position: relative;
  min-height: 100vh;
  display: grid;
  place-items: center;
  padding: 20px;
}

.login-theme {
  position: fixed;
  top: 14px;
  right: 14px;
  width: 32px;
  height: 32px;
  padding: 0;
}

.login-panel {
  position: relative;
  width: min(100%, 380px);
  padding: 24px 26px;
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  background: var(--panel);
  box-shadow: var(--shadow), var(--tech-glow);
  overflow: hidden;
}

.login-panel::before {
  content: '';
  position: absolute;
  top: 0;
  left: 0;
  right: 0;
  height: 2px;
  background: linear-gradient(90deg, var(--accent), var(--accent-2), var(--healthy));
}

.login-brand {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-bottom: 10px;
}

.brand-mark {
  display: grid;
  place-items: center;
  width: 34px;
  height: 34px;
  border-radius: 8px;
  background: linear-gradient(135deg, var(--accent), var(--accent-2));
  color: #ffffff;
  font-size: 16px;
  font-weight: 850;
  box-shadow: var(--tech-glow);
}

.eyebrow {
  margin: 0 0 3px;
  color: var(--accent);
  font-size: 11px;
  font-weight: 800;
  letter-spacing: 0.14em;
}

h1 {
  margin: 0;
  font-size: 22px;
  letter-spacing: -0.02em;
}

.intro {
  margin: 0;
  color: var(--muted-text);
  font-size: 13px;
  line-height: 1.6;
}

form {
  display: grid;
  gap: 14px;
  margin-top: 22px;
}

label {
  display: grid;
  gap: 6px;
  font-size: 13px;
  font-weight: 650;
}

input {
  width: 100%;
  height: 42px;
  padding: 0 12px;
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
  background: var(--input);
  color: var(--text);
  font: inherit;
}

.submit-btn {
  width: 100%;
  min-height: 42px;
  margin-top: 4px;
  font-size: 14px;
}

.form-error {
  margin: 0;
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--danger-soft);
  color: var(--danger);
  font-size: 12px;
  font-weight: 600;
}
</style>
