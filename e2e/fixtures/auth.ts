import { test as base, expect, APIRequestContext, Page } from '@playwright/test';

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

// Calls the API as the administrator and returns the data of the answer.
export async function api(request: APIRequestContext, method: string, path: string, data?: object) {
  const res = await request.fetch(`/api/v1${path}`, {
    method,
    data,
    headers: { Authorization: `Bearer ${requireEnv('E2E_ADMIN_TOKEN')}` },
  });
  expect(res.ok(), `${method} ${path}: ${res.status()}`).toBeTruthy();
  return res.status() === 204 ? null : (await res.json()).data;
}

// Answers /logs/data with the given entries and records the queries.
export async function mockLogs(page: Page, items: object[]): Promise<URLSearchParams[]> {
  const queries: URLSearchParams[] = [];
  await page.route('**/logs/data?*', (route) => {
    queries.push(new URL(route.request().url()).searchParams);
    return route.fulfill({
      json: { items, total: items.length, page: 1, per_page: 50, total_pages: items.length ? 1 : 0 },
    });
  });
  return queries;
}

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
