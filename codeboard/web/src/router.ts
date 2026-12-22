import { createRouter, createWebHistory, type RouteRecordRaw } from 'vue-router'
import { base } from './lib/base'

// The server-rendered portal's URLs are kept, so existing links still work.
export const routes: RouteRecordRaw[] = [
  { path: '/', name: 'home', component: () => import('./views/HomeView.vue') },
  { path: '/s/:path(.*)', name: 'scope', component: () => import('./views/ScopeView.vue') },
  { path: '/search', name: 'search', component: () => import('./views/SearchView.vue') },
  { path: '/members/:path(.*)', name: 'members', component: () => import('./views/MembersView.vue') },
  { path: '/audit/:path(.*)', name: 'audit', component: () => import('./views/AuditView.vue') },
  { path: '/review/:path(.*)', name: 'review', component: () => import('./views/ReviewView.vue') },
  { path: '/m/:id', name: 'memory', component: () => import('./views/MemoryView.vue') },
  { path: '/promotions/:id', name: 'promotion', component: () => import('./views/PromotionView.vue') },
  { path: '/account', name: 'account', component: () => import('./views/AccountView.vue') },
  { path: '/activity', name: 'activity', component: () => import('./views/ActivityView.vue') },
  { path: '/graphs', name: 'graphs', component: () => import('./views/graph/GraphsView.vue') },
  { path: '/graph/report', name: 'graph-report', component: () => import('./views/graph/ReportView.vue') },
  { path: '/graph/search', name: 'graph-search', component: () => import('./views/graph/SearchView.vue') },
  { path: '/graph/explore', name: 'graph-explore', component: () => import('./views/graph/ExploreView.vue') },
  { path: '/graph/decisions', name: 'graph-decisions', component: () => import('./views/graph/DecisionsView.vue') },
  { path: '/graph/advisories', name: 'graph-advisories', component: () => import('./views/graph/AdvisoriesView.vue') },
  { path: '/graph/node', name: 'graph-node', component: () => import('./views/graph/NodeView.vue') },
  { path: '/graph/diff', name: 'graph-diff', component: () => import('./views/graph/DiffView.vue') },
  { path: '/graph/impact', name: 'graph-impact', component: () => import('./views/graph/ImpactView.vue') },
  { path: '/graph/export', name: 'graph-export', component: () => import('./views/graph/ExportView.vue') },
  { path: '/:rest(.*)*', name: 'not-found', component: () => import('./views/NotFoundView.vue') },
]

export function createAppRouter(historyBase: string = base) {
  return createRouter({
    history: createWebHistory(historyBase + '/'),
    routes,
    scrollBehavior(to, from, saved) {
      if (saved) return saved
      if (to.path !== from.path) return { top: 0 }
      return false
    },
  })
}
