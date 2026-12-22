import { afterEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import type { SignalDelivery } from '@/api/types'
import {
  activity, applyEvent, deliveryStatus, setStreamFactory, startActivity, stop, upsertDelivery,
  type ActivityState, type EventSourceLike,
} from '@/lib/activity'

// The app's client has a relative base URL; give the tests an absolute one
// that fetches through the stubbed global fetch.
vi.mock('@/api/client', async (importOriginal) => {
  const orig = await importOriginal<typeof import('@/api/client')>()
  const mw = orig.makeMiddleware({ csrf: async () => undefined, unauthorized: () => undefined })
  return { ...orig, api: orig.createApi('http://localhost/api/v1', ((input, init) => globalThis.fetch(input, init)) as typeof fetch, mw) }
})

function delivery(seq: number, over: Partial<SignalDelivery> = {}): SignalDelivery {
  return {
    signal_id: `00000000-0000-0000-0000-${String(seq).padStart(12, '0')}`,
    seq,
    scope: 'acme/platform/payments',
    agent_id: '11111111-1111-1111-1111-111111111111',
    agent: '@dan/laptop-0011aabb',
    to_kind: 'agent',
    from: { name: 'Eve', person: '@eve', agent: '@eve/ci-22334455' },
    delivered_at: '2026-11-28T10:00:00Z',
    expires_at: '2099-01-01T00:00:00Z',
    ...over,
  }
}

function fresh(): ActivityState {
  return { state: 'connecting', reason: '', deliveries: [], agents: [], unseen: 0, more: false }
}

describe('activity state', () => {
  it('keeps deliveries newest first and updates in place', () => {
    const list: SignalDelivery[] = []
    expect(upsertDelivery(list, delivery(2))).toBe(true)
    expect(upsertDelivery(list, delivery(5))).toBe(true)
    expect(upsertDelivery(list, delivery(3))).toBe(true)
    expect(list.map((d) => d.seq)).toEqual([5, 3, 2])
    expect(upsertDelivery(list, delivery(3, { acked_at: '2026-11-28T11:00:00Z' }))).toBe(false)
    expect(list.map((d) => d.seq)).toEqual([5, 3, 2])
    expect(list[1]?.acked_at).toBe('2026-11-28T11:00:00Z')
  })

  it('caps what it keeps', () => {
    const list: SignalDelivery[] = []
    for (let i = 1; i <= 5; i++) upsertDelivery(list, delivery(i), 3)
    expect(list.map((d) => d.seq)).toEqual([5, 4, 3])
  })

  it('applies stream events and ignores malformed data', () => {
    const st = fresh()
    applyEvent(st, 'delivery', JSON.stringify(delivery(7)))
    applyEvent(st, 'delivery', 'not json')
    applyEvent(st, 'delivery', JSON.stringify({ nope: true }))
    applyEvent(st, 'delivery', JSON.stringify(delivery(7, { acked_at: '2026-11-28T11:00:00Z' })))
    expect(st.deliveries).toHaveLength(1)
    expect(st.unseen).toBe(1)
    applyEvent(st, 'agents', JSON.stringify({ agents: [{ id: 'a', handle: '@dan/x-0011aabb', name: 'x', person: 'Dan', last_seen_at: '2026-11-28T10:00:00Z', live_sessions: 1, own: true }] }))
    expect(st.agents).toHaveLength(1)
    applyEvent(st, 'heartbeat', JSON.stringify({ at: '2026-11-28T10:00:00Z' }))
    expect(st.state).toBe('live')
    applyEvent(st, 'end', JSON.stringify({ reason: 'lifetime' }))
    expect(st.state).toBe('connecting')
    applyEvent(st, 'end', JSON.stringify({ reason: 'session' }))
    expect(st.state).toBe('ended')
  })

  it('reports status', () => {
    const now = new Date('2026-11-28T12:00:00Z')
    expect(deliveryStatus(delivery(1), now)).toBe('waiting')
    expect(deliveryStatus(delivery(1, { acked_at: '2026-11-28T11:00:00Z' }), now)).toBe('acknowledged')
    expect(deliveryStatus(delivery(1, { expires_at: '2026-11-28T11:00:00Z' }), now)).toBe('expired')
  })
})

class FakeSource implements EventSourceLike {
  readyState = 0
  onopen: ((ev: Event) => unknown) | null = null
  onerror: ((ev: Event) => unknown) | null = null
  listeners = new Map<string, ((ev: MessageEvent) => void)[]>()
  closed = false
  constructor(readonly url: string) {}
  addEventListener(type: string, fn: (ev: MessageEvent) => void) {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), fn])
  }
  emit(type: string, data: unknown) {
    for (const fn of this.listeners.get(type) ?? []) fn(new MessageEvent(type, { data: JSON.stringify(data) }))
  }
  close() {
    this.closed = true
    this.readyState = 2
  }
}

describe('the live stream', () => {
  afterEach(() => {
    stop()
    vi.unstubAllGlobals()
  })

  function stubFetch() {
    const seen: string[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: Request) => {
      seen.push(input.url)
      const path = new URL(input.url).pathname
      const body = path.endsWith('/signals/deliveries')
        ? { deliveries: [delivery(4)], cursor: 4, more: false }
        : path.endsWith('/agents') ? { agents: [] } : { principal: { id: 'x', kind: 'human', display_name: 'Dan' }, auth_method: 'session', base_path: '' }
      return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }))
    return seen
  }

  it('opens one same-origin GET after the cursor and applies its events', async () => {
    stubFetch()
    const sources: FakeSource[] = []
    const ended = vi.fn()
    setStreamFactory((url) => {
      const s = new FakeSource(url)
      sources.push(s)
      return s
    }, ended)
    await startActivity()
    expect(sources).toHaveLength(1)
    const url = new URL(sources[0]!.url, 'http://localhost')
    expect(url.pathname).toMatch(/\/api\/v1\/signals\/stream$/)
    expect(url.searchParams.get('after')).toBe('4')
    // No token or credential ever goes into the URL.
    expect([...url.searchParams.keys()]).toEqual(['after'])
    expect(activity.deliveries.map((d) => d.seq)).toEqual([4])

    sources[0]!.onopen?.(new Event('open'))
    expect(activity.state).toBe('live')
    sources[0]!.emit('delivery', delivery(9))
    expect(activity.deliveries.map((d) => d.seq)).toEqual([9, 4])
    expect(activity.unseen).toBe(1)

    // A second start while live opens nothing new.
    await startActivity()
    expect(sources).toHaveLength(1)

    sources[0]!.emit('end', { reason: 'session' })
    expect(sources[0]!.closed).toBe(true)
    expect(activity.state).toBe('ended')
    expect(ended).toHaveBeenCalledOnce()
  })

  it('pauses when the server refuses the stream', async () => {
    const seen = stubFetch()
    let src: FakeSource | undefined
    setStreamFactory((url) => (src = new FakeSource(url)))
    await startActivity()
    src!.readyState = 2
    src!.onerror?.(new Event('error'))
    expect(activity.state).toBe('paused')
    await Promise.resolve()
    // It asks the API whether the session is still there (a 401 signs in again).
    expect(seen.some((u) => u.endsWith('/session'))).toBe(true)
  })
})

describe('ActivityView', () => {
  afterEach(() => {
    stop()
    vi.unstubAllGlobals()
  })

  it('renders names and handles as text, never markup', async () => {
    const evil = '<img src=x onerror=alert(1)>'
    vi.stubGlobal('fetch', vi.fn(async (input: Request) => {
      const path = new URL(input.url).pathname
      const body = path.endsWith('/signals/deliveries')
        ? { deliveries: [delivery(1, { agent: evil, scope: evil, from: { name: evil, agent: evil } })], cursor: 1 }
        : { agents: [{ id: 'a', handle: evil, name: evil, person: evil, repo: evil, branch: evil, last_seen_at: '2026-11-28T10:00:00Z', live_sessions: 1, own: true }] }
      return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }))
    setStreamFactory((url) => new FakeSource(url))
    const { default: ActivityView } = await import('@/views/ActivityView.vue')
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/', component: ActivityView }, { path: '/s/:p(.*)', component: { render: () => null } }] })
    await router.push('/')
    const w = mount(ActivityView, { global: { plugins: [router] } })
    await vi.waitFor(() => expect(w.findAll('tbody tr')).toHaveLength(2))
    expect(w.find('img').exists()).toBe(false)
    expect(w.text()).toContain(evil)
    w.unmount()
  })
})
