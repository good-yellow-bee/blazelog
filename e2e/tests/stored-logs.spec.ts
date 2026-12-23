import { randomUUID } from 'crypto';
import { readFile } from 'fs/promises';
import { test, expect, api, modalByTitle } from '../fixtures/auth';

const clickhouse = process.env.E2E_CLICKHOUSE_HTTP;

test.skip(!clickhouse, 'needs ClickHouse, see scripts/run-e2e.sh');

test('filters, export and the delete window agree on stored entries', async ({ page, request, loginAsAdmin }) => {
  const name = `E2E Stored ${Date.now()}`;
  const word = `order${Date.now()}`;
  const shop = await api(request, 'POST', '/projects', { name });
  const other = await api(request, 'POST', '/projects', { name: `${name} other` });
  const entry = (project_id: string, level: string, message: string, fields = {}) => ({
    id: randomUUID(), project_id, level, message, source: 'web-1', type: 'magento', raw: message, fields: JSON.stringify(fields),
    timestamp: new Date(Date.now() - 60000).toISOString().replace('T', ' ').replace('Z', ''),
  });
  const trace = '#0 Checkout.php(42): pay([card])\n#1 {main}';
  const entries = [
    entry(shop.id, 'error', `Payment failed for [email] ${word}`, { stack_trace: trace }),
    entry(shop.id, 'info', `Payment received ${word}`),
    entry(shop.id, 'unknown', 'line without a level'),
    entry(other.id, 'error', `Payment failed in the other shop ${word}`),
  ];
  const insert = 'INSERT INTO blazelog_e2e.logs FORMAT JSONEachRow';
  const stored = await request.post(`${clickhouse}/?query=${encodeURIComponent(insert)}`, {
    data: entries.map((e) => JSON.stringify(e)).join('\n'),
  });
  expect(stored.ok(), await stored.text()).toBeTruthy();

  try {
    // Over plain http a browser has no navigator.clipboard; this one counts 127.0.0.1 as secure.
    await page.addInitScript(() => Object.defineProperty(navigator, 'clipboard', { value: undefined }));
    await loginAsAdmin();
    await page.goto('/logs');
    const rows = page.locator('#logs-tbody tr');
    await page.locator('#logs-project-filter').selectOption({ label: name });
    await expect(rows).toHaveCount(3);
    await page.selectOption('#logs-level-filter', 'unknown');
    await expect(rows).toHaveCount(1);
    await expect(rows).toContainText('line without a level');
    await page.fill('#logs-search-query', word);
    await expect(rows).toContainText('No logs found');
    await page.selectOption('#logs-level-filter', 'error');
    await expect(rows).toContainText('Payment failed for [email]');
    await expect(rows).toHaveCount(1);

    await page.getByRole('button', { name: 'Export' }).click();
    const download = page.waitForEvent('download');
    await page.getByRole('dialog').getByRole('button', { name: 'Export' }).click();
    const exported = JSON.parse(await readFile(await (await download).path(), 'utf8'));
    expect(exported.map((e: { id: string }) => e.id)).toEqual([entries[0].id]);

    await rows.click();
    await expect(page.locator('#log-stack-trace')).toHaveText(trace, { useInnerText: true });
    await page.evaluate(() => document.addEventListener('copy', () => {
      (window as any).copied = (document.activeElement as HTMLTextAreaElement).value;
    }));
    await page.getByRole('button', { name: 'Copy JSON' }).click();
    await expect(page.getByRole('button', { name: 'Copied' })).toBeVisible();
    expect(JSON.parse(await page.evaluate(() => (window as any).copied)).id).toBe(entries[0].id);

    await page.goto('/settings/projects');
    const project = page.locator('#projects-tbody tr').filter({ has: page.getByText(name, { exact: true }) });
    await project.getByRole('button', { name: 'Delete' }).click();
    const dialog = modalByTitle(page, 'Delete Project');
    await expect(dialog).toContainText('3 log entries are deleted with it');
    await dialog.getByRole('button', { name: 'Delete' }).click();
    await expect(project).toHaveCount(0);

    await page.goto('/logs');
    await page.fill('#logs-search-query', word);
    await expect(rows).toHaveCount(1);
    await expect(rows).toContainText('the other shop');
  } finally {
    await request.delete(`/api/v1/projects/${shop.id}`, { headers: { Authorization: `Bearer ${process.env.E2E_ADMIN_TOKEN}` } });
    await api(request, 'DELETE', `/projects/${other.id}`);
  }
});
