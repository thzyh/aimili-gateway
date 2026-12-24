import { createRouter, createWebHistory } from 'vue-router'
import { useGateway } from '../composables/useGateway'
import LoginView from '../views/LoginView.vue'
import DashboardView from '../views/DashboardView.vue'
import SocksPoolView from '../views/SocksPoolView.vue'
import MonitorView from '../views/MonitorView.vue'
import SettingsView from '../views/SettingsView.vue'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/login', name: 'login', component: LoginView, meta: { public: true } },
    { path: '/', name: 'dashboard', component: DashboardView },
    { path: '/socks5h', name: 'socks5h', component: SocksPoolView },
    { path: '/monitor', name: 'monitor', component: MonitorView },
    { path: '/settings', name: 'settings', component: SettingsView },
    { path: '/pool', redirect: '/' },
    { path: '/:pathMatch(.*)*', redirect: '/' },
  ],
})

router.beforeEach(async (to) => {
  const { state, checkAuth } = useGateway()
  if (!state.authChecked) {
    await checkAuth()
  }
  if (to.meta.public) {
    return state.authed ? '/' : true
  }
  if (!state.authed) {
    return '/login'
  }
  return true
})

export default router
