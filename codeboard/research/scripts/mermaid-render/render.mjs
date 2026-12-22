// Renders Mermaid files with the real Mermaid library in headless Chromium,
// to check that codeboard's diagrams (export.DiffMermaid) parse and draw,
// and that hostile labels stay text.
//
// Usage, from the repository root (Playwright comes from e2e/):
//   npm install --prefix DIR --ignore-scripts mermaid@11
//   node research/scripts/mermaid-render/render.mjs DIR/node_modules/mermaid/dist/mermaid.min.js OUT_DIR FILE.mmd...
// Writes OUT_DIR/<name>.svg and .png per input and exits 1 if any fails to render or
// its SVG holds a <script>, an on* attribute or a foreign link.
import { createRequire } from 'node:module';
import { readFileSync, writeFileSync, mkdirSync } from 'node:fs';
import { basename, resolve } from 'node:path';

const require = createRequire(resolve('e2e/package.json'));
const { chromium } = require('playwright');
const [mermaidJS, outDir, ...files] = process.argv.slice(2);
mkdirSync(outDir, { recursive: true });

const browser = await chromium.launch();
const page = await browser.newPage();
await page.setContent('<!doctype html><body></body>');
await page.addScriptTag({ content: readFileSync(mermaidJS, 'utf8') });
await page.evaluate(() => window.mermaid.initialize({ startOnLoad: false, securityLevel: 'strict' }));
let failed = 0;
for (const f of files) {
  const text = readFileSync(f, 'utf8');
  const res = await page.evaluate(async (t) => {
    try {
      const { svg } = await window.mermaid.render('d' + Math.random().toString(36).slice(2), t);
      return { svg };
    } catch (e) {
      return { error: String(e && e.message || e) };
    }
  }, text);
  if (res.error) {
    console.log(`FAIL ${f}: ${res.error}`);
    failed++;
    continue;
  }
  const bad = /<script|\son[a-z]+=|href="(?!#)|xlink:href="(?!#)/i.exec(res.svg);
  if (bad) {
    console.log(`UNSAFE ${f}: ${bad[0]}`);
    failed++;
  }
  const out = resolve(outDir, basename(f).replace(/\.[^.]*$/, ''));
  writeFileSync(out + '.svg', res.svg);
  // Mermaid's labels are HTML, so the SVG is drawn in the page (a viewer
  // reading the file as XML would reject <br>) and screenshotted there.
  await page.evaluate((svg) => { document.body.innerHTML = svg; }, res.svg);
  await page.locator('body > svg').screenshot({ path: out + '.png' });
  console.log(`ok ${f} -> ${out}.svg, .png (${res.svg.length} bytes)`);
}
await browser.close();
process.exit(failed ? 1 : 0);
