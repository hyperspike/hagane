import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'

const records = [
  { path: 'docs/decisions/a.md', title: 'Alpha', status: 'accepted' },
  { path: 'docs/decisions/b.md', title: 'Bravo', status: 'proposed' },
  { path: 'docs/decisions/c.md', title: 'Charlie', status: 'proposed' },
  { path: 'docs/decisions/d.md', title: 'Delta', status: 'proposed' },
  { path: 'docs/decisions/e.md', title: 'Echo', status: 'other' },
]
const links = [
  { from: 'docs/decisions/b.md', to: 'docs/decisions/a.md', kind: 'references', confidence: 100 },
  { from: 'docs/decisions/c.md', to: 'docs/decisions/a.md', kind: 'references', confidence: 100 },
  { from: 'docs/decisions/e.md', to: 'docs/decisions/a.md', kind: 'references', confidence: 100 },
]

vi.mock('@/api/client', () => ({
  api: { GET: vi.fn() },
  call: vi.fn(async () => ({ graph: { repo: 'r', ref: 'main' }, decisions: { records, links } })),
}))

import DecisionsView from '@/views/graph/DecisionsView.vue'

async function mountView() {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:p(.*)*', component: { template: '<div />' } }] })
  await router.push('/graph/decisions?scope=s&repo=r')
  const w = mount(DecisionsView, { global: { plugins: [router], stubs: { GraphNav: true, GraphPicker: true, TrustBadge: true } } })
  await flushPromises()
  return w
}
const key = (w: Awaited<ReturnType<typeof mountView>>, label: string) => w.findAll('button.dag-key').find((b) => b.text().startsWith(label))!
const faint = (w: Awaited<ReturnType<typeof mountView>>) =>
  w.findAll('g.dag-node').filter((n) => n.classes('faint')).map((n) => n.attributes('id'))

describe('DecisionsView status filter', () => {
  it('lists and highlights the records of a clicked status', async () => {
    const w = await mountView()
    expect(key(w, 'proposed').text()).toBe('proposed 3')
    expect(key(w, 'no status').text()).toBe('no status 1')
    expect(key(w, 'superseded').attributes('disabled')).toBeDefined()
    expect(w.find('.dag-filtered').exists()).toBe(false)

    await key(w, 'proposed').trigger('click')
    expect(key(w, 'proposed').attributes('aria-pressed')).toBe('true')
    const list = w.find('.dag-filtered')
    expect(list.find('h2').text()).toContain('Proposed records (3)')
    expect(list.findAll('li > a').map((a) => a.text())).toEqual(['Bravo', 'Charlie', 'Delta'])
    // Delta cites nothing, so it is listed but not drawn; the others stay in the graph, dimmed.
    expect(faint(w)).toEqual(['dag-docs/decisions/a.md', 'dag-docs/decisions/e.md'])

    await key(w, 'proposed').trigger('click')
    expect(w.find('.dag-filtered').exists()).toBe(false)
    expect(faint(w)).toEqual([])
  })

  it('can show only the chosen status in the graph', async () => {
    const w = await mountView()
    await key(w, 'proposed').trigger('click')
    await w.find('.dag-controls label:last-of-type input').setValue(true)
    // Without Alpha the proposed records cite nothing, so all are unlinked.
    expect(w.find('.dag-scroll').exists()).toBe(false)
    expect(w.findAll('ul.dag-isolated')[1]!.findAll('li > a').map((a) => a.text())).toEqual(['Bravo', 'Charlie', 'Delta'])
    expect(w.find('.dag-filtered').findAll('li > a')).toHaveLength(3)
  })

  it('selects a listed record', async () => {
    const w = await mountView()
    await key(w, 'proposed').trigger('click')
    await w.find('.dag-filtered li > a').trigger('click')
    expect(w.find('.dag-detail h2').text()).toBe('Bravo')
    expect(w.find('#dag-docs\\/decisions\\/b\\.md').classes('chosen')).toBe(true)
  })
})
