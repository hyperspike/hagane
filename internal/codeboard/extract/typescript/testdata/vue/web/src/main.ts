import { createApp } from 'vue'
import App from './App.vue'
import logoURL from './assets/logo.svg?url'

export const app = createApp(App)
export const lazy = () => import('./views/Lazy.vue')
console.log(logoURL)
