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
    // Without ClickHouse the server answers that it has no log storage.
    await page.route('**/dashboard/stats?*', (route) => route.fulfill({ json: { total_logs: 0 } }));
    await loginAsAdmin();
    await mockLogs(page, [{ id: '1', timestamp: new Date().toISOString(), level: 'error', message: 'm', http_status: 500 }]);
    for (const [path, buttons] of Object.entries(PAGES)) {
      await page.goto(path);
      await useFields();
      for (const button of buttons) {
        await page.goto(path);
        // The other projects belong to tests that may delete them meanwhile.
        const ownRow = path === '/settings/projects' && button !== 'Create Project';
        const area = ownRow ? page.locator('#projects-tbody tr', { hasText: project.name }) : page.locator('main');
        await area.getByRole('button', { name: button, exact: true }).first().click();
        await useFields();
      }
    }
    await page.goto('/logs');
    await page.locator('#logs-tbody tr').click();
    await expect(page.getByText('HTTP Request')).toBeVisible();

    await page.setViewportSize({ width: 390, height: 844 });
    for (const path of Object.keys(PAGES)) {
      await page.goto(path);
      await page.waitForLoadState('networkidle');
      expect(await page.evaluate(() => document.documentElement.scrollWidth), `width of ${path}`).toBe(390);
    }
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

test('the charts survive a change of the window size', async ({ page, loginAsAdmin }) => {
  const errors: string[] = [];
  page.on('pageerror', (e) => errors.push(e.message));
  await page.route('**/dashboard/stats?*', (route) =>
    route.fulfill({
      json: {
        total_logs: 5, error_count: 1, volume: [{ timestamp: '10:00', total_count: 5, error_count: 1 }],
        top_sources: [{ source: 'web-1', count: 5 }], http_stats: { total_2xx: 5 },
      },
    })
  );
  await loginAsAdmin();
  await expect(page.locator('#stats-container')).toContainText('5');
  const canvas = page.locator('#volume-chart canvas').first();
  const width = async () => (await canvas.boundingBox())!.width;
  const before = await width();
  await page.setViewportSize({ width: 800, height: 700 });
  await expect.poll(width).not.toBe(before);
  expect(errors).toEqual([]);
});

test('a failed dashboard request shows its error', async ({ page, loginAsAdmin }) => {
  await page.route('**/dashboard/stats?*', (route) => route.fulfill({ status: 500, body: 'internal server error' }));
  await loginAsAdmin();
  await expect(page.getByRole('alert').filter({ hasText: 'The server could not complete the request.' })).toBeVisible();
});

test('daily volume chart shows dates, empty days, timezone, and Errors + fatal label', async ({ browser, loginAsAdmin }) => {
  const context = await browser.newContext({ timezoneId: 'Europe/Warsaw' });
  const page = await context.newPage();
  try {
    // Log in on the Warsaw-timezone context.
    await page.goto('/login');
    await page.fill('input[name="username"]', 'admin');
    await page.fill('input[name="password"]', process.env.E2E_ADMIN_PASSWORD!);
    await page.route('**/dashboard/stats?*', (route) => {
      const range = new URL(route.request().url()).searchParams.get('range');
      if (range === '7d') {
        return route.fulfill({
          json: {
            time_range: '7d',
            interval: 'day',
            total_logs: 17,
            error_count: 1,
            warning_count: 2,
            fatal_count: 2,
            volume: [
              { timestamp: '2026-03-28T00:00:00Z', total_count: 12, error_count: 2 },
              { timestamp: '2026-03-29T00:00:00Z', total_count: 0, error_count: 0 },
              { timestamp: '2026-03-30T00:00:00Z', total_count: 5, error_count: 1 },
            ],
          },
        });
      }
      return route.fulfill({
        json: {
          time_range: '24h',
          interval: 'hour',
          total_logs: 5,
          error_count: 1,
          volume: [{ timestamp: '2026-03-28T10:00:00Z', total_count: 5, error_count: 1 }],
        },
      });
    });
    await page.click('button[type="submit"]');
    await expect(page).toHaveURL(/\/dashboard/);

    await expect(page.locator('#volume-timezone')).toHaveText('Europe/Warsaw');
    await page.selectOption('#dashboard-time-range', '7d');
    await expect(page.locator('#volume-timezone')).toHaveText('UTC');

    const chart = await page.evaluate(() => {
      const inst = (window as any).echarts.getInstanceByDom(document.getElementById('volume-chart'));
      const opt = inst.getOption();
      return {
        labels: opt.xAxis[0].data,
        legend: opt.legend[0].data,
        series: opt.series.map((s: any) => s.name),
      };
    });
    expect(chart.labels).toEqual(['Mar 28', 'Mar 29', 'Mar 30']);
    expect(chart.legend).toEqual(['Total', 'Errors + fatal']);
    expect(chart.series).toEqual(['Total', 'Errors + fatal']);
  } finally {
    await context.close();
  }
});

test('dashboard marks stale figures on failed range change and ignores out-of-order responses', async ({ page, loginAsAdmin }) => {
  let releaseFirst = () => {};
  const firstGate = new Promise<void>((resolve) => (releaseFirst = resolve));
  let calls24h = 0;

  await page.route('**/dashboard/stats?*', async (route) => {
    const range = new URL(route.request().url()).searchParams.get('range');
    if (range === '7d') {
      return route.fulfill({ status: 503, json: { error: { message: 'Storage unavailable' } } });
    }
    calls24h++;
    if (calls24h === 1) {
      return route.fulfill({ json: { time_range: '24h', interval: 'hour', total_logs: 42, error_count: 3, warning_count: 1 } });
    }
    if (calls24h === 2) {
      await firstGate;
      return route.fulfill({ json: { time_range: '24h', interval: 'hour', total_logs: 100, error_count: 10, warning_count: 0 } });
    }
    return route.fulfill({ json: { time_range: '24h', interval: 'hour', total_logs: 200, error_count: 20, warning_count: 0 } });
  });

  await loginAsAdmin();
  await expect(page.locator('#stats-container')).toContainText('42');
  await page.selectOption('#dashboard-refresh-interval', '0');

  // Failing range switch keeps old figures but marks them stale.
  await page.selectOption('#dashboard-time-range', '7d');
  await expect(page.getByRole('alert')).toContainText('Storage unavailable');
  await expect(page.locator('#dashboard-stale-notice')).toContainText('Showing previous data for 24 hours.');
  await expect(page.locator('#dashboard-data')).toHaveClass(/opacity-60/);

  // Two overlapping requests for 24h: newer (200) finishes first, older (100) must not overwrite it.
  await page.selectOption('#dashboard-time-range', '24h');
  await expect.poll(() => calls24h).toBe(2);
  await page.locator('#dashboard-time-range').dispatchEvent('change');
  await expect(page.locator('#stats-container')).toContainText('200');
  await expect(page.locator('#dashboard-stale-notice')).toBeHidden();

  const staleResponse = page.waitForResponse('**/dashboard/stats?range=24h');
  releaseFirst();
  await (await staleResponse).finished();
  await page.waitForTimeout(200);
  await expect(page.locator('#stats-container')).toContainText('200');
});

test.describe('theme', () => {
  test('the login page follows the switch and texts stay readable', async ({ page, loginAsAdmin }) => {
    await page.addInitScript(() => localStorage.setItem('theme', 'dark'));
    await page.goto('/login');
    await expect(page.locator('html')).toHaveClass(/dark/);
    await loginAsAdmin();
    await mockLogs(page, [{ id: '1', timestamp: new Date().toISOString(), level: 'info', message: 'readable' }]);
    await page.goto('/logs');
    const brightness = (color: string) => Math.min(...color.match(/[\d.]+/g)!.slice(0, 3).map(Number));
    for (const text of [page.locator('h1'), page.getByRole('cell', { name: 'readable' })]) {
      expect(brightness(await text.evaluate((el) => getComputedStyle(el).color))).toBeGreaterThan(200);
    }
  });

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
