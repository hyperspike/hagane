import axios from 'axios'

const BASE = import.meta.env.VITE_API
const api = axios.create()

export function getItem(id: number) {
  return fetch(`/api/items/${id}`)
}

export function addItem() {
  return fetch('/api/items', { method: 'POST', body: '{}' })
}

export const health = () => axios.get('/api/health')

export const order = (id: string) => api.get(`${BASE}/api/orders/${id}?full=1`)

export const asset = () => fetch('/static/app.css')

export const missing = () => fetch('/api/nowhere')
