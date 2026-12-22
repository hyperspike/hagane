import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: './tests',
  workers: 1,
  fullyParallel: false,
  reporter: [['list']],
  use: { baseURL: process.env.PORTAL_URL, trace: 'off', screenshot: 'off' },
  // PLAYWRIGHT_CHANNEL=chromium runs the full Chromium build headless, for
  // machines that have it but not the separate headless shell.
  projects: [{ name: 'chromium', use: { browserName: 'chromium', channel: process.env.PLAYWRIGHT_CHANNEL || undefined } }],
});
