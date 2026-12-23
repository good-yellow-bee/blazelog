import { test, expect } from '../fixtures/auth';

test.describe('Functions that are not available', () => {
  for (const [path, name] of [['/settings/alerts', 'Alerts'], ['/settings/connections', 'SSH connections']]) {
    test(`${path} says so`, async ({ page, loginAsAdmin }) => {
      await loginAsAdmin();
      const response = await page.goto(path);
      expect(response?.status()).toBe(404);
      await expect(page.getByText(`${name} are not available in this version.`)).toBeVisible();
      await expect(page.locator('aside')).toBeVisible();
      await expect(page.locator(`a[href="${path}"]`)).toHaveCount(0);
    });
  }

  test('dashboard has no alert tile', async ({ page, loginAsAdmin }) => {
    await loginAsAdmin();
    await expect(page.locator('#stats-container')).toContainText('Total Logs');
    await expect(page.locator('#stats-container')).not.toContainText('Alerts');
  });

  test('API answers NOT_AVAILABLE', async ({ request }) => {
    for (const path of ['alerts', 'connections']) {
      const res = await request.get(`/api/v1/${path}`, {
        headers: { Authorization: `Bearer ${process.env.E2E_ADMIN_TOKEN}` },
      });
      expect(res.status()).toBe(501);
      expect((await res.json()).error.code).toBe('NOT_AVAILABLE');
    }
  });
});
