import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import AttributionInfo from '@/components/AttributionInfo.vue'

describe('AttributionInfo', () => {
  it('shows the summary and only the recorded client metadata', () => {
    const w = mount(AttributionInfo, { props: { attribution: { summary: 'MCP via Claude Code', channel: 'mcp', auth_method: 'oauth', tool: '<b>memory_create</b>' } } })
    expect(w.text()).toContain('MCP via Claude Code')
    const dts = w.findAll('dt').map((d) => d.text())
    expect(dts).toEqual(['Entry point', 'Authentication', 'MCP client name', 'Tool'])
    expect(w.find('dl').text()).toContain('Not recorded')
    expect(w.find('b').exists()).toBe(false)
  })
  it('omits the details without a channel', () => {
    const w = mount(AttributionInfo, { props: { attribution: { summary: 'Portal' } } })
    expect(w.find('details').exists()).toBe(false)
    expect(w.text()).toBe('Portal')
  })
})
