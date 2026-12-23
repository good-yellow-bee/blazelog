import { test, expect } from '../fixtures/auth';

test.describe('RBAC - Role-Based Access Control', () => {
  test.describe('Viewer Role', () => {
    test.beforeEach(async ({ loginAs }) => {
      await loginAs('viewer');
    });

    test('can access dashboard', async ({ page }) => {
      await expect(page).toHaveURL('/dashboard');
    });

    test('can access logs', async ({ page }) => {
      await page.goto('/logs');
      await expect(page.locator('h1')).toContainText('Log Viewer');
    });

    test('cannot access projects settings', async ({ page }) => {
      const response = await page.goto('/settings/projects');
      // Should be forbidden or redirected
      expect(response?.status()).toBe(403);
      await expect(page.locator('h1')).toContainText('No access');
      await expect(page.getByText('Your account is not allowed to open this page.')).toBeVisible();
    });

    test('cannot access users settings', async ({ page }) => {
      const response = await page.goto('/settings/users');
      expect(response?.status()).toBe(403);
    });

    test('sidebar has no settings', async ({ page }) => {
      await page.goto('/dashboard');
      await expect(page.locator('aside')).toContainText('Logs');
      await expect(page.locator('aside')).not.toContainText('Settings');
    });
  });

  test.describe('Operator Role', () => {
    test.beforeEach(async ({ loginAs }) => {
      await loginAs('operator');
    });

    test('cannot access projects settings', async ({ page }) => {
      const response = await page.goto('/settings/projects');
      expect(response?.status()).toBe(403);
    });

    test('cannot access users settings', async ({ page }) => {
      const response = await page.goto('/settings/users');
      expect(response?.status()).toBe(403);
    });
  });

  test.describe('Admin Role', () => {
    test.beforeEach(async ({ loginAs }) => {
      await loginAs('admin');
    });

    test('can access all settings pages', async ({ page }) => {
      await page.goto('/settings/projects');
      await expect(page.locator('h1')).toContainText('Projects');

      await page.goto('/settings/users');
      await expect(page.locator('h1')).toContainText('Users');
    });

    test('sidebar shows all admin links', async ({ page }) => {
      await page.goto('/dashboard');
      await page.click('text=Settings');

      await expect(page.locator('a[href="/settings/projects"]')).toBeVisible();
      await expect(page.locator('a[href="/settings/users"]')).toBeVisible();
    });
  });
});
