import { test, expect, api, modalByTitle } from '../fixtures/auth';

test.describe('Users Settings', () => {
  test.beforeEach(async ({ loginAs }) => {
    await loginAs('admin');
  });

  test('navigates to users page', async ({ page }) => {
    await page.click('text=Settings');
    await page.click('text=Users');
    await expect(page).toHaveURL('/settings/users');
    await expect(page.locator('h1')).toContainText('Users');
  });

  test('shows create button', async ({ page }) => {
    await page.goto('/settings/users');
    await expect(page.locator('button:has-text("Create User")')).toBeVisible();
  });

  test('opens create user modal', async ({ page }) => {
    await page.goto('/settings/users');
    await page.click('button:has-text("Create User")');
    await expect(modalByTitle(page, 'Create User')).toBeVisible();
  });

  test('create user form has required fields', async ({ page }) => {
    await page.goto('/settings/users');
    await page.click('button:has-text("Create User")');

    const dialog = modalByTitle(page, 'Create User');
    await expect(dialog.locator('input[name="create_user_username"]')).toBeVisible();
    await expect(dialog.locator('input[name="create_user_email"]')).toBeVisible();
    await expect(dialog.locator('input[name="create_user_password"]')).toBeVisible();
    await expect(dialog.locator('select[name="create_user_role"]')).toBeVisible();
  });

  test('creates new user', async ({ page }) => {
    await page.goto('/settings/users');
    await page.click('button:has-text("Create User")');

    const dialog = modalByTitle(page, 'Create User');
    await expect(dialog).toBeVisible();
    const username = `e2e_user_${Date.now()}`;
    await dialog.locator('input[name="create_user_username"]').fill(username);
    await dialog.locator('input[name="create_user_email"]').fill(`${username}@example.test`);
    await dialog.locator('input[name="create_user_password"]').fill('StrongPass123!');
    await dialog.locator('select[name="create_user_role"]').selectOption('viewer');

    await dialog.locator('button[type="submit"]').click();
    await expect(dialog).not.toBeVisible();
    await expect(page.locator('#users-tbody')).toContainText(username);
  });

  test('displays role badges', async ({ page }) => {
    await page.goto('/settings/users');

    // Should see at least one role badge in the table
    const roleBadge = page.locator('span:has-text("Admin"), span:has-text("Operator"), span:has-text("Viewer")').first();
    await expect(roleBadge).toBeVisible();
  });

  test('filters users by role', async ({ page }) => {
    await page.goto('/settings/users');
    await expect(page.locator('#users-tbody')).toContainText('admin');
    await expect(page.locator('#users-tbody')).toContainText('operator');

    await page.selectOption('#users-role-filter', 'operator');
    await expect(page.locator('#users-tbody')).toContainText('operator');
    await expect(page.locator('#users-tbody')).not.toContainText('admin');
  });

  test('reset password modal available', async ({ page }) => {
    await page.goto('/settings/users');

    const resetBtn = page.locator('#users-tbody button:has-text("Password")').first();
    await expect(resetBtn).toBeVisible();
    await resetBtn.click();
    await expect(modalByTitle(page, 'Reset Password')).toBeVisible();
  });

  test('shows errors at the form', async ({ page }) => {
    await page.goto('/settings/users');
    await page.click('button:has-text("Create User")');
    const dialog = modalByTitle(page, 'Create User');
    await dialog.locator('input[name="create_user_username"]').fill('viewer');
    await dialog.locator('input[name="create_user_email"]').fill('other@example.test');
    await dialog.locator('input[name="create_user_password"]').fill('short');
    await dialog.locator('button[type="submit"]').click();
    await expect(dialog.getByRole('alert')).toHaveText('Password must be at least 12 characters');

    await dialog.locator('input[name="create_user_password"]').fill('StrongPass123!');
    await dialog.locator('button[type="submit"]').click();
    await expect(dialog.getByRole('alert')).toHaveText('username already exists');
  });

  test('edits, resets the password of and deletes a user', async ({ page, request }) => {
    const username = `e2e_edit_${Date.now()}`;
    const user = await api(request, 'POST', '/users', {
      username, email: `${username}@example.test`, password: 'StrongPass123!', role: 'viewer',
    });
    await page.goto('/settings/users');
    const row = page.locator('#users-tbody tr', { hasText: username });

    await row.getByRole('button', { name: 'Edit' }).click();
    let dialog = modalByTitle(page, 'Edit User');
    await expect(dialog.getByLabel('Email')).toHaveValue(`${username}@example.test`);
    await dialog.getByLabel('Role').selectOption('operator');
    await dialog.getByRole('button', { name: 'Save' }).click();
    await expect(row).toContainText('operator');
    expect((await api(request, 'GET', `/users/${user.id}`)).role).toBe('operator');

    await row.getByRole('button', { name: 'Password' }).click();
    dialog = modalByTitle(page, 'Reset Password');
    await dialog.getByLabel('New Password').fill('OtherPass123!');
    await dialog.getByLabel('Confirm Password').fill('Different123!');
    await dialog.locator('button[type="submit"]').click();
    await expect(dialog.getByRole('alert')).toHaveText('Passwords do not match');
    await dialog.getByLabel('Confirm Password').fill('OtherPass123!');
    page.once('dialog', (d) => d.accept());
    await dialog.locator('button[type="submit"]').click();
    await expect(dialog).not.toBeVisible();
    const login = await request.post('/api/v1/auth/login', { data: { username, password: 'OtherPass123!' } });
    expect(login.ok()).toBeTruthy();

    await row.getByRole('button', { name: 'Delete' }).click();
    await modalByTitle(page, 'Delete User').getByRole('button', { name: 'Delete' }).click();
    await expect(row).toHaveCount(0);
  });

  test('a forbidden action shows a message at the form', async ({ page }) => {
    await page.route('**/api/v1/users', (route) =>
      route.request().method() === 'POST'
        ? route.fulfill({ status: 403, json: { error: { code: 'FORBIDDEN', message: 'access denied' } } })
        : route.continue()
    );
    await page.goto('/settings/users');
    await page.click('button:has-text("Create User")');
    const dialog = modalByTitle(page, 'Create User');
    await dialog.locator('input[name="create_user_username"]').fill('someone');
    await dialog.locator('input[name="create_user_email"]').fill('someone@example.test');
    await dialog.locator('input[name="create_user_password"]').fill('StrongPass123!');
    await dialog.locator('button[type="submit"]').click();
    await expect(dialog.getByRole('alert')).toHaveText('You are not allowed to do this.');
  });
});

test('a stale users page keeps the role another admin set', async ({ page, request, loginAs }) => {
  await loginAs('admin');
  const username = `e2e_stale_${Date.now()}`;
  const user = await api(request, 'POST', '/users', {
    username, email: `${username}@example.test`, password: 'StrongPass123!', role: 'operator',
  });
  await page.goto('/settings/users');
  const row = page.locator('#users-tbody tr', { hasText: username });
  await expect(row).toContainText('operator');
  await api(request, 'PUT', `/users/${user.id}`, { role: 'viewer' });

  await row.getByRole('button', { name: 'Edit' }).click();
  const dialog = modalByTitle(page, 'Edit User');
  await dialog.getByLabel('Email').fill(`${username}@other.test`);
  await dialog.getByRole('button', { name: 'Save' }).click();
  await expect(row).toContainText(`${username}@other.test`);
  expect((await api(request, 'GET', `/users/${user.id}`)).role).toBe('viewer');
  await api(request, 'DELETE', `/users/${user.id}`);
});
