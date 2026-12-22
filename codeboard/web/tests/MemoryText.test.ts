import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import MemoryText from '@/components/MemoryText.vue'
import type { MdNode } from '@/api/types'

const render = (nodes: MdNode[]) => mount(MemoryText, { props: { nodes }, attachTo: document.body })

describe('MemoryText', () => {
  it('renders markup in text nodes as text', () => {
    const w = render([
      { tag: 'p', children: [{ tag: 'text', text: '<script>alert(1)</script>' }, { tag: 'text', text: '<img src=x onerror="alert(2)">' }] },
    ])
    expect(w.find('script').exists()).toBe(false)
    expect(w.find('img').exists()).toBe(false)
    expect(w.find('p').text()).toBe('<script>alert(1)</script><img src=x onerror="alert(2)">')
    w.unmount()
  })

  it('maps tags to fixed elements and never renders unknown tags', () => {
    const w = render([
      { tag: 'h3', children: [{ tag: 'text', text: 'Title' }] },
      { tag: 'ul', children: [{ tag: 'li', children: [{ tag: 'strong', children: [{ tag: 'text', text: 'bold' }] }] }] },
      { tag: 'pre', children: [{ tag: 'code', text: 'x < y' }] },
      // Not in the schema: must not become an element.
      { tag: 'script' as MdNode['tag'], text: 'evil()', children: [{ tag: 'text', text: ' child' }] },
      { tag: 'iframe' as MdNode['tag'], children: [] },
    ])
    expect(w.find('h3').text()).toBe('Title')
    expect(w.find('ul li strong').text()).toBe('bold')
    expect(w.find('pre code').text()).toBe('x < y')
    expect(w.find('script').exists()).toBe(false)
    expect(w.find('iframe').exists()).toBe(false)
    expect(w.element.parentElement?.textContent).toContain('evil() child')
    w.unmount()
  })

  it('drops javascript: and data: hrefs', () => {
    const w = render([
      { tag: 'a', href: 'javascript:alert(1)', children: [{ tag: 'text', text: 'js' }] },
      { tag: 'a', href: 'JaVaScRiPt:alert(1)', children: [{ tag: 'text', text: 'js2' }] },
      { tag: 'a', href: 'java\tscript:alert(1)', children: [{ tag: 'text', text: 'js3' }] },
      { tag: 'a', href: 'data:text/html,<script>alert(1)</script>', children: [{ tag: 'text', text: 'data' }] },
      { tag: 'a', href: 'https://example.com/a', children: [{ tag: 'text', text: 'ok' }] },
    ])
    const links = w.findAll('a')
    expect(links).toHaveLength(1)
    expect(links[0]?.attributes('href')).toBe('https://example.com/a')
    expect(links[0]?.attributes('rel')).toBe('noopener noreferrer nofollow')
    expect(w.text()).toContain('js')
    expect(w.text()).toContain('data')
    w.unmount()
  })

  it('renders images as placeholders', () => {
    const w = render([{ tag: 'image', text: 'diagram <b>' }])
    expect(w.find('img').exists()).toBe(false)
    expect(w.text()).toBe('[image: diagram <b>]')
    w.unmount()
  })
})
