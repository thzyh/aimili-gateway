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
    <div class="tech-topline" aria-hidden="true" />
    <header class="app-header">
      <div class="header-inner">
        <RouterLink to="/" class="brand" aria-label="Aimili Gateway 首页">
          <span class="brand-mark">A</span>
          <span class="brand-title">Aimili Gateway</span>
          <span class="brand-tag mono">EDGE</span>
        </RouterLink>
        <nav aria-label="主导航" class="primary-nav">
          <RouterLink to="/">
            <AppIcon name="shield" :size="14" />
            <span>VPN 节点池</span>
          </RouterLink>
          <RouterLink to="/socks5h">
            <AppIcon name="globe" :size="14" />
            <span>SOCKS5H 代理池</span>
          </RouterLink>
          <RouterLink to="/monitor">
            <AppIcon name="activity" :size="14" />
            <span>运行监控</span>
          </RouterLink>
          <RouterLink to="/settings">
            <AppIcon name="settings" :size="14" />
            <span>高级设置</span>
          </RouterLink>
        </nav>
        <div class="header-actions">
          <button
            data-theme-toggle
            class="ghost-button header-btn"
            type="button"
            :title="`切换主题（当前：${themeLabel}）`"
            :aria-label="`切换主题，当前为${themeLabel}`"
            @click="cycleTheme"
          >
            <AppIcon :name="themeIcon" :size="14" />
            <span class="action-label">{{ themeLabel }}</span>
          </button>
          <button data-logout class="ghost-button header-btn" type="button" @click="logout">
            <AppIcon name="logout" :size="14" />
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

.tech-topline {
  position: fixed;
  top: 0;
  left: 0;
  right: 0;
  height: 2px;
  z-index: 40;
  background: linear-gradient(90deg, var(--accent), var(--accent-2) 55%, var(--healthy));
  opacity: 0.85;
}

.app-header {
  position: sticky;
  top: 0;
  z-index: 30;
  border-bottom: 1px solid var(--border);
  background: var(--panel-glass);
  backdrop-filter: blur(16px);
}

.header-inner {
  width: min(1480px, calc(100% - 32px));
  min-height: 48px;
  margin: 0 auto;
  display: grid;
  grid-template-columns: auto 1fr auto;
  align-items: center;
  gap: 16px;
}

.brand {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  color: var(--text);
  text-decoration: none;
}

.brand-mark {
  display: grid;
  place-items: center;
  width: 26px;
  height: 26px;
  border-radius: 6px;
  color: #ffffff;
  background: linear-gradient(135deg, var(--accent), var(--accent-2));
  font-size: 13px;
  font-weight: 850;
  box-shadow: var(--tech-glow);
}

.brand-title {
  font-size: 13.5px;
  font-weight: 760;
  letter-spacing: -0.02em;
}

.brand-tag {
  padding: 1px 5px;
  border-radius: 4px;
  border: 1px solid color-mix(in srgb, var(--accent) 36%, var(--border));
  background: var(--accent-soft);
  color: var(--accent);
  font-size: 9.5px;
  font-weight: 750;
  letter-spacing: 0.08em;
}

.primary-nav {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 3px;
  min-width: 0;
}

.primary-nav a {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 30px;
  padding: 0 11px;
  border-radius: 6px;
  border: 1px solid transparent;
  color: var(--muted-text);
  font-size: 12.5px;
  font-weight: 600;
  text-decoration: none;
  white-space: nowrap;
  transition: background-color 0.15s ease, color 0.15s ease, border-color 0.15s ease;
}

.primary-nav a:hover {
  background: var(--subtle);
  color: var(--text);
}

.primary-nav a.router-link-exact-active {
  border-color: color-mix(in srgb, var(--accent) 32%, var(--border));
  background: var(--accent-soft);
  color: var(--accent);
}

.header-actions {
  display: flex;
  align-items: center;
  gap: 6px;
}

.header-btn {
  min-height: 28px;
  height: 28px;
  padding: 0 8px;
  font-size: 11.5px;
}

.app-main {
  flex: 1;
  width: min(1480px, calc(100% - 32px));
  margin: 0 auto;
  padding: 14px 0 40px;
}

@media (max-width: 900px) {
  .header-inner {
    width: calc(100% - 20px);
    grid-template-columns: 1fr auto;
    padding: 6px 0;
    gap: 8px;
  }

  .primary-nav {
    grid-column: 1 / -1;
    justify-content: flex-start;
    overflow-x: auto;
  }

  .app-main {
    width: calc(100% - 20px);
    padding-top: 12px;
  }
}

@media (max-width: 560px) {
  .brand-tag,
  .action-label {
    display: none;
  }

  .primary-nav a {
    height: 28px;
    padding: 0 8px;
    font-size: 12px;
    gap: 4px;
  }
}
</style>
