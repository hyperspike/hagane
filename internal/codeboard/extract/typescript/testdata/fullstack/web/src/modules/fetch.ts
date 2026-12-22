// A fetch wrapper and method helpers, as in Gitea.
export function request(url: string, { method = 'GET', ...other }: { method?: string } = {}) {
  return fetch(url, { method, ...other })
}

export const GET = (url: string, opts?: object) => request(url, { method: 'GET', ...opts })
export const POST = (url: string, opts?: object) => request(url, { method: 'POST', ...opts })
