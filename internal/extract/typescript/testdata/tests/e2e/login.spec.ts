import { test, expect } from "@playwright/test";

test.describe("login", () => {
  test.beforeEach(async ({ page }) => {
    await page.goto("/");
  });
  test("signs in", async ({ page }) => {
    await expect(page).toHaveTitle(/Shop/);
  });
});
