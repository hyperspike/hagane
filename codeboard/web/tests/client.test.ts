import { describe, expect, it, vi } from 'vitest'
import { createApi, makeMiddleware, call, ApiError } from '@/api/client'

function setup(status = 200, body: unknown = { ok: true }) {
  const seen: Request[] = []
  const fetchImpl = vi.fn(async (input: Request) => {
    seen.push(input)
    return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
  }) as unknown as typeof fetch
  const unauthorized = vi.fn()
  const csrf = vi.fn(async () => 'tok-123')
  const api = createApi('http://localhost/portal/api/v1', fetchImpl, makeMiddleware({ csrf, unauthorized }))
  return { api, seen, unauthorized, csrf }
}

describe('API client middleware', () => {
  it('does not send the CSRF token on GET', async () => {
    const { api, seen, csrf } = setup(200, { scopes: [] })
    await call(api.GET('/scopes'))
    expect(seen[0]?.headers.get('X-CSRF-Token')).toBeNull()
    expect(seen[0]?.credentials).toBe('same-origin')
    expect(csrf).not.toHaveBeenCalled()
  })

  it('sends the CSRF token on POST', async () => {
    const { api, seen } = setup(200, { outcome: 'cancelled', message: 'Promotion request cancelled.' })
    const r = await call(api.POST('/promotions/{id}/cancel', { params: { path: { id: '00000000-0000-0000-0000-000000000001' } } }))
    expect(seen[0]?.method).toBe('POST')
    expect(seen[0]?.headers.get('X-CSRF-Token')).toBe('tok-123')
    expect(r.message).toBe('Promotion request cancelled.')
  })

  it('redirects to sign-in on 401', async () => {
    const { api, unauthorized } = setup(401, { error: 'unauthenticated', message: 'Sign in.' })
    await expect(call(api.GET('/session'))).rejects.toBeInstanceOf(ApiError)
    expect(unauthorized).toHaveBeenCalledOnce()
  })

  it('turns the Error schema into an ApiError', async () => {
    const { api, unauthorized } = setup(409, { error: 'stale', message: 'The memory changed.', request_id: 'req-9' })
    const err = await call(api.GET('/scopes')).catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect((err as ApiError).message).toBe('The memory changed.')
    expect((err as ApiError).code).toBe('stale')
    expect((err as ApiError).requestId).toBe('req-9')
    expect(unauthorized).not.toHaveBeenCalled()
  })

  it('navigates to the login page with the current path by default', async () => {
    const assign = vi.fn()
    const orig = window.location
    Object.defineProperty(window, 'location', { configurable: true, value: { ...orig, pathname: '/portal/m/abc', search: '?scope=a/b', assign } })
    const { redirectToLogin } = await import('@/api/client')
    redirectToLogin()
    expect(assign).toHaveBeenCalledWith(expect.stringMatching(/\/login\?next=%2Fportal%2Fm%2Fabc%3Fscope%3Da%2Fb$/))
    Object.defineProperty(window, 'location', { configurable: true, value: orig })
  })
})
