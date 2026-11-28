import { createApp } from 'vue'
import './styles/base.css'
import '@/styles/theme.css'
import skipURL from './styles/skip.css?url'
import App from './App.vue'
import { setup } from './lib/setup'

createApp(App).mount('#app')
setup()
console.log(skipURL)
// Loaded later, on some routes: its styles are not global.
export const lazy = () => import('./lib/lazy')
