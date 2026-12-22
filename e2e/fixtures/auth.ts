import { test as base, expect, Page } from '@playwright/test';

function requireEnv(name: string): string {
  const value = process.env[name];
  if (!value) {
    throw new Error(`Missing required environment variable ${name} (run via scripts/run-e2e.sh)`);
  }
  return value;
}

// Test user credentials (provisioned by scripts/run-e2e.sh)
const TEST_USERS = {
  admin: { username: 'admin', password: requireEnv('E2E_ADMIN_PASSWORD') },
  operator: { username: 'operator', password: requireEnv('E2E_OPERATOR_PASSWORD') },
  viewer: { username: 'viewer', password: requireEnv('E2E_VIEWER_PASSWORD') },
};

type TestUser = keyof typeof TEST_USERS;

// Custom fixture with login helpers
export const test = base.extend<{
  loginAs: (role: TestUser) => Promise<void>;
  loginAsAdmin: () => Promise<void>;
  loginAsOperator: () => Promise<void>;
  loginAsViewer: () => Promise<void>;
}>({
  loginAs: async ({ page }, use) => {
    const loginAs = async (role: TestUser) => {
      const user = TEST_USERS[role];
      await page.goto('/login');
      await page.fill('input[name="username"]', user.username);
      await page.fill('input[name="password"]', user.password);
      await page.click('button[type="submit"]');
      await page.waitForURL('/dashboard');
    };
    await use(loginAs);
  },

  loginAsAdmin: async ({ loginAs }, use) => {
    await use(async () => loginAs('admin'));
  },

  loginAsOperator: async ({ loginAs }, use) => {
    await use(async () => loginAs('operator'));
  },

  loginAsViewer: async ({ loginAs }, use) => {
    await use(async () => loginAs('viewer'));
  },
});

export { expect };

export function modalByTitle(page: Page, title: string) {
  return page.locator('[role="dialog"]').filter({ has: page.locator('h3', { hasText: title }) });
}

// Helper to check if element is visible
export async function isVisible(page: Page, selector: string): Promise<boolean> {
  const element = page.locator(selector);
  return element.isVisible();
}

// Helper to wait for toast/notification
export async function waitForToast(page: Page, text: string): Promise<void> {
  await expect(page.locator('[role="alert"]').filter({ hasText: text })).toBeVisible();
}

// Helper to fill form fields
export async function fillForm(
  page: Page,
  fields: Record<string, string>
): Promise<void> {
  for (const [name, value] of Object.entries(fields)) {
    const input = page.locator(`input[name="${name}"], textarea[name="${name}"], select[name="${name}"]`);
    const tagName = await input.evaluate((el) => el.tagName.toLowerCase());

    if (tagName === 'select') {
      await input.selectOption(value);
    } else {
      await input.fill(value);
    }
  }
}
