import { test, expect, Page } from '@playwright/test';

// Live signals and agent activity (docs/decisions/web-ui.md). The Go
// launcher (integration/security/portal_e2e_test.go) registers an agent for
// the maintainer and keeps sending it signals whose subject and body
// contain ACTIVITY_SECRET while this runs.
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

test('the activity page shows deliveries to your agents live, never their text', async ({ page }) => {
  await page.goto('/portal/login');
  await page.getByLabel('Personal access token').fill(env('TOKEN_MAINT'));
  await page.getByRole('button', { name: 'Sign in with token' }).click();
  await expect(page).toHaveURL(/\/portal\/$/);

  const stream = page.waitForResponse((r) => r.url().includes('/api/v1/signals/stream'));
  await page.getByRole('link', { name: /^Activity/ }).click();
  await expect(page.getByRole('heading', { name: 'Activity', level: 1 })).toBeVisible();
  const res = await stream;
  expect(res.status()).toBe(200);
  expect(res.headers()['content-type']).toBe('text/event-stream');
  // EventSource sends no CSRF token and the stream needs none.
  expect(res.request().method()).toBe('GET');
  expect(res.request().headers()['x-csrf-token']).toBeUndefined();

  await expect(page.getByRole('status').filter({ hasText: 'Live' })).toBeVisible();
  await expect(page.getByText(env('AGENT_HANDLE')).first()).toBeVisible();

  // New deliveries arrive without a reload.
  const rows = page.locator('table.activity-signals tbody tr');
  await expect(rows.first()).toBeVisible({ timeout: 10_000 });
  const before = await rows.count();
  await expect.poll(async () => rows.count(), { timeout: 15_000 }).toBeGreaterThan(before);

  // The subject and body stay in the agent's inbox.
  await expect(page.getByText(env('ACTIVITY_SECRET'))).toHaveCount(0);
  expect(await page.content()).not.toContain(env('ACTIVITY_SECRET'));

  // Signing out ends the session and the stream.
  await page.getByRole('button', { name: 'Sign out' }).first().click();
  await expect(page).toHaveURL(/\/portal\/login/);
});
