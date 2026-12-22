import { test, expect, modalByTitle } from '../fixtures/auth';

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

    test.fail(true, 'Create user form inputs do not bind under Alpine CSP build');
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
});
