import { GET, POST, request } from './modules/fetch'

const appSubUrl = ''

export function issueInfo(repoLink: string, index: number) {
  return GET(`${repoLink}/issues/${index}/info`)
}

export const labels = (owner: string, repo: string) => POST(`${appSubUrl}/${owner}/${repo}/labels`)

export const version = () => request('/api/v2/version')

export const users = (id: number) => GET(`/api/v1/users/${id}`)

export const stats = () => GET(`${appSubUrl}/admin/stats`)

export const anything = (url: string, x: string) => GET(`${url}/${x}`)
