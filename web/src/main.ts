import { createApp } from 'vue'

import './styles/tokens.css'
import './styles/base.css'
import App from './App.vue'
import { startAppVersionWatcher } from './appVersion'
import { initTheme } from './composables/useTheme'
import router from './router'

initTheme()
startAppVersionWatcher()
createApp(App).use(router).mount('#app')
