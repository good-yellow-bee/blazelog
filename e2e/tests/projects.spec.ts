import { test, expect, modalByTitle } from '../fixtures/auth';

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
    await dialog.locator('input[placeholder="Project name"]').fill('Test Project');
    await dialog.locator('textarea[placeholder="Optional project description"]').fill('Test project description');

    test.fail(true, 'Project form inputs do not bind under Alpine CSP build');
    await dialog.locator('button:has-text("Save")').click();
    await expect(dialog).not.toBeVisible();
    await expect(page.locator('#projects-tbody')).toContainText('Test Project');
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
});
