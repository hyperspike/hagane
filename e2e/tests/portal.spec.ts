import { test, expect, Page } from '@playwright/test';

// The Go launcher (integration/security/portal_e2e_test.go) seeds the data,
// serves the portal with the built web UI, and passes tokens and ids
// through the environment.
const env = (k: string) => {
  const v = process.env[k];
  if (!v) throw new Error(`missing ${k}`);
  return v;
};

// Every test fails on a Content-Security-Policy violation the UI causes
// itself; the CSP test below adds one on purpose and checks it separately.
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

test.afterEach(async ({ page }, info) => {
  if (info.title.includes('Content-Security-Policy')) return;
  expect(violations.get(page) ?? [], 'CSP violations').toEqual([]);
});

async function signIn(page: Page, token: string) {
  await page.goto('/portal/login');
  await page.getByLabel('Personal access token').fill(token);
  await page.getByRole('button', { name: 'Sign in with token' }).click();
  await expect(page).toHaveURL(/\/portal\/$/);
}

test('a project reader navigates down the tree, sees labeled inherited memories, searches and opens history', async ({ page }) => {
  await signIn(page, env('TOKEN_READER'));

  // The navigator lists only the reader's scope.
  await expect(page.getByRole('link', { name: 'payments', exact: true })).toBeVisible();
  await expect(page.getByText('billing')).toHaveCount(0);
  await page.getByRole('link', { name: 'payments', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'payments', level: 1 })).toBeVisible();
  await expect(page.getByText('decision for acme/platform/payments')).toBeVisible();
  await expect(page.getByText('decision for acme/platform/billing')).toHaveCount(0);

  // Inherited: labeled, read-only, grouped by origin.
  await page.getByRole('link', { name: /Inherited from ancestors/ }).click();
  await expect(page.getByText('decision for acme', { exact: true })).toBeVisible();
  await expect(page.getByText('decision for acme/platform', { exact: true })).toBeVisible();
  await expect(page.getByText('Inherited · read-only').first()).toBeVisible();

  // Search uses the same service as MCP.
  await page.getByRole('searchbox', { name: 'Search memories' }).fill('zebracorn');
  await page.getByRole('button', { name: 'Search' }).first().click();
  await expect(page.getByText('decision for acme/platform/payments').first()).toBeVisible();
  await expect(page.getByText('billing')).toHaveCount(0);

  // History.
  await page.getByRole('link', { name: 'decision for acme/platform/payments' }).first().click();
  await expect(page.getByRole('heading', { name: 'History' })).toBeVisible();
  await page.getByText(/Revision 1/).first().click();
  await expect(page.getByRole('heading', { name: 'Lifecycle' })).toBeVisible();

  // A hidden memory looks like a missing one.
  await page.goto('/portal/m/' + env('HIDDEN_ID'));
  await expect(page.getByText('does not exist, or you do not have access')).toBeVisible();
  await page.goto('/portal/m/00000000-0000-0000-0000-000000000000');
  await expect(page.getByText('does not exist, or you do not have access')).toBeVisible();
});

test('the Content-Security-Policy is enforced and stored XSS stays inert', async ({ page }) => {
  await signIn(page, env('TOKEN_MAINT'));
  const dialogs: string[] = [];
  page.on('dialog', (d) => { dialogs.push(d.message()); void d.dismiss(); });

  const res = await page.goto('/portal/m/' + env('XSS_ID'));
  const csp = res?.headers()['content-security-policy'] ?? '';
  expect(csp).toContain("script-src 'self'");
  expect(csp).not.toContain('unsafe-inline');
  expect(csp).not.toContain('unsafe-eval');
  await expect(page.getByRole('heading', { level: 1 })).toContainText('<script>');
  expect(dialogs).toEqual([]);
  await expect(page.locator('main img')).toHaveCount(0);
  await expect(page.getByText('[image: p]')).toBeVisible();
  await expect(page.getByRole('link', { name: 'click' })).toHaveCount(0); // javascript: link is plain text
  expect(violations.get(page)).toEqual([]);

  // Inline script injected into the page is refused by the browser.
  const ran = await page.evaluate(() => {
    const s = document.createElement('script');
    s.textContent = 'window.__injected = true';
    document.head.appendChild(s);
    return (window as any).__injected === true;
  });
  expect(ran).toBe(false);
  await expect.poll(() => violations.get(page)!.length).toBeGreaterThan(0);
  expect(violations.get(page)!.join(' ')).toContain('script-src');

  // Framing is denied, and the API answers JSON that loads nothing.
  const login = (await page.request.get('/portal/login')).headers();
  expect(login['x-frame-options']).toBe('DENY');
  expect(login['content-security-policy']).toContain("default-src 'none'");
  const api = (await page.request.get('/portal/api/v1/session')).headers();
  expect(api['content-type']).toContain('application/json');
  expect(api['content-security-policy']).toContain("default-src 'none'");
});

test('a maintainer approves an agent proposal for an exact revision', async ({ page }) => {
  await signIn(page, env('TOKEN_MAINT'));
  await page.goto('/portal/review/acme/platform/payments');
  await expect(page.getByRole('heading', { name: 'Proposals awaiting review' })).toBeVisible();
  await page.getByRole('link', { name: 'Use idempotency keys' }).click();
  await expect(page.getByText('not team policy')).toBeVisible();
  await expect(page.getByText('exactly as shown above.')).toBeVisible();
  await page.getByLabel('Note (optional)').first().fill('matches our payments design');
  await page.getByRole('button', { name: 'Approve revision 1' }).click();
  await expect(page.getByText('Approved. This exact revision is now trusted.')).toBeVisible();
  await expect(page.getByText('Approved by').first()).toBeVisible();
});

test('phone width: no horizontal scroll, keyboard reaches the search box', async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 700 });
  await signIn(page, env('TOKEN_READER'));
  await page.goto('/portal/s/acme/platform/payments');
  await expect(page.getByRole('heading', { name: 'payments', level: 1 })).toBeVisible();
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth);
  expect(overflow).toBe(false);
  await page.keyboard.press('Tab');
  await expect(page.getByRole('link', { name: 'Skip to content' })).toBeFocused();
});

test('maintainers can filter audit events and readers cannot open the audit page', async ({ page }) => {
  await signIn(page, env('TOKEN_MAINT'));
  await page.goto('/portal/s/acme/platform/payments');
  await page.getByRole('link', { name: 'Audit log', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Audit log', exact: true })).toBeVisible();
  await page.getByLabel('Action', { exact: true }).fill('memory.create');
  await page.getByRole('button', { name: 'Filter', exact: true }).click();
  await expect(page.locator('article').first()).toContainText('memory.create');
  await page.getByLabel('Client name or OAuth ID').fill('no-such-client');
  await page.getByRole('button', { name: 'Filter', exact: true }).click();
  await expect(page.getByText('No matching audit events.')).toBeVisible();
  await signIn(page, env('TOKEN_READER'));
  await page.goto('/portal/audit/acme/platform/payments');
  await expect(page.getByText('Your role does not allow this action here.')).toBeVisible();
});

test('the graph report, explorer, impact view and exports work on a synced graph', async ({ page }) => {
  await signIn(page, env('TOKEN_READER'));
  await page.getByRole('link', { name: 'Graphs' }).first().click();
  await expect(page.getByRole('heading', { name: 'Code graphs', level: 1 })).toBeVisible();
  await page.getByRole('link', { name: 'main', exact: true }).click();

  // Report, with GRAPH_REPORT.md as a download.
  await expect(page.getByRole('heading', { name: 'Graph report', level: 1 })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Size' })).toBeVisible();
  const md = page.waitForEvent('download');
  await page.getByRole('link', { name: 'Download GRAPH_REPORT.md' }).click();
  expect((await md).suggestedFilename()).toBe('GRAPH_REPORT.md');

  // Explore: find a node and draw its neighbourhood; the table view lists it.
  await page.getByRole('navigation').getByRole('link', { name: 'Explore' }).click();
  await expect(page.getByRole('heading', { name: 'Explore graph', level: 1 })).toBeVisible();
  await page.getByLabel('Find a node').fill('helper');
  await page.getByRole('button', { name: 'Find', exact: true }).click();
  await page.getByRole('button', { name: 'Draw neighbourhood' }).first().click();
  await page.getByRole('tab', { name: 'Table' }).click();
  await expect(page.getByText('main.go::Run').first()).toBeVisible();

  // The whole graph, drawn at the server's stored layout; its table lists
  // the most connected nodes, and selecting one opens its details.
  await page.getByRole('button', { name: 'Draw whole graph' }).click();
  await expect(page.getByRole('button', { name: 'Redraw whole graph' })).toBeVisible();
  await expect(page).toHaveURL(/whole=1/);
  await page.getByRole('button', { name: 'helper', exact: true }).first().click();
  await expect(page.getByRole('complementary', { name: 'Details' }).getByRole('heading', { name: 'helper' })).toBeVisible();
  await page.getByRole('tab', { name: 'Canvas' }).click();
  await expect(page.getByRole('img', { name: /Whole graph at its stored layout: 3 nodes/ })).toBeVisible();

  // Pull request impact: the feature branch against main.
  await page.getByRole('navigation').getByRole('link', { name: 'Pull request impact' }).click();
  await expect(page.getByRole('heading', { name: 'Pull request impact', level: 1 })).toBeVisible();

  // Exports are attachments named after the repository and branch.
  await page.getByRole('navigation').getByRole('link', { name: 'Export' }).click();
  for (const [name, file] of [['GraphML', 'api-main.graphml'], ['Node-link JSON', 'api-main.json'], ['Obsidian vault', 'api-main.zip'],
    ['SVG drawing', 'api-main.svg'], ['JSON Canvas', 'api-main.canvas'], ['Markdown wiki', 'api-main-wiki.zip']]) {
    const dl = page.waitForEvent('download');
    await page.getByRole('link', { name: `Download ${name}` }).click();
    expect((await dl).suggestedFilename()).toBe(file);
  }
  const graph = await page.request.get('/portal/api/v1/graph/export?scope=acme/platform/payments&repo=api&ref=main&format=json');
  expect(graph.ok()).toBe(true);
  const body = await graph.json();
  expect(body.nodes.map((n: { id: string }) => n.id)).toContain('main.go::helper');
});

test('code search finds declarations through a typo and opens them, from the top search box', async ({ page }) => {
  await signIn(page, env('TOKEN_READER'));
  await page.goto('/portal/graph/report?scope=acme/platform/payments&repo=api&ref=main');
  // On graph pages the top box searches code in this graph.
  await expect(page.getByLabel('Search in')).toHaveValue('code');
  await page.getByRole('searchbox', { name: 'Search code' }).fill('helpr');
  await page.getByRole('searchbox', { name: 'Search code' }).press('Enter');
  await expect(page.getByRole('heading', { name: 'Code search', level: 1 })).toBeVisible();
  await expect(page).toHaveURL(/\/graph\/search\?.*q=helpr/);
  await page.getByRole('link', { name: 'helper' }).first().click();
  await expect(page.getByRole('heading', { name: 'helper', level: 1 })).toBeVisible();

  // Every repository of the scope. The seeded graph has no stored source,
  // so text search finds nothing (or says the scope stores none).
  await page.goto('/portal/graph/search?scope=acme/platform/payments&q=Run');
  await expect(page.getByLabel('Repository')).toHaveValue('');
  await expect(page.getByRole('link', { name: 'Run' }).first()).toBeVisible();
  await page.getByLabel('Text').check();
  await page.getByRole('button', { name: 'Search', exact: true }).last().click();
  await expect(page).toHaveURL(/mode=text/);
  await expect(page.locator('.search-repo').first()).toContainText(/No lines matched|source/);
});

test('only maintainers get the drop button, which waits for the repository name', async ({ page }) => {
  await signIn(page, env('TOKEN_READER'));
  await page.goto('/portal/graphs');
  await expect(page.getByRole('heading', { name: 'Code graphs', level: 1 })).toBeVisible();
  await expect(page.getByRole('button', { name: /^Drop/ })).toHaveCount(0);

  // Opened and cancelled only: the other tests share the seeded graph, and
  // integration/codegraph_drop_test.go covers the drop itself.
  await signIn(page, env('TOKEN_MAINT'));
  await page.goto('/portal/graphs');
  await page.getByRole('button', { name: 'Drop the main graph of api' }).click();
  await expect(page.getByText('Drop the main graph of api?')).toBeVisible();
  const confirm = page.getByRole('button', { name: 'Drop', exact: true });
  await expect(confirm).toBeDisabled();
  await page.getByLabel('Type api to confirm').fill('ap');
  await expect(confirm).toBeDisabled();
  await page.getByLabel('Type api to confirm').fill('api');
  await expect(confirm).toBeEnabled();
  await page.getByRole('button', { name: 'Cancel' }).click();
  await expect(page.getByText('Drop the main graph of api?')).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Drop every branch of api' })).toBeVisible();
});

test('maintainers switch fetching a repository\'s dependencies, off by default', async ({ page }) => {
  const api = page.locator('.card', { has: page.getByRole('heading', { name: 'api', exact: true }) });
  await signIn(page, env('TOKEN_READER'));
  await page.goto('/portal/graphs');
  await expect(api.getByText('Dependencies not fetched')).toBeVisible();
  await expect(page.getByRole('switch', { name: 'Fetch dependencies' })).toHaveCount(0);

  await signIn(page, env('TOKEN_MAINT'));
  await page.goto('/portal/graphs');
  const toggle = api.getByRole('switch', { name: 'Fetch dependencies' });
  await expect(toggle).not.toBeChecked();
  await toggle.check();
  await expect(page.getByText('Fetching the dependencies of api.')).toBeVisible();
  await page.reload();
  await expect(toggle).toBeChecked();
  // Back off: the other tests share the seeded repository.
  await toggle.uncheck();
  await expect(page.getByText('Stopped fetching the dependencies of api.')).toBeVisible();
  await page.reload();
  await expect(toggle).not.toBeChecked();
});
