import { createPinia } from 'pinia'
import { createApp } from 'vue'
import App from './App.vue'
import router from './router'
import './styles/theme.css'
import './styles/admin.css'
import '@fontsource-variable/geist'
import '@fontsource-variable/geist-mono'

createApp(App).use(createPinia()).use(router).mount('#app')
