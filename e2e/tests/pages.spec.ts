import { test, expect, api, mockLogs } from '../fixtures/auth';

// Pages with the buttons that open their windows
const PAGES: Record<string, string[]> = {
  '/dashboard': [],
  '/logs': ['Show Advanced', 'Export'],
  '/settings/projects': ['Create Project', 'Edit', 'Manage', 'Delete'],
  '/settings/users': ['Create User', 'Edit', 'Password', 'Delete'],
};

test('no page causes a browser error', async ({ page, request, loginAsAdmin }) => {
  const errors: string[] = [];
  page.on('pageerror', (e) => errors.push(`${page.url()}: ${e.message}`));
  page.on('console', (m) => {
    if (m.type() === 'error' || m.type() === 'warning') errors.push(`${page.url()}: ${m.text()}`);
  });
  const project = await api(request, 'POST', '/projects', { name: `E2E Pages ${Date.now()}` });

  const useFields = async () => {
    for (const select of await page.locator('main select:visible').all()) {
      if ((await select.locator('option').count()) > 1) await select.selectOption({ index: 1 });
    }
    for (const input of await page.locator('main input:visible:enabled, main textarea:visible').all()) {
      await input.fill('e');
    }
  };

  try {
    await loginAsAdmin();
    await mockLogs(page, [{ id: '1', timestamp: new Date().toISOString(), level: 'error', message: 'm', http_status: 500 }]);
    for (const [path, buttons] of Object.entries(PAGES)) {
      await page.goto(path);
      await useFields();
      for (const button of buttons) {
        await page.goto(path);
        await page.locator('main').getByRole('button', { name: button, exact: true }).first().click();
        await useFields();
      }
    }
    await page.goto('/logs');
    await page.locator('#logs-tbody tr').click();
    await expect(page.getByText('HTTP Request')).toBeVisible();

    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto('/dashboard');
    await page.locator('button.md\\:hidden').click();
    await expect(page.locator('aside')).toBeInViewport({ ratio: 1 });
    await page.locator('div.bg-black\\/50').click({ position: { x: 380, y: 400 } });
    await expect(page.locator('aside')).not.toBeInViewport();
    expect(errors).toEqual([]);
  } finally {
    await api(request, 'DELETE', `/projects/${project.id}`);
  }
});

test.describe('theme', () => {
  for (const system of ['light', 'dark'] as const) {
    test(`the switch wins over a ${system} system`, async ({ page, loginAsAdmin }) => {
      await page.emulateMedia({ colorScheme: system });
      await loginAsAdmin();
      const background = () => page.locator('aside').evaluate((el) => getComputedStyle(el).backgroundColor);
      const before = await background();
      await page.click('button[title="Toggle theme"]');
      await expect.poll(background).not.toBe(before);
      const after = await background();
      await page.emulateMedia({ colorScheme: system === 'light' ? 'dark' : 'light' });
      expect(await background()).toBe(after);
      await page.reload();
      expect(await background()).toBe(after);
    });
  }
});
