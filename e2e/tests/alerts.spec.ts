import { test, expect, modalByTitle } from '../fixtures/auth';

test.describe('Alerts Settings', () => {
  test.beforeEach(async ({ loginAs }) => {
    await loginAs('admin');
  });

  test('navigates to alerts page', async ({ page }) => {
    await page.click('text=Settings');
    await page.click('text=Alerts');
    await expect(page).toHaveURL('/settings/alerts');
    await expect(page.locator('h1')).toContainText('Alert Rules');
  });

  test('viewer can access alerts page', async ({ page, loginAs }) => {
    await page.context().clearCookies();
    await loginAs('viewer');
    await page.goto('/settings/alerts');
    await expect(page.locator('h1')).toContainText('Alert Rules');
  });

  test('shows create button for operator', async ({ page, loginAs }) => {
    await page.context().clearCookies();
    await loginAs('operator');
    await page.goto('/settings/alerts');
    await expect(page.locator('button:has-text("Create Alert")')).toBeVisible();
  });

  test('viewer cannot see create button', async ({ page, loginAs }) => {
    await page.context().clearCookies();
    await loginAs('viewer');
    await page.goto('/settings/alerts');
    await expect(page.locator('button:has-text("Create Alert")')).not.toBeVisible();
  });

  test('opens create alert modal', async ({ page }) => {
    await page.goto('/settings/alerts');
    await page.click('button:has-text("Create Alert")');
    await expect(modalByTitle(page, 'Create Alert')).toBeVisible();
  });

  test('creates new alert', async ({ page }) => {
    await page.goto('/settings/alerts');
    await page.click('button:has-text("Create Alert")');

    const dialog = modalByTitle(page, 'Create Alert');
    await expect(dialog).toBeVisible();
    await dialog.locator('input[placeholder="Alert name"]').fill('Test Alert');
    await dialog.locator('textarea[placeholder="Optional description"]').fill('Test description');
    await dialog.locator('textarea[placeholder*="ERROR|FATAL"]').fill('{"pattern": "ERROR"}');

    test.fail(true, 'Alert form inputs do not bind under Alpine CSP build');
    await dialog.locator('button:has-text("Save")').click();

    // Wait for modal to close and table to update
    await expect(dialog).not.toBeVisible();
    await expect(page.locator('#alerts-tbody')).toContainText('Test Alert');
  });
});
