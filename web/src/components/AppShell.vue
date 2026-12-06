<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import { apiFetch } from '../api/client'
import { useTheme } from '../composables/useTheme'
import AppIcon, { type IconName } from './AppIcon.vue'

const router = useRouter()
const { preference, cycleTheme } = useTheme()

const themeIcon = computed<IconName>(() => {
  if (preference.value === 'light') return 'sun'
  if (preference.value === 'dark') return 'moon'
  return 'monitor'
})

const themeLabel = computed(() => {
  if (preference.value === 'light') return '浅色'
  if (preference.value === 'dark') return '深色'
  return '系统'
})

async function logout(): Promise<void> {
  await apiFetch('/api/v1/auth/logout', { method: 'POST' })
  await router.push('/login')
}
</script>

<template>
  <div class="app-shell">
    <header class="app-header">
      <div class="header-inner">
        <RouterLink to="/" class="brand" aria-label="Aimili Gateway 首页">
          <span class="brand-mark">A</span>
          <span class="brand-text">
            <strong>Aimili Gateway</strong>
            <small>多出口控制面</small>
          </span>
        </RouterLink>
        <nav aria-label="主导航" class="primary-nav">
          <RouterLink to="/">
            <AppIcon name="shield" :size="15" />
            <span>VPN 节点池</span>
          </RouterLink>
          <RouterLink to="/socks5h">
            <AppIcon name="globe" :size="15" />
            <span>SOCKS5H 代理池</span>
          </RouterLink>
          <RouterLink to="/monitor">
            <AppIcon name="activity" :size="15" />
            <span>运行监控</span>
          </RouterLink>
          <RouterLink to="/settings">
            <AppIcon name="settings" :size="15" />
            <span>高级设置</span>
          </RouterLink>
        </nav>
        <div class="header-actions">
          <button
            data-theme-toggle
            class="ghost-button theme-button"
            type="button"
            :title="`切换主题（当前：${themeLabel}）`"
            :aria-label="`切换主题，当前为${themeLabel}`"
            @click="cycleTheme"
          >
            <AppIcon :name="themeIcon" :size="15" />
            <span class="action-label">{{ themeLabel }}</span>
          </button>
          <button data-logout class="ghost-button logout-button" type="button" @click="logout">
            <AppIcon name="logout" :size="15" />
            <span class="action-label">退出</span>
          </button>
        </div>
      </div>
    </header>
    <main class="app-main">
      <slot />
    </main>
  </div>
</template>

<style scoped>
.app-shell {
  min-height: 100vh;
  display: flex;
  flex-direction: column;
}

.app-header {
  position: sticky;
  top: 0;
  z-index: 30;
  border-bottom: 1px solid var(--border);
  background: color-mix(in srgb, var(--panel) 88%, transparent);
  backdrop-filter: blur(14px);
}

.header-inner {
  width: min(1440px, calc(100% - 40px));
  min-height: 60px;
  margin: 0 auto;
  display: grid;
  grid-template-columns: auto 1fr auto;
  align-items: center;
  gap: 24px;
}

.brand {
  display: inline-flex;
  align-items: center;
  gap: 10px;
  color: var(--text);
  text-decoration: none;
}

.brand-mark {
  display: grid;
  place-items: center;
  width: 32px;
  height: 32px;
  border-radius: 9px;
  color: #ffffff;
  background: linear-gradient(135deg, var(--accent), color-mix(in srgb, var(--accent) 72%, #0ea5e9));
  font-size: 15px;
  font-weight: 850;
  box-shadow: 0 3px 10px color-mix(in srgb, var(--accent) 32%, transparent);
}

.brand-text {
  display: grid;
  line-height: 1.15;
}

.brand-text strong {
  font-size: 14px;
  font-weight: 780;
  letter-spacing: -0.02em;
}

.brand-text small {
  font-size: 10px;
  color: var(--muted-text);
  font-weight: 600;
}

.primary-nav {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 4px;
  min-width: 0;
}

.primary-nav a {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  height: 38px;
  padding: 0 13px;
  border-radius: 9px;
  color: var(--muted-text);
  font-size: 13px;
  font-weight: 650;
  text-decoration: none;
  white-space: nowrap;
  transition: background-color 0.15s ease, color 0.15s ease;
}

.primary-nav a:hover {
  background: var(--subtle);
  color: var(--text);
}

.primary-nav a.router-link-exact-active {
  background: var(--accent-soft);
  color: var(--accent);
}

.header-actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.theme-button,
.logout-button {
  min-height: 34px;
  padding: 0 10px;
  font-size: 12px;
}

.app-main {
  flex: 1;
  width: min(1440px, calc(100% - 40px));
  margin: 0 auto;
  padding: 24px 0 56px;
}

@media (max-width: 900px) {
  .header-inner {
    width: calc(100% - 24px);
    grid-template-columns: 1fr auto;
    padding: 8px 0;
    gap: 10px;
  }

  .primary-nav {
    grid-column: 1 / -1;
    justify-content: flex-start;
    overflow-x: auto;
    padding-bottom: 2px;
  }

  .app-main {
    width: calc(100% - 24px);
    padding-top: 18px;
  }
}

@media (max-width: 560px) {
  .brand-text small,
  .action-label {
    display: none;
  }

  .primary-nav {
    gap: 2px;
  }

  .primary-nav a {
    height: 34px;
    padding: 0 8px;
    font-size: 12px;
    gap: 4px;
  }
}
</style>
