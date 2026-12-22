import { test, expect } from '../fixtures/auth';

test.describe('Log Viewer', () => {
  test.beforeEach(async ({ loginAs }) => {
    await loginAs('admin');
  });

  test('shows log viewer and filter controls', async ({ page }) => {
    await page.goto('/logs');
    await expect(page.locator('h1')).toContainText('Log Viewer');
    await expect(page.locator('#logs-search-query')).toBeVisible();
    await expect(page.locator('#logs-time-range')).toBeVisible();
    await expect(page.locator('#logs-level-filter')).toBeVisible();
    await expect(page.locator('#logs-project-filter')).toBeVisible();
  });

  test('search filter sends q parameter to /logs/data', async ({ page }) => {
    await page.goto('/logs');
    await expect(page.locator('#logs-search-query')).toBeVisible();

    test.fail(true, 'Log search filter does not bind under Alpine CSP build');
    const reqPromise = page.waitForRequest(
      (req) => req.url().includes('/logs/data') && new URL(req.url()).searchParams.get('q') === 'timeout',
      { timeout: 3000 }
    );
    await page.fill('#logs-search-query', 'timeout');
    await reqPromise;
  });

  test('level filter sends level parameter to /logs/data', async ({ page }) => {
    await page.goto('/logs');
    await expect(page.locator('#logs-level-filter')).toBeVisible();

    test.fail(true, 'Log level filter does not bind under Alpine CSP build');
    const reqPromise = page.waitForRequest(
      (req) => req.url().includes('/logs/data') && new URL(req.url()).searchParams.get('level') === 'error',
      { timeout: 3000 }
    );
    await page.selectOption('#logs-level-filter', 'error');
    await reqPromise;
  });

  test('time range filter sends updated range to /logs/data', async ({ page }) => {
    await page.goto('/logs');
    await expect(page.locator('#logs-time-range')).toBeVisible();

    test.fail(true, 'Log time range filter does not bind under Alpine CSP build');
    const reqPromise = page.waitForRequest(
      (req) => {
        if (!req.url().includes('/logs/data')) return false;
        const params = new URL(req.url()).searchParams;
        const start = params.get('start');
        const end = params.get('end');
        if (!start || !end) return false;
        const diffMinutes = (Date.parse(end) - Date.parse(start)) / 60000;
        return diffMinutes > 0 && diffMinutes <= 20;
      },
      { timeout: 3000 }
    );
    await page.selectOption('#logs-time-range', '15m');
    await reqPromise;
  });

  test('project filter sends project_id parameter to /logs/data', async ({ page, request }) => {
    const token = process.env.E2E_ADMIN_TOKEN;
    expect(token).toBeTruthy();

    const createRes = await request.post('/api/v1/projects', {
      headers: { Authorization: `Bearer ${token}` },
      data: { name: `E2E Filter Project ${Date.now()}`, description: 'Temporary project for filter test' },
    });
    expect(createRes.ok()).toBeTruthy();
    const projectId = (await createRes.json()).data.id as string;

    try {
      await page.goto('/logs');
      await expect(page.locator(`#logs-project-filter option[value="${projectId}"]`)).toBeAttached();

      test.fail(true, 'Log project filter does not bind under Alpine CSP build');
      const reqPromise = page.waitForRequest(
        (req) => req.url().includes('/logs/data') && new URL(req.url()).searchParams.get('project_id') === projectId,
        { timeout: 3000 }
      );
      await page.selectOption('#logs-project-filter', projectId);
      await reqPromise;
    } finally {
      await request.delete(`/api/v1/projects/${projectId}`, {
        headers: { Authorization: `Bearer ${token}` },
      });
    }
  });
});
