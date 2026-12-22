import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { qs } from './useAsync'

/** The graph a graph page shows: scope, repo and branch from the query. */
export interface GraphRef {
  scope: string
  repo: string
  ref: string
}

export function useGraphRef() {
  const route = useRoute()
  return computed<GraphRef>(() => ({ scope: qs(route.query.scope), repo: qs(route.query.repo), ref: qs(route.query.ref) }))
}

/** API query parameters for a graph (empty repo/ref omitted). */
export function graphQuery(g: GraphRef): { scope: string; repo?: string; ref?: string } {
  return { scope: g.scope, ...(g.repo ? { repo: g.repo } : {}), ...(g.ref ? { ref: g.ref } : {}) }
}

/** Route query for a graph page link. */
export function graphLinkQuery(g: GraphRef, extra: Record<string, string> = {}): Record<string, string> {
  const o: Record<string, string> = { scope: g.scope }
  if (g.repo) o.repo = g.repo
  if (g.ref) o.ref = g.ref
  return { ...o, ...extra }
}

/** "file:line" for a node or edge. */
export function where(file: string | undefined, line: number | undefined): string {
  if (!file) return ''
  return line ? `${file}:${line}` : file
}

// A deterministic categorical palette: mid-lightness hues that read on both
// the light and the dark background.
const palette = ['#2f7fd1', '#d9622b', '#2a9d6a', '#b8489c', '#c99a12', '#5b6cd8', '#c4414e', '#1e9aa8', '#7f8f2a', '#9a5fd0', '#d17b9f', '#4f8a3c']

export function communityColor(id: number | undefined): string {
  if (id === undefined || id === null || id < 0) return '#8a97a0'
  return palette[id % palette.length] ?? '#8a97a0'
}
