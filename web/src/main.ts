import { createApp } from 'vue'
import App from './App.vue'
import { createAppRouter } from './router'
import { installFlash } from './lib/flash'
import { loadSession } from './api/session'
import './styles/portal.css'
import './styles/app.css'
import './styles/activity.css'

const router = createAppRouter()
installFlash(router)
loadSession().catch(() => {
  // A 401 already navigated to sign-in; other failures show in the header.
})
createApp(App).use(router).mount('#app')
