import { describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterAction, flash } from '@/lib/flash'

function router() {
  const r = createRouter({ history: createMemoryHistory(), routes: [{ path: '/m/:id', component: { render: () => null } }, { path: '/promotions/:id', component: { render: () => null } }] })
  return r
}

describe('afterAction', () => {
  it('reloads in place when the result names the page already shown, however the scope is encoded', async () => {
    const r = router()
    await r.push('/m/abc?scope=acme/platform/payments')
    const reload = vi.fn()
    await afterAction(r, { outcome: 'approved', message: 'Approved.', memory_id: 'abc' }, { scope: 'acme/platform/payments', reload })
    expect(reload).toHaveBeenCalledOnce()
    expect(flash.messages).toEqual([{ kind: 'ok', text: 'Approved.' }])
  })

  it('navigates to another memory or a promotion request', async () => {
    const r = router()
    await r.push('/m/abc')
    const reload = vi.fn()
    await afterAction(r, { outcome: 'superseded', message: 'Superseded.', memory_id: 'def' }, { reload })
    expect(r.currentRoute.value.path).toBe('/m/def')
    await afterAction(r, { outcome: 'requested', message: 'Requested.', promotion_id: 'p1' }, { reload })
    expect(r.currentRoute.value.path).toBe('/promotions/p1')
    expect(reload).not.toHaveBeenCalled()
  })
})
