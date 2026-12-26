import type { Route } from '@playwright/test';
import { test, expect, api, modalByTitle } from '../fixtures/auth';

test.describe('Projects Settings', () => {
  test.beforeEach(async ({ loginAs }) => {
    await loginAs('admin');
  });

  test('navigates to projects page', async ({ page }) => {
    await page.click('text=Settings');
    await page.click('text=Projects');
    await expect(page).toHaveURL('/settings/projects');
    await expect(page.locator('h1')).toContainText('Projects');
  });

  test('shows create button', async ({ page }) => {
    await page.goto('/settings/projects');
    await expect(page.locator('button:has-text("Create Project")')).toBeVisible();
  });

  test('opens create project modal', async ({ page }) => {
    await page.goto('/settings/projects');
    await page.click('button:has-text("Create Project")');
    await expect(modalByTitle(page, 'Create Project')).toBeVisible();
  });

  test('creates new project', async ({ page }) => {
    await page.goto('/settings/projects');
    await page.click('button:has-text("Create Project")');

    const dialog = modalByTitle(page, 'Create Project');
    await expect(dialog).toBeVisible();
    const name = `Test Project ${Date.now()}`;
    await dialog.locator('input[placeholder="Project name"]').fill(name);
    await dialog.locator('textarea[placeholder="Optional project description"]').fill('Test project description');

    await dialog.locator('button:has-text("Save")').click();
    await expect(dialog).not.toBeVisible();
    await expect(page.locator('#projects-tbody')).toContainText(name);
  });

  test('opens members modal', async ({ page, request }) => {
    const token = process.env.E2E_ADMIN_TOKEN;
    expect(token).toBeTruthy();

    const projectName = `E2E Members Project ${Date.now()}`;
    const createRes = await request.post('/api/v1/projects', {
      headers: { Authorization: `Bearer ${token}` },
      data: { name: projectName, description: 'Temporary project for members modal test' },
    });
    expect(createRes.ok()).toBeTruthy();
    const projectId = (await createRes.json()).data.id as string;

    try {
      await page.goto('/settings/projects');
      const row = page.locator('#projects-tbody tr', { hasText: projectName });
      const membersBtn = row.locator('button:has-text("Manage")');
      await expect(membersBtn).toBeVisible();
      await membersBtn.click();
      await expect(modalByTitle(page, `Members: ${projectName}`)).toBeVisible();
    } finally {
      await request.delete(`/api/v1/projects/${projectId}`, {
        headers: { Authorization: `Bearer ${token}` },
      });
    }
  });

  test('shows errors at the form', async ({ page, request }) => {
    const name = `E2E Taken ${Date.now()}`;
    const project = await api(request, 'POST', '/projects', { name });
    try {
      await page.goto('/settings/projects');
      await page.click('button:has-text("Create Project")');
      const dialog = modalByTitle(page, 'Create Project');
      await dialog.locator('button:has-text("Save")').click();
      await expect(dialog.getByRole('alert')).toHaveText('Name is required');

      await dialog.getByLabel('Name').fill(name);
      await dialog.locator('button:has-text("Save")').click();
      await expect(dialog.getByRole('alert')).toHaveText('project name already exists');
    } finally {
      await api(request, 'DELETE', `/projects/${project.id}`);
    }
  });

  test('adds and removes a member', async ({ page, request }) => {
    const name = `E2E Team ${Date.now()}`;
    const project = await api(request, 'POST', '/projects', { name });
    try {
      await page.goto('/settings/projects');
      await page.locator('#projects-tbody tr', { hasText: name }).getByText('Manage').click();
      const dialog = modalByTitle(page, `Members: ${name}`);
      await dialog.getByLabel('User').selectOption({ label: 'viewer (viewer@example.test)' });
      await dialog.getByRole('button', { name: 'Add', exact: true }).click();
      await expect(dialog.getByText('viewer@example.test', { exact: true })).toBeVisible();
      expect((await api(request, 'GET', `/projects/${project.id}/users`))[0].role).toBe('viewer');

      await dialog.getByText('Remove').click();
      await expect(dialog.getByText('No members yet')).toBeVisible();
    } finally {
      await api(request, 'DELETE', `/projects/${project.id}`);
    }
  });

  test('adding a member waits for the list of members', async ({ page, request }) => {
    const name = `E2E No List ${Date.now()}`;
    const project = await api(request, 'POST', '/projects', { name });
    try {
      await page.route('**/projects/*/users', (route) =>
        route.fulfill({ status: 500, json: { error: { code: 'INTERNAL_ERROR', message: 'no list' } } }));
      const users = page.waitForResponse('**/api/v1/users');
      await page.goto('/settings/projects');
      await (await users).finished();
      await page.locator('#projects-tbody tr', { hasText: name }).getByText('Manage').click();
      const dialog = modalByTitle(page, `Members: ${name}`);
      await expect(dialog.getByRole('alert')).toBeVisible();
      await expect(dialog.getByLabel('User').locator('option')).toHaveCount(1);
      await expect(dialog.getByRole('button', { name: 'Add', exact: true })).toBeDisabled();
    } finally {
      await api(request, 'DELETE', `/projects/${project.id}`);
    }
  });

  test('removing a member drops the choice of the next one', async ({ page, request }) => {
    const name = `E2E Choice ${Date.now()}`;
    const project = await api(request, 'POST', '/projects', { name });
    try {
      await page.goto('/settings/projects');
      await page.locator('#projects-tbody tr', { hasText: name }).getByText('Manage').click();
      const dialog = modalByTitle(page, `Members: ${name}`);
      const add = dialog.getByRole('button', { name: 'Add', exact: true });
      await dialog.getByLabel('User').selectOption({ label: 'viewer (viewer@example.test)' });
      await add.click();
      await expect(dialog.getByText('viewer@example.test', { exact: true })).toBeVisible();

      await dialog.getByLabel('User').selectOption({ label: 'operator (operator@example.test)' });
      await dialog.getByText('Remove').click();
      await expect(dialog.getByText('No members yet')).toBeVisible();
      await expect(dialog.getByLabel('User')).toHaveValue('');
      await expect(add).toBeDisabled();
    } finally {
      await api(request, 'DELETE', `/projects/${project.id}`);
    }
  });

  test('a stale project form keeps the change made elsewhere', async ({ page, request }) => {
    const name = `E2E Stale ${Date.now()}`;
    const project = await api(request, 'POST', '/projects', { name, description: 'old' });
    try {
      await page.goto('/settings/projects');
      const row = page.locator('#projects-tbody tr', { hasText: name });
      await row.getByRole('button', { name: 'Edit' }).click();
      const dialog = modalByTitle(page, 'Edit Project');
      await api(request, 'PUT', `/projects/${project.id}`, { description: 'theirs' });
      await dialog.locator('input').first().fill(`${name} renamed`);
      await dialog.getByRole('button', { name: 'Save' }).click();
      await expect(dialog).not.toBeVisible();
      expect((await api(request, 'GET', `/projects/${project.id}`)).description).toBe('theirs');
    } finally {
      await api(request, 'DELETE', `/projects/${project.id}`);
    }
  });

  test('a late count of an earlier delete window is ignored', async ({ page, request }) => {
    const name = `E2E Late Count ${Date.now()}`;
    const project = await api(request, 'POST', '/projects', { name });
    try {
      const held: Route[] = [];
      await page.route('**/logs/count', (route) => { held.push(route); });
      await page.goto('/settings/projects');
      const row = page.locator('#projects-tbody tr', { hasText: name });
      const dialog = modalByTitle(page, 'Delete Project');
      await row.getByRole('button', { name: 'Delete' }).click();
      await expect.poll(() => held.length).toBe(1);
      await dialog.getByRole('button', { name: 'Cancel' }).click();
      await row.getByRole('button', { name: 'Delete' }).click();
      await expect.poll(() => held.length).toBe(2);
      await held[1].fulfill({ json: { data: { count: 5 } } });
      await expect(dialog).toContainText('5 log entries are deleted with it');
      const late = page.waitForResponse('**/logs/count');
      await held[0].fulfill({ json: { data: { count: 1234 } } });
      await (await late).finished();
      await page.waitForTimeout(300);
      await expect(dialog).toContainText('5 log entries are deleted with it');
    } finally {
      await api(request, 'DELETE', `/projects/${project.id}`);
    }
  });

  test('deleting names how many log entries go with the project', async ({ page, request }) => {
    const name = `E2E Delete ${Date.now()}`;
    await api(request, 'POST', '/projects', { name });
    await page.route('**/logs/count', (route) => route.fulfill({ json: { data: { count: 1234 } } }));

    await page.goto('/settings/projects');
    const row = page.locator('#projects-tbody tr', { hasText: name });
    await row.getByRole('button', { name: 'Delete' }).click();
    const dialog = modalByTitle(page, 'Delete Project');
    await expect(dialog).toContainText('1,234 log entries are deleted with it');
    await dialog.getByRole('button', { name: 'Delete' }).click();
    await expect(dialog).not.toBeVisible();
    await expect(row).toHaveCount(0);
  });

  test('the window counts the entries of its own project', async ({ page, request }) => {
    const names = ['A', 'B'].map((letter) => `E2E Count ${letter} ${Date.now()}`);
    const projects = await Promise.all(names.map((name) => api(request, 'POST', '/projects', { name })));
    let release = () => {};
    const opened = new Promise<void>((resolve) => (release = resolve));
    try {
      await page.route(`**/projects/${projects[0].id}/logs/count`, async (route) => {
        await opened;
        await route.fulfill({ json: { data: { count: 111 } } });
      });
      await page.route(`**/projects/${projects[1].id}/logs/count`, (route) => route.fulfill({ json: { data: { count: 222 } } }));
      await page.goto('/settings/projects');
      const dialog = modalByTitle(page, 'Delete Project');
      const open = (name: string) => page.locator('#projects-tbody tr', { hasText: name }).getByRole('button', { name: 'Delete' }).click();
      await open(names[0]);
      await page.keyboard.press('Escape');
      await expect(dialog).not.toBeVisible();
      await open(names[1]);
      await expect(dialog).toContainText('222 log entries');
      const answered = page.waitForResponse(`**/projects/${projects[0].id}/logs/count`);
      release();
      await (await answered).finished();
      await page.waitForTimeout(300);
      await expect(dialog).toContainText('222 log entries');
    } finally {
      for (const project of projects) await api(request, 'DELETE', `/projects/${project.id}`);
    }
  });

  test('finds and edits a project, its window stays open while saving', async ({ page, request }) => {
    const name = `E2E Edit ${Date.now()}`;
    const project = await api(request, 'POST', '/projects', { name });
    let release = () => {};
    const opened = new Promise<void>((resolve) => (release = resolve));
    try {
      await page.route(`**/api/v1/projects/${project.id}`, async (route) => {
        await opened;
        await route.continue();
      });
      await page.goto('/settings/projects');
      await page.getByPlaceholder('Search projects').fill(name);
      const rows = page.locator('#projects-tbody tr');
      await expect(rows).toHaveCount(1);
      await rows.getByRole('button', { name: 'Edit' }).click();
      const dialog = modalByTitle(page, 'Edit Project');
      await dialog.getByLabel('Description').fill('changed');
      await dialog.getByRole('button', { name: 'Save' }).click();
      await expect(dialog.getByRole('button', { name: 'Cancel' })).toBeDisabled();
      await page.keyboard.press('Escape');
      await page.waitForTimeout(300);
      await expect(dialog).toBeVisible();
      release();
      await expect(dialog).not.toBeVisible();
      await expect(rows).toContainText('changed');
      expect((await api(request, 'GET', `/projects/${project.id}`)).description).toBe('changed');
    } finally {
      release();
      await api(request, 'DELETE', `/projects/${project.id}`);
    }
  });

  test('a project can be deleted on a server without log storage', async ({ page, request }) => {
    const name = `E2E No Storage ${Date.now()}`;
    const project = await api(request, 'POST', '/projects', { name });
    try {
      await page.route('**/logs/count', (route) =>
        route.fulfill({
          status: 503,
          json: { error: { code: 'LOG_STORAGE_NOT_CONFIGURED', message: 'log storage is not configured' } },
        })
      );
      await page.goto('/settings/projects');
      await page.locator('#projects-tbody tr', { hasText: name }).getByRole('button', { name: 'Delete' }).click();
      const dialog = modalByTitle(page, 'Delete Project');
      await expect(dialog).toContainText('Log storage is not set up on this server');
      await expect(dialog.getByRole('button', { name: 'Delete' })).toBeEnabled();
    } finally {
      await api(request, 'DELETE', `/projects/${project.id}`);
    }
  });

  test('a project is not deleted while its entries cannot be counted', async ({ page, request }) => {
    const name = `E2E Keep ${Date.now()}`;
    const project = await api(request, 'POST', '/projects', { name });
    try {
      await page.route('**/logs/count', (route) =>
        route.fulfill({ status: 500, json: { error: { message: 'internal server error' } } })
      );
      await page.goto('/settings/projects');
      await page.locator('#projects-tbody tr', { hasText: name }).getByRole('button', { name: 'Delete' }).click();
      const dialog = modalByTitle(page, 'Delete Project');
      await expect(dialog.getByRole('alert')).toHaveText('internal server error');
      await expect(dialog.getByRole('button', { name: 'Delete' })).toBeDisabled();
    } finally {
      await api(request, 'DELETE', `/projects/${project.id}`);
    }
  });
});
