const BASE = import.meta.env.VITE_PORTAL

export const login = () => fetch('/portal/login')

export const approve = (id: number) => fetch(`${BASE}/m/${id}/approve`, { method: 'POST' })
