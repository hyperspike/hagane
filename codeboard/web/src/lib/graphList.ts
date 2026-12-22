import { shallowRef } from 'vue'
import { api, call } from '@/api/client'
import type { Graph, GraphList } from '@/api/types'

const list = shallowRef<GraphList | null>(null)
let pending: Promise<GraphList> | null = null

/** The graphs the caller can browse, loaded once per page load. */
export function loadGraphList(force = false): Promise<GraphList> {
  if (force) pending = null
  if (!pending) {
    pending = call(api.GET('/graphs')).then(
      (l) => {
        list.value = l
        return l
      },
      (e: unknown) => {
        pending = null
        throw e
      },
    )
  }
  return pending
}

export function graphListRef() {
  return list
}

/** Repositories of a scope, each with its branch graphs. */
export function reposOf(l: GraphList | null | undefined, scope: string): Map<string, Graph[]> {
  const m = new Map<string, Graph[]>()
  const s = l?.scopes.find((x) => x.scope.path === scope || x.scope.id === scope)
  for (const g of s?.graphs ?? []) {
    const arr = m.get(g.repo) ?? []
    arr.push(g)
    m.set(g.repo, arr)
  }
  return m
}

/** The branches of one repository (or of the only repository). */
export function branchesOf(l: GraphList | null | undefined, scope: string, repo: string): Graph[] {
  const repos = reposOf(l, scope)
  if (repo) return repos.get(repo) ?? []
  return repos.size === 1 ? [...repos.values()][0] ?? [] : []
}
