import { ref, shallowRef, watch, type Ref, type ShallowRef, type WatchSource } from 'vue'
import { useRoute } from 'vue-router'
import { ApiError, toApiError } from '@/api/client'

export interface Async<T> {
  data: ShallowRef<T | undefined>
  error: ShallowRef<ApiError | null>
  loading: Ref<boolean>
  reload: () => Promise<void>
}

/** Runs fn now and whenever source (by default the route) changes; stale results are dropped. */
export function useAsync<T>(fn: () => Promise<T>, source?: WatchSource<unknown>): Async<T> {
  const route = useRoute()
  const data = shallowRef<T>()
  const error = shallowRef<ApiError | null>(null)
  const loading = ref(false)
  let seq = 0
  async function reload(): Promise<void> {
    const my = ++seq
    loading.value = true
    error.value = null
    try {
      const d = await fn()
      if (my === seq) data.value = d
    } catch (e) {
      if (my === seq) {
        error.value = e instanceof ApiError ? e : toApiError(e)
        data.value = undefined
      }
    } finally {
      if (my === seq) loading.value = false
    }
  }
  watch(source ?? (() => route.fullPath), reload, { immediate: true })
  return { data, error, loading, reload }
}

/** A route query value as a string ("" when absent). */
export function qs(v: unknown): string {
  if (Array.isArray(v)) return typeof v[0] === 'string' ? v[0] : ''
  return typeof v === 'string' ? v : ''
}

/** A route query flag: present and not "0"/"false". */
export function qflag(v: unknown): boolean {
  const s = qs(v)
  return s !== '' && s !== '0' && s !== 'false'
}
