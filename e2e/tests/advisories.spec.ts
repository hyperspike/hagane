import { test, expect, Page } from '@playwright/test';

// The advisories page (docs/decisions/dependency-advisories.md). The Go
// launcher (integration/security/portal_e2e_test.go, seedAdvisories)
// ingests a repository "app" whose code imports example.com/jose and whose
// go.mod also requires example.com/net, and imports an OSV record for each.
const env = (k: string) => {
  const v = process.env[k];
  if (!v) throw new Error(`missing ${k}`);
  return v;
};

const violations = new WeakMap<Page, string[]>();

test.beforeEach(async ({ page }) => {
  const seen: string[] = [];
  violations.set(page, seen);
  await page.exposeFunction('reportViolation', (d: string) => seen.push(d));
  await page.addInitScript(() => {
    document.addEventListener('securitypolicyviolation', (e) =>
      (window as any).reportViolation(`${e.violatedDirective} ${e.blockedURI}`));
  });
});

test.afterEach(async ({ page }) => {
  expect(violations.get(page) ?? [], 'CSP violations').toEqual([]);
});

test('advisories list each match at its level, worst first, and filter by level and text', async ({ page }) => {
  await page.goto('/portal/login');
  await page.getByLabel('Personal access token').fill(env('TOKEN_READER'));
  await page.getByRole('button', { name: 'Sign in with token' }).click();
  await expect(page).toHaveURL(/\/portal\/$/);

  await page.goto('/portal/graph/report?scope=acme/platform/payments&repo=app&ref=deps');
  await page.getByRole('navigation').getByRole('link', { name: 'Advisories' }).click();
  await expect(page.getByRole('heading', { name: 'Vulnerability advisories', level: 1 })).toBeVisible();

  const cards = page.locator('article.adv');
  await expect(cards).toHaveCount(2);
  // The imported one first, with its fixed version; the advisory's text is
  // shown as text, never markup.
  const first = cards.first();
  await expect(first.getByRole('link', { name: 'GHSA-aaaa-bbbb-cccc' })).toHaveAttribute('href', 'https://osv.dev/vulnerability/GHSA-aaaa-bbbb-cccc');
  await expect(first).toContainText('imported');
  await expect(first).toContainText('high');
  await expect(first).toContainText('CVE-2026-2222');
  await expect(first).toContainText('fixed in 1.5.0');
  await expect(first).toContainText('<script>alert(1)</script>');
  // Its import and use counts open on where the code imports and uses it.
  await first.getByRole('button', { name: '1 import' }).click();
  await expect(first.locator('.adv-sites')).toContainText('main.go:3');
  await first.getByRole('button', { name: '1 use' }).click();
  await expect(first.locator('.adv-sites')).toContainText('calls .::Sign @v1.4.1 (unresolved)');
  await expect(first.locator('.adv-sites').getByRole('link', { name: 'main.go::main' })).toBeVisible();
  await first.getByRole('button', { name: '1 use' }).click();
  await expect(first.locator('.adv-sites')).toHaveCount(0);
  await expect(cards.nth(1)).toContainText('GO-2026-0099');
  await expect(cards.nth(1)).toContainText('no code in this graph imports or uses it');
  // Its affected functions fold out, by package.
  const fns = cards.nth(1).locator('details.adv-fns');
  await expect(fns.locator('summary')).toHaveText('3 affected functions');
  await expect(fns.getByText('Render', { exact: true })).toBeHidden();
  await fns.locator('summary').click();
  await expect(fns.locator('.adv-pkg-name')).toHaveText(['example.com/net/html 2', 'example.com/net/http2 1']);
  await expect(fns.getByText('Transport.RoundTrip', { exact: true })).toBeVisible();

  await page.getByRole('button', { name: /Pinned only 1/ }).click();
  await expect(cards).toHaveCount(1);
  await expect(cards.first()).toContainText('example.com/net');
  await page.getByRole('button', { name: /Pinned only 1/ }).click();

  await page.getByPlaceholder('Filter by id, CVE, dependency or text').fill('cve-2026-2222');
  await expect(cards).toHaveCount(1);
  await expect(cards.first()).toContainText('example.com/jose');

  // The dependency links to its node.
  await cards.first().getByRole('link', { name: 'go:example.com/jose' }).click();
  await expect(page).toHaveURL(/\/graph\/node\?.*node=dep(%3A|:)go(%3A|:)example\.com(%2F|\/)jose/);
});
