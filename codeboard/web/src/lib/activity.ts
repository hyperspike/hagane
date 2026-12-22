import { reactive } from 'vue'
import { api, call, redirectToLogin } from '@/api/client'
import type { AgentInfo, SignalDelivery, StreamEnd } from '@/api/types'
import { apiURL } from './base'

// Live signal delivery status and agent activity
// (docs/decisions/web-ui.md, "Live signals and agent activity").
//
// The page loads the newest deliveries and the person's agents, then opens
// one EventSource on GET /signals/stream after that cursor. EventSource is
// same-origin and sends the session cookie; it cannot set headers, which
// is why the stream is a GET that changes nothing and needs no CSRF token.
// The browser reconnects by itself after the server's bounded lifetime or
// a drain, resuming with Last-Event-ID. Everything received is data
// written by people and agents, and is rendered as text.

/** At most this many deliveries are kept in memory. */
export const maxDeliveries = 200

export type LiveState = 'idle' | 'connecting' | 'live' | 'paused' | 'ended'

export interface ActivityState {
  state: LiveState
  /** Why the stream is paused, for the person. */
  reason: string
  deliveries: SignalDelivery[]
  agents: AgentInfo[]
  /** Deliveries received live since the page was last looked at. */
  unseen: number
  /** Older deliveries can be loaded with "before". */
  more: boolean
}

export const activity = reactive<ActivityState>({ state: 'idle', reason: '', deliveries: [], agents: [], unseen: 0, more: false })

export function deliveryKey(d: Pick<SignalDelivery, 'signal_id' | 'agent_id'>): string {
  return `${d.signal_id}/${d.agent_id}`
}

/** Inserts or updates a delivery, newest (highest seq) first; returns true if it was new. */
export function upsertDelivery(list: SignalDelivery[], d: SignalDelivery, cap = maxDeliveries): boolean {
  const k = deliveryKey(d)
  const i = list.findIndex((x) => deliveryKey(x) === k)
  if (i >= 0) {
    list.splice(i, 1, d)
    return false
  }
  let at = list.findIndex((x) => x.seq < d.seq)
  if (at < 0) at = list.length
  list.splice(at, 0, d)
  if (list.length > cap) list.splice(cap)
  return true
}

function parse<T>(data: unknown): T | null {
  if (typeof data !== 'string') return null
  try {
    const v: unknown = JSON.parse(data)
    return v && typeof v === 'object' ? (v as T) : null
  } catch {
    return null
  }
}

/** The status of a delivery as a short phrase. */
export function deliveryStatus(d: SignalDelivery, now: Date = new Date()): 'acknowledged' | 'expired' | 'waiting' {
  if (d.acked_at) return 'acknowledged'
  if (new Date(d.expires_at).getTime() <= now.getTime()) return 'expired'
  return 'waiting'
}

/** The minimal EventSource surface used, so tests can supply a fake. */
export interface EventSourceLike {
  readonly readyState: number
  onopen: ((ev: Event) => unknown) | null
  onerror: ((ev: Event) => unknown) | null
  addEventListener(type: string, fn: (ev: MessageEvent) => void): void
  close(): void
}

export type EventSourceFactory = (url: string) => EventSourceLike

const CLOSED = 2

let source: EventSourceLike | null = null
let factory: EventSourceFactory = (url) => new EventSource(url) as unknown as EventSourceLike
let onSessionEnded: () => void = redirectToLogin

/** For tests: replaces how the stream is opened and what a session end does. */
export function setStreamFactory(f: EventSourceFactory, ended?: () => void): void {
  factory = f
  if (ended) onSessionEnded = ended
}

/** Applies one stream event to the state. */
export function applyEvent(st: ActivityState, name: string, data: unknown): void {
  switch (name) {
    case 'delivery': {
      const d = parse<SignalDelivery>(data)
      if (d && typeof d.signal_id === 'string' && typeof d.seq === 'number' && upsertDelivery(st.deliveries, d)) st.unseen++
      break
    }
    case 'agents': {
      const a = parse<{ agents?: AgentInfo[] }>(data)
      if (a && Array.isArray(a.agents)) st.agents = a.agents
      break
    }
    case 'heartbeat':
      if (st.state === 'connecting') st.state = 'live'
      break
    case 'end': {
      const e = parse<StreamEnd>(data)
      if (e?.reason === 'session') {
        st.state = 'ended'
        st.reason = 'Your session has ended. Sign in again.'
      } else {
        // The browser reconnects by itself, resuming after the last id.
        st.state = 'connecting'
      }
      break
    }
  }
}

function open(after: number): void {
  stop()
  activity.state = 'connecting'
  activity.reason = ''
  const es = factory(apiURL('/signals/stream', { after: after > 0 ? String(after) : undefined }))
  source = es
  es.onopen = () => {
    if (source === es) activity.state = 'live'
  }
  es.onerror = () => {
    if (source !== es) return
    if (es.readyState === CLOSED) {
      // The server refused the stream (signed out, too many live views, a
      // restart): EventSource does not retry a refusal.
      activity.state = 'paused'
      activity.reason = 'Live updates stopped. Reload or reconnect to resume.'
      source = null
      // A 401 here sends the person to sign in, through the API middleware.
      void call(api.GET('/session')).catch(() => undefined)
    } else {
      activity.state = 'connecting'
    }
  }
  for (const name of ['delivery', 'agents', 'heartbeat', 'end']) {
    es.addEventListener(name, (ev: MessageEvent) => {
      if (source !== es) return
      applyEvent(activity, name, ev.data)
      if (activity.state === 'ended') {
        stop()
        activity.state = 'ended'
        onSessionEnded()
      }
    })
  }
}

/** Loads the newest deliveries and the agents, then goes live. */
export async function startActivity(): Promise<void> {
  if (source && source.readyState !== CLOSED) return
  const [page, agents] = await Promise.all([
    call(api.GET('/signals/deliveries', { params: { query: { limit: 50 } } })),
    call(api.GET('/agents')),
  ])
  activity.deliveries = []
  for (const d of page.deliveries) upsertDelivery(activity.deliveries, d)
  activity.more = page.more ?? false
  activity.agents = agents.agents
  activity.unseen = 0
  open(page.cursor)
}

/** Loads the page of deliveries before the oldest one shown. */
export async function loadOlder(): Promise<void> {
  const oldest = activity.deliveries[activity.deliveries.length - 1]
  if (!oldest) return
  const page = await call(api.GET('/signals/deliveries', { params: { query: { before: oldest.seq, limit: 50 } } }))
  for (const d of page.deliveries) upsertDelivery(activity.deliveries, d, Number.MAX_SAFE_INTEGER)
  activity.more = page.more ?? false
}

/** Closes the stream. */
export function stop(): void {
  if (source) source.close()
  source = null
  if (activity.state !== 'ended') activity.state = 'idle'
}

/** Marks live deliveries as seen. */
export function markSeen(): void {
  activity.unseen = 0
}
