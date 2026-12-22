import { reactive } from 'vue'
import type { RouteLocationRaw, Router } from 'vue-router'
import type { ActionResult } from '@/api/types'
import { ApiError } from '@/api/client'
import { status } from './status'

export interface FlashMessage {
  kind: 'ok' | 'err'
  text: string
}

// Messages survive exactly one navigation: an action sets them, navigates to
// the memory or promotion it names, and the next navigation clears them.
export const flash = reactive<{ messages: FlashMessage[]; keep: boolean }>({ messages: [], keep: false })

export function setFlash(...messages: FlashMessage[]): void {
  flash.messages = messages
  flash.keep = true
}

export function installFlash(router: Router): void {
  router.afterEach((to, from) => {
    if (to.fullPath === from.fullPath && from.matched.length) return
    if (flash.keep) flash.keep = false
    else flash.messages = []
    status.requestId = ''
  })
}

/** Shows an action's result and navigates to what it names. */
export async function afterAction(router: Router, r: ActionResult, opts: { scope?: string; reload: () => unknown }): Promise<void> {
  const msgs: FlashMessage[] = [{ kind: 'ok', text: r.message }]
  if (r.warning) msgs.push({ kind: 'err', text: r.warning })
  let target: RouteLocationRaw | null = null
  if (r.promotion_id && (r.outcome === 'requested' || !r.memory_id)) target = { path: `/promotions/${r.promotion_id}` }
  else if (r.memory_id) target = { path: `/m/${r.memory_id}`, query: opts.scope ? { scope: opts.scope } : {} }
  // Compare resolved locations: pushing the page already shown would
  // neither navigate nor reload.
  if (target && router.resolve(target).fullPath !== router.currentRoute.value.fullPath) {
    setFlash(...msgs)
    await router.push(target)
  } else {
    flash.messages = msgs
    flash.keep = false
    await opts.reload()
  }
  if (typeof window.scrollTo === 'function') window.scrollTo({ top: 0 })
}

export function flashError(e: unknown): void {
  const text = e instanceof ApiError ? e.message : 'Something went wrong.'
  flash.messages = [{ kind: 'err', text }]
  flash.keep = false
}
