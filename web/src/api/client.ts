import createClient, { type Middleware } from 'openapi-fetch'
import type { paths } from './schema'
import type { ApiErrorBody, NodeView } from './types'
import { base, loginURL } from '@/lib/base'
import { status } from '@/lib/status'

/** An API failure, carrying what the views may show to the person. */
export class ApiError extends Error {
  readonly code: string
  readonly status: number
  readonly requestId: string | undefined
  readonly candidates: NodeView[] | undefined

  constructor(message: string, opts: { code?: string; status?: number; requestId?: string; candidates?: NodeView[] } = {}) {
    super(message)
    this.name = 'ApiError'
    this.code = opts.code ?? 'internal'
    this.status = opts.status ?? 0
    this.requestId = opts.requestId
    this.candidates = opts.candidates
  }
}

const safeMethods = new Set(['GET', 'HEAD', 'OPTIONS'])

export interface MiddlewareOptions {
  /** The session's CSRF token, loading the session first if needed. */
  csrf: () => Promise<string | undefined>
  /** Called on a 401; the default navigates to the sign-in page. */
  unauthorized: () => void
}

export function redirectToLogin(): void {
  const next = window.location.pathname + window.location.search
  window.location.assign(loginURL(next))
}

/** Adds X-CSRF-Token to state-changing requests and sends 401s to sign-in. */
export function makeMiddleware(opts: MiddlewareOptions): Middleware {
  return {
    async onRequest({ request }) {
      if (!safeMethods.has(request.method.toUpperCase())) {
        const token = await opts.csrf()
        if (token) request.headers.set('X-CSRF-Token', token)
      }
      return request
    },
    onResponse({ response }) {
      if (response.status === 401) opts.unauthorized()
      return response
    },
  }
}

let csrfSource: () => Promise<string | undefined> = async () => undefined

/** Registers where the middleware finds the CSRF token (the session store). */
export function setCsrfSource(fn: () => Promise<string | undefined>): void {
  csrfSource = fn
}

export function createApi(baseUrl: string, fetchImpl?: typeof fetch, mw?: Middleware) {
  const client = createClient<paths>({
    baseUrl,
    credentials: 'same-origin',
    querySerializer: { array: { style: 'form', explode: false } },
    ...(fetchImpl ? { fetch: fetchImpl } : {}),
  })
  client.use(mw ?? makeMiddleware({ csrf: () => csrfSource(), unauthorized: redirectToLogin }))
  return client
}

export const api = createApi(`${base}/api/v1`)

type Result<T> = { data?: T; error?: unknown; response: Response }

/** Unwraps an openapi-fetch result, throwing an ApiError on failure. */
export async function call<T>(p: Promise<Result<T>>): Promise<T> {
  let r: Result<T>
  try {
    r = await p
  } catch (e) {
    throw new ApiError(e instanceof Error && e.message ? `The server could not be reached: ${e.message}` : 'The server could not be reached.', { code: 'unavailable' })
  }
  if (r.response.ok && r.error === undefined) return r.data as T
  throw toApiError(r.error, r.response)
}

export function toApiError(body: unknown, response?: Response): ApiError {
  const st = response?.status ?? 0
  if (body && typeof body === 'object' && 'message' in body) {
    const b = body as Partial<ApiErrorBody>
    const err = new ApiError(String(b.message ?? 'Request failed.'), {
      code: b.error ?? 'internal',
      status: st,
      ...(b.request_id ? { requestId: b.request_id } : {}),
      ...(b.candidates ? { candidates: b.candidates } : {}),
    })
    if (err.requestId) status.requestId = err.requestId
    return err
  }
  if (st === 401) return new ApiError('Your session has ended. Sign in again.', { code: 'unauthenticated', status: st })
  return new ApiError(`Request failed${st ? ` (HTTP ${st})` : ''}.`, { status: st })
}

/** Drops empty strings, false and undefined so they are not sent. */
export function q<T extends Record<string, unknown>>(o: T): T {
  const out: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(o)) {
    if (v === undefined || v === null || v === '' || v === false) continue
    if (Array.isArray(v) && v.length === 0) continue
    out[k] = v
  }
  return out as T
}
