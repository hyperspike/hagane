import { reactive } from 'vue'
import { api, call, setCsrfSource, ApiError, toApiError } from './client'
import type { SessionInfo } from './types'

// The session is loaded once. The CSRF token stays in this module's memory:
// never in storage, cookies or URLs.
export const session = reactive<{ info: SessionInfo | null; error: ApiError | null }>({ info: null, error: null })

let pending: Promise<SessionInfo> | null = null

export function loadSession(): Promise<SessionInfo> {
  if (!pending) {
    pending = call(api.GET('/session')).then(
      (info) => {
        session.info = info
        session.error = null
        return info
      },
      (e: unknown) => {
        pending = null
        session.error = e instanceof ApiError ? e : toApiError(e)
        throw e
      },
    )
  }
  return pending
}

export function csrfToken(): string {
  return session.info?.csrf ?? ''
}

setCsrfSource(async () => (await loadSession()).csrf)
