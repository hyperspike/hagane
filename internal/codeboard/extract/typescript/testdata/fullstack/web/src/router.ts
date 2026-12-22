import { createRouter, createWebHistory } from 'vue-router'
import Home from './views/Home.vue'
import ItemView from './views/ItemView.vue'
import NotFound from './views/NotFound.vue'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', name: 'home', component: Home },
    {
      path: '/items',
      component: () => import('./views/Items.vue'),
      children: [{ path: ':id', name: 'item', component: ItemView }],
    },
    { path: '/:pathMatch(.*)*', component: NotFound },
  ],
})
