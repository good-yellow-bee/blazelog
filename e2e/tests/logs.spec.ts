import { readFile } from 'fs/promises';
import type { Page } from '@playwright/test';
import { test, expect, api, mockLogs } from '../fixtures/auth';

// Lets the page's clock run and the requests it caused arrive.
async function pass(page: Page, ms: number) {
  await page.clock.runFor(ms);
  await new Promise((resolve) => setTimeout(resolve, 300));
}

// Holds the answers of a route until release() is called.
function gate() {
  let release = () => {};
  const opened = new Promise<void>((resolve) => (release = resolve));
  return { opened, release };
}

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

  test('shop filter lists only entries of the shop and the export uses the same filters', async ({ page, request }) => {
    const project = await api(request, 'POST', '/projects', { name: `E2E Shop ${Date.now()}` });
    try {
      const queries = await mockLogs(page, []);
      let exported = new URLSearchParams();
      await page.route('**/logs/export?*', (route) => {
        exported = new URL(route.request().url()).searchParams;
        return route.fulfill({ body: 'timestamp\n', contentType: 'text/csv' });
      });

      await page.goto('/logs');
      await page.selectOption('#logs-project-filter', project.id);
      await page.selectOption('#logs-level-filter', 'unknown');
      await page.selectOption('#logs-time-range', '1h');
      await page.click('text=Show Advanced');
      await page.selectOption('#logs-type-filter', 'magento');
      await page.selectOption('#logs-search-mode', 'phrase');
      await page.fill('#logs-source-filter', 'web-1');
      await page.fill('#logs-search-query', 'out of memory');
      const filters = {
        project_id: project.id, level: 'unknown', type: 'magento', search_mode: 'phrase', source: 'web-1', q: 'out of memory',
      };
      await expect.poll(() => Object.fromEntries(queries.at(-1) ?? [])).toMatchObject(filters);

      await page.getByRole('button', { name: 'Export' }).first().click();
      await expect(page.locator('#export-filter-summary')).toContainText(project.name);
      await page.selectOption('#logs-export-format', 'csv');
      await page.selectOption('#logs-export-limit', '500');
      const download = page.waitForEvent('download');
      await page.getByRole('dialog').getByRole('button', { name: 'Export' }).click();
      expect(await readFile(await (await download).path(), 'utf8')).toBe('timestamp\n');
      expect(Object.fromEntries(exported)).toMatchObject({ ...filters, format: 'csv', limit: '500' });
      const hours = (Date.parse(exported.get('end')!) - Date.parse(exported.get('start')!)) / 3600000;
      expect(hours).toBe(1);
    } finally {
      await api(request, 'DELETE', `/projects/${project.id}`);
    }
  });

  test('advanced filter replaces the single filters and shows its error', async ({ page }) => {
    await page.goto('/logs');
    await page.click('text=Show Advanced');
    const sent = page.waitForRequest((req) => new URL(req.url()).searchParams.get('filter') === 'level ==');
    await page.fill('#logs-advanced-filter', 'level ==');
    await sent;
    await expect(page.getByRole('alert').filter({ hasText: 'invalid filter' })).toBeVisible();

    await page.fill('#logs-advanced-filter', 'level == "error"');
    await expect(page.getByRole('alert').filter({ hasText: 'invalid filter' })).toHaveCount(0);
    await page.click('text=Reset Filters');
    await expect(page.locator('#logs-advanced-filter')).toHaveValue('');
  });

  test('collapsed advanced filter stays visible with a clear button', async ({ page }) => {
    const queries = await mockLogs(page, []);
    await page.goto('/logs');
    await page.click('text=Show Advanced');
    await page.fill('#logs-advanced-filter', 'level == "error"');
    await expect.poll(() => queries.at(-1)?.get('filter')).toBe('level == "error"');

    await page.click('text=Hide Advanced');
    await expect(page.locator('#logs-active-advanced-filter')).toBeVisible();
    await expect(page.locator('#logs-active-advanced-filter')).toContainText('level == "error"');

    await page.getByRole('button', { name: 'Clear advanced filter' }).click();
    await expect(page.locator('#logs-active-advanced-filter')).toBeHidden();
    await expect.poll(() => queries.at(-1)?.get('filter')).toBeNull();
  });

  test('changing filter dims old rows and blocks clicks while loading', async ({ page }) => {
    const { opened, release } = gate();
    await page.route('**/logs/data?*', async (route) => {
      const level = new URL(route.request().url()).searchParams.get('level') ?? 'all';
      if (level === 'error') await opened;
      const items = [{ id: level, timestamp: new Date().toISOString(), level: 'info', message: `row ${level}` }];
      await route.fulfill({ json: { items, total: 1, page: 1, per_page: 50, total_pages: 1 } });
    });

    await page.goto('/logs');
    await expect(page.locator('#logs-tbody')).toContainText('row all');

    const pendingReq = page.waitForRequest((req) => new URL(req.url()).searchParams.get('level') === 'error');
    await page.selectOption('#logs-level-filter', 'error');
    await pendingReq;

    await expect(page.locator('#logs-tbody')).toHaveClass(/opacity-50/);
    await expect(page.locator('#logs-tbody')).toHaveClass(/pointer-events-none/);
    await expect(page.locator('#logs-tbody')).toHaveAttribute('aria-busy', 'true');
    await page.locator('#logs-tbody tr').first().dispatchEvent('click');
    await expect(page.getByRole('dialog', { name: 'Log entry' })).toBeHidden();

    release();
    await expect(page.locator('#logs-tbody')).toContainText('row error');
    await expect(page.locator('#logs-tbody')).not.toHaveClass(/opacity-50/);
    await page.locator('#logs-tbody tr').first().click();
    await expect(page.getByRole('dialog', { name: 'Log entry' })).toBeVisible();
  });

  test('changing export format while pending keeps the requested file extension', async ({ page }) => {
    await mockLogs(page, []);
    const { opened, release } = gate();
    await page.route('**/logs/export?*', async (route) => {
      await opened;
      await route.fulfill({ body: '[]', contentType: 'application/json' });
    });

    await page.goto('/logs');
    await page.getByRole('button', { name: 'Export' }).first().click();
    const exportReq = page.waitForRequest('**/logs/export?*');
    const downloadPromise = page.waitForEvent('download');
    await page.getByRole('dialog').getByRole('button', { name: 'Export' }).click();
    await exportReq;

    await page.selectOption('#logs-export-format', 'csv');
    release();
    const download = await downloadPromise;
    expect(download.suggestedFilename()).toMatch(/\.json$/);
  });

  test('a failed export shows its error in the window', async ({ page }) => {
    await page.route('**/logs/export?*', (route) => route.fulfill({ status: 429, contentType: 'text/plain', body: 'export rate limit exceeded, try again later' }));
    await page.goto('/logs');
    await page.getByRole('button', { name: 'Export' }).first().click();
    await page.getByRole('dialog').getByRole('button', { name: 'Export' }).click();
    await expect(page.getByRole('alert').filter({ hasText: 'export rate limit exceeded' })).toBeVisible();
  });

  test('entry shows its stack trace, masking marks and unknown level', async ({ page }) => {
    const trace = '#0 /var/www/app/Checkout.php(42): pay([card])\n#1 {main}';
    await mockLogs(page, [{
      id: '1', timestamp: new Date().toISOString(), level: 'unknown', type: 'magento', message: 'Payment failed for [email] <b>',
      fields: { stack_trace: trace, code: 7 }, labels: { env: 'test' },
    }]);
    await page.goto('/logs');
    const row = page.locator('#logs-tbody tr');
    await expect(row).toContainText('UNKNOWN');
    await expect(row).toContainText('Payment failed for [email] <b>');
    await row.click();
    await expect(page.locator('#log-stack-trace')).toHaveText(trace, { useInnerText: true });
    await expect(page.getByText('"code": 7')).toBeVisible();
    await expect(page.getByText('"code": 7')).not.toContainText('stack_trace');
    await expect(page.getByText('env: test')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(page.locator('#log-stack-trace')).toHaveCount(0);
  });

  test('live reloads the list until it is switched off', async ({ page }) => {
    await page.clock.install();
    const queries = await mockLogs(page, []);
    await page.goto('/logs');
    await expect.poll(() => queries.length).toBe(1);
    await page.click('text=Paused');
    await expect.poll(() => queries.length).toBe(2);
    await expect.poll(async () => {
      await page.clock.runFor(5000);
      return queries.length;
    }).toBeGreaterThanOrEqual(4);
    await page.click('text=Live');
    const sent = queries.length;
    await pass(page, 15000);
    expect(queries.length).toBe(sent);
  });

  test('a late context answer does not reopen a closed entry', async ({ page }) => {
    await mockLogs(page, [{ id: '1', timestamp: new Date().toISOString(), level: 'info', message: 'closed again' }]);
    const { opened, release } = gate();
    await page.route('**/logs/1/context?*', async (route) => {
      await opened;
      await route.fulfill({ json: { data: { target: { id: '1', message: 'closed again' }, before: [], after: [] } } });
    });
    await page.goto('/logs');
    await page.locator('#logs-tbody tr').click();
    await page.click('text=View Context');
    await page.keyboard.press('Escape');
    const answered = page.waitForResponse('**/logs/1/context?*');
    release();
    await (await answered).finished();
    await page.waitForTimeout(300);
    await expect(page.getByRole('dialog', { name: 'Log entry' })).toBeHidden();
  });

  test('earlier entries of a closed context stay out of the next one', async ({ page }) => {
    const entry = (id: string) => ({ id, timestamp: new Date().toISOString(), level: 'info', message: `entry ${id}` });
    await mockLogs(page, [entry('a'), entry('b')]);
    const { opened, release } = gate();
    await page.route('**/logs/*/context?*', async (route) => {
      const url = new URL(route.request().url());
      const id = url.pathname.split('/')[2];
      const more = url.searchParams.get('after') === '0';
      if (more) await opened;
      const before = [entry(`${id}-${more ? 'earlier' : 'before'}`)];
      await route.fulfill({ json: { data: { target: entry(id), before, after: [], has_more_before: true } } });
    });
    const openContext = async (id: string) => {
      await page.locator('#logs-tbody tr', { hasText: `entry ${id}` }).click();
      await page.click('text=View Context');
      await expect(page.locator('#context-before-logs')).toContainText(`entry ${id}-before`);
    };

    await page.goto('/logs');
    await openContext('a');
    await page.click('text=Load 10 earlier');
    await page.keyboard.press('Escape');
    await openContext('b');
    const answered = page.waitForResponse('**/logs/a/context?*');
    release();
    await (await answered).finished();
    await page.waitForTimeout(300);
    await expect(page.locator('#context-before-logs')).not.toContainText('entry a');
    await page.click('text=Load 10 earlier');
    await expect(page.locator('#context-before-logs')).toContainText('entry b-earlier');
  });

  test('a late answer of an older filter is ignored', async ({ page }) => {
    const { opened, release } = gate();
    await page.route('**/logs/data?*', async (route) => {
      const level = new URL(route.request().url()).searchParams.get('level') ?? 'all';
      if (level === 'all') await opened;
      const items = [{ id: level, timestamp: new Date().toISOString(), level: 'info', message: `list of ${level}` }];
      await route.fulfill({ json: { items, total: 1, page: 1, per_page: 50, total_pages: 1 } });
    });
    const first = page.waitForRequest('**/logs/data?*');
    await page.goto('/logs');
    await first;
    await page.selectOption('#logs-level-filter', 'error');
    await expect(page.locator('#logs-tbody')).toContainText('list of error');
    const answered = page.waitForResponse('**/logs/data?*');
    release();
    await (await answered).finished();
    await page.waitForTimeout(300);
    await expect(page.locator('#logs-tbody')).toContainText('list of error');
  });

  test('a storage error is shown instead of an empty list', async ({ page }) => {
    const message = 'Log storage cannot be reached. Try again later.';
    await page.route('**/logs/data?*', (route) => route.fulfill({ status: 503, json: { error: { message } } }));
    await page.goto('/logs');
    await expect(page.locator('#logs-tbody')).toContainText(message);
  });

  test('an ended session is told', async ({ page }) => {
    await mockLogs(page, []);
    await page.goto('/logs');
    await expect(page.locator('#logs-tbody')).toContainText('No logs found');
    await page.unroute('**/logs/data?*');
    await page.context().clearCookies();
    await page.selectOption('#logs-level-filter', 'error');
    await expect(page.locator('#logs-tbody')).toContainText('Your session has ended. Sign in again.');
  });

  test('paging asks for the next page and a filter returns to the first', async ({ page }) => {
    const pages: (string | null)[] = [];
    await page.route('**/logs/data?*', (route) => {
      const asked = new URL(route.request().url()).searchParams.get('page');
      pages.push(asked);
      const items = [{ id: asked, timestamp: new Date().toISOString(), level: 'info', message: `page ${asked}` }];
      return route.fulfill({ json: { items, total: 100, page: Number(asked), per_page: 50, total_pages: 2 } });
    });
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto('/logs');
    await expect(page.locator('#logs-tbody')).toContainText('page 1');
    await page.getByRole('button', { name: 'Next' }).click();
    await expect(page.locator('#logs-tbody')).toContainText('page 2');
    await page.selectOption('#logs-level-filter', 'error');
    await expect(page.locator('#logs-tbody')).toContainText('page 1');
    expect(pages).toEqual(['1', '2', '1']);
  });

  test('paging reuses the time window while filter changes and export advance it', async ({ page }) => {
    await page.clock.install({ time: new Date('2026-12-26T12:00:00.000Z') });
    const seen: { page: string | null; start: string | null; end: string | null }[] = [];
    await page.route('**/logs/data?*', (route) => {
      const params = new URL(route.request().url()).searchParams;
      seen.push({ page: params.get('page'), start: params.get('start'), end: params.get('end') });
      const p = Number(params.get('page') || '1');
      const items = [{ id: `p${p}`, timestamp: '2026-12-26T11:55:00.000Z', level: 'info', message: `row ${p}` }];
      return route.fulfill({ json: { items, total: 100, page: p, per_page: 50, total_pages: 2 } });
    });
    let exportEnd: string | null = null;
    await page.route('**/logs/export?*', (route) => {
      exportEnd = new URL(route.request().url()).searchParams.get('end');
      return route.fulfill({ body: '[]', contentType: 'application/json' });
    });

    await page.goto('/logs');
    await expect(page.locator('#logs-tbody')).toContainText('row 1');
    expect(seen).toHaveLength(1);

    await page.clock.runFor(60_000);
    await page.locator('#logs-pagination nav button').last().click();
    await expect(page.locator('#logs-tbody')).toContainText('row 2');
    expect(seen).toHaveLength(2);
    expect(seen[1].start).toBe(seen[0].start);
    expect(seen[1].end).toBe(seen[0].end);

    // Export still fetches up to the current time.
    await page.getByRole('button', { name: 'Export' }).first().click();
    const download = page.waitForEvent('download');
    await page.getByRole('dialog').getByRole('button', { name: 'Export' }).click();
    await download;
    expect(exportEnd).not.toBe(seen[0].end);
    expect(Date.parse(exportEnd!)).toBeGreaterThan(Date.parse(seen[0].end!));

    // Applying a filter starts a new time window.
    await page.clock.runFor(60_000);
    await page.selectOption('#logs-level-filter', 'error');
    await expect.poll(() => seen.length).toBe(3);
    expect(Date.parse(seen[2].end!)).toBeGreaterThan(Date.parse(seen[0].end!));
  });

  test('paging returns to a valid page when total results shrink', async ({ page }) => {
    const pages: (string | null)[] = [];
    let call = 0;
    await page.route('**/logs/data?*', (route) => {
      call++;
      const asked = new URL(route.request().url()).searchParams.get('page');
      pages.push(asked);
      if (call === 1) {
        const items = [{ id: '1', timestamp: new Date().toISOString(), level: 'info', message: 'page 1 initial' }];
        return route.fulfill({ json: { items, total: 51, page: 1, per_page: 50, total_pages: 2 } });
      }
      if (call === 2) {
        return route.fulfill({ json: { items: [], total: 49, page: 2, per_page: 50, total_pages: 1 } });
      }
      const items = [{ id: '1', timestamp: new Date().toISOString(), level: 'info', message: 'page 1 shrunk' }];
      return route.fulfill({ json: { items, total: 49, page: 1, per_page: 50, total_pages: 1 } });
    });

    await page.goto('/logs');
    await expect(page.locator('#logs-tbody')).toContainText('page 1 initial');
    await page.locator('#logs-pagination nav button').last().click();
    await expect(page.locator('#logs-tbody')).toContainText('page 1 shrunk');
    await expect(page.locator('#logs-pagination')).toContainText('Showing 1 to 49 of 49');
    expect(pages).toEqual(['1', '2', '1']);
  });

  test.describe('live', () => {
    const entries = Array.from({ length: 50 }, (_, i) => ({
      id: `${i}`, timestamp: new Date().toISOString(), level: 'info', message: `entry ${i}`,
    }));
    const rows = '#logs-tbody tr';

    // Opens the page with live switched on and returns the queries sent so far.
    const goLive = async (page: Page) => {
      await page.clock.install();
      const queries = await mockLogs(page, entries);
      await page.goto('/logs');
      await expect(page.locator(rows)).toHaveCount(50);
      // Live replaces the rows, so wait for that before going on.
      const oldRow = await page.locator(rows).first().elementHandle();
      await page.getByRole('button', { name: 'Paused' }).click();
      await expect.poll(() => oldRow!.evaluate((row) => row.isConnected)).toBe(false);
      expect(queries.length).toBe(2);
      return queries;
    };

    test('waits while the tab is hidden', async ({ page }) => {
      const queries = await goLive(page);
      const setHidden = (hidden: boolean) =>
        page.evaluate((value) => Object.defineProperty(document, 'hidden', { value, configurable: true }), hidden);
      await setHidden(true);
      await pass(page, 15000);
      expect(queries.length).toBe(2);
      await setHidden(false);
      await page.clock.runFor(5000);
      await expect.poll(() => queries.length).toBe(3);
    });

    test('ignores an answer that arrives after it was switched off', async ({ page }) => {
      await goLive(page);
      const { opened, release } = gate();
      await page.route('**/logs/data?*', async (route) => {
        await opened;
        await route.fulfill({ json: { items: [], total: 0, page: 1, per_page: 50, total_pages: 0 } });
      });
      const sent = page.waitForRequest('**/logs/data?*');
      await page.clock.runFor(5000);
      await sent;
      await page.getByRole('button', { name: 'Live', exact: true }).click();
      const answered = page.waitForResponse('**/logs/data?*');
      release();
      await (await answered).finished();
      await pass(page, 0);
      await expect(page.locator(rows)).toHaveCount(50);
    });

    test('keeps the list when the first reload fails', async ({ page }) => {
      await mockLogs(page, entries);
      await page.goto('/logs');
      await expect(page.locator(rows)).toHaveCount(50);
      await page.route('**/logs/data?*', (route) => route.fulfill({ status: 500, body: '' }));
      await page.getByRole('button', { name: 'Paused' }).click();
      await expect(page.getByRole('alert').filter({ hasText: 'Live has stopped.' })).toBeVisible();
      await expect(page.locator(rows)).toHaveCount(50);
    });

    test('switched on from a later page, a failure does not leave its rows under page 1', async ({ page }) => {
      let failing = false;
      await page.route('**/logs/data?*', (route) =>
        failing
          ? route.fulfill({ status: 504, contentType: 'text/html', body: '<html>gateway</html>' })
          : route.fulfill({ json: { items: entries, total: 100, page: 1, per_page: 50, total_pages: 2 } })
      );
      await page.goto('/logs');
      await expect(page.locator(rows)).toHaveCount(50);
      await page.locator('#logs-pagination nav button').last().click();
      await expect(page.locator('#logs-pagination')).toContainText('Showing 51 to 100');
      failing = true;
      await page.getByRole('button', { name: 'Paused' }).click();
      await expect(page.locator(rows)).toHaveCount(1);
      await expect(page.locator(rows)).toHaveText('The server could not complete the request. Please try again.');
    });

    test('stops after an error and keeps the list', async ({ page }) => {
      await goLive(page);
      let failed = 0;
      await page.route('**/logs/data?*', (route) => {
        failed++;
        return route.fulfill({ status: 503, body: '' });
      });
      await page.clock.runFor(5000);
      await expect(page.getByRole('alert').filter({ hasText: 'Live has stopped.' })).toBeVisible();
      await expect(page.getByRole('button', { name: 'Paused' })).toBeVisible();
      await expect(page.locator(rows)).toHaveCount(50);
      await pass(page, 15000);
      expect(failed).toBe(1);
    });

    test('waits while the reader is further down the list', async ({ page }) => {
      const queries = await goLive(page);
      await page.locator(rows).nth(40).scrollIntoViewIfNeeded();
      const position = await page.evaluate(() => scrollY);
      expect(position).toBeGreaterThan(500);
      await pass(page, 15000);
      expect(queries.length).toBe(2);
      expect(await page.evaluate(() => scrollY)).toBe(position);
      await expect(page.getByRole('button', { name: 'Live, on hold' })).toBeAttached();
      await page.evaluate(() => scrollTo(0, 0));
      await page.clock.runFor(5000);
      await expect.poll(() => queries.length).toBe(3);
      await expect(page.getByRole('button', { name: 'Live', exact: true })).toBeVisible();
    });

    test('leaves an opened entry alone', async ({ page }) => {
      const queries = await goLive(page);
      await page.locator(rows).nth(3).click();
      await pass(page, 15000);
      expect(queries.length).toBe(2);
      await expect(page.locator('#log-message-display')).toHaveText('entry 3');
      await page.keyboard.press('Escape');
      await page.clock.runFor(5000);
      await expect.poll(() => queries.length).toBe(3);
    });
  });
});

test('an account without a project is told so', async ({ page, loginAsViewer }) => {
  await page.route('**/logs/projects', (route) => route.fulfill({ json: [] }));
  // Without ClickHouse the server answers that it has no log storage.
  await page.route('**/dashboard/stats?*', (route) => route.fulfill({ json: { total_logs: 0 } }));
  await page.route('**/logs/data?*', (route) => route.fulfill({ json: { items: [], total: 0 } }));
  await loginAsViewer();
  await expect(page.getByText('Your account has no project yet.')).toBeVisible();
  await page.goto('/logs');
  await expect(page.locator('#logs-tbody')).toContainText('Your account has no project yet.');
  await page.route('**/logs/data?*', (route) => route.fulfill({ status: 403, body: 'no access to project' }));
  const refused = page.waitForResponse('**/logs/data?*');
  await page.reload();
  await refused;
  await expect(page.locator('#logs-tbody')).toContainText('Your account has no project yet.');
});
