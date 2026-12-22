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
      await dialog.getByLabel('Role in the project').selectOption('operator');
      await dialog.getByRole('button', { name: 'Add', exact: true }).click();
      await expect(dialog.getByText('viewer@example.test', { exact: true })).toBeVisible();
      expect((await api(request, 'GET', `/projects/${project.id}/users`))[0].role).toBe('operator');

      await dialog.getByText('Remove').click();
      await expect(dialog.getByText('No members yet')).toBeVisible();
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
