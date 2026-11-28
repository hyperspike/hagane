// Fails when the built index.html would break the CSP: inline scripts or
// styles, style attributes, inline event handlers or off-origin assets.
import { readFileSync } from 'node:fs'
import { join, dirname } from 'node:path'
import { fileURLToPath } from 'node:url'

const dist = join(dirname(fileURLToPath(import.meta.url)), '..', '..', 'internal', 'webui', 'dist')
const html = readFileSync(join(dist, 'index.html'), 'utf8')
const problems = []

for (const m of html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/gi)) {
  if (!/\bsrc\s*=/.test(m[1]) || m[2].trim() !== '') problems.push(`inline script: ${m[0].slice(0, 80)}`)
}
if (/<style\b/i.test(html)) problems.push('inline <style> element')
if (/\sstyle\s*=/i.test(html)) problems.push('style= attribute')
if (/\son[a-z]+\s*=/i.test(html)) problems.push('inline event handler attribute')
for (const m of html.matchAll(/\b(?:src|href)\s*=\s*["']([^"']+)["']/gi)) {
  if (/^(?:[a-z][a-z0-9+.-]*:|\/\/)/i.test(m[1])) problems.push(`off-origin or scheme URL: ${m[1]}`)
}
if (!html.includes('<base href="/__CODEBOARD_BASE__/">')) problems.push('missing <base href="/__CODEBOARD_BASE__/"> placeholder')

if (problems.length) {
  console.error('dist/index.html violates the CSP rules:\n  ' + problems.join('\n  '))
  process.exit(1)
}
console.log('dist/index.html: no inline scripts, styles or style attributes')
