import { createApp } from 'vue'
import './styles/base.css'
import '@/styles/theme.css'
import skipURL from './styles/skip.css?url'
import App from './App.vue'

createApp(App).mount('#app')
console.log(skipURL)
