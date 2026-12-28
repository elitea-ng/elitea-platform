/**
 * Settings › AI Providers, as a person uses it: search the list, ask what to add, and, for a person without the
 * right to edit configurations, see no edit actions at all.
 *
 * The list is the stack's seeded configuration (`scripts/e2e-stack.sh`: the `e2e-mock-model-llm` row), read for real;
 * the read-only case takes the right away from the permission answer only, so the page under test is the real one.
 */
import { test, expect } from '@playwright/test';

import { checkA11y } from '../../fixtures/axe';
import { BASE_URL } from '../../../playwright.config';

const loaded = (page: import('@playwright/test').Page) =>
  expect(page.getByTestId('ai-providers-defaults').or(page.getByTestId('ai-providers-empty'))).toBeVisible({ timeout: 30_000 });

test('AIP1: search narrows the list, says when nothing matches, and clears', async ({ page }) => {
  await page.goto(BASE_URL + '/app/settings/model-configuration');
  await loaded(page);
  await expect(page.getByTestId('provider-list')).toBeVisible();
  const rows = page.locator('[data-configuration-id]');
  await expect.poll(() => rows.count()).toBeGreaterThan(0);

  const search = page.getByLabel('Search providers and models');
  await search.fill('zzz-no-such-provider-or-model');
  await expect(page.getByTestId('ai-providers-no-match')).toBeVisible();
  await expect(rows).toHaveCount(0);

  await page.getByRole('button', { name: /clear/i }).click();
  await expect(page.getByTestId('ai-providers-no-match')).toHaveCount(0);
  await expect.poll(() => rows.count()).toBeGreaterThan(0);
});

test('AIP2: Add asks what to add and goes to the create page for the choice', async ({ page }) => {
  // The dialog offers a model only where a provider exists to hold it, and the stack seeds a model without one:
  // this journey makes its own provider, through the same API the create page writes to, and removes it again.
  // The project the page shows is the selected one (the stack's Default Project), not the caller's personal one:
  // its id is the one in the page's own read of the configurations.
  const listed = page.waitForRequest((request) => /\/api\/v2\/configurations\/configurations\/[^/?]+/.test(request.url()), { timeout: 30_000 });
  await page.goto(BASE_URL + '/app/settings/model-configuration');
  const projectId = /\/configurations\/configurations\/([^/?]+)/.exec((await listed).url())?.[1] ?? '';
  expect(projectId, 'the page must read the configurations of a project').not.toBe('');
  const title = `autotest-aip2-${Date.now()}`;
  const created = await page.request.post(`${BASE_URL}/api/v2/configurations/configurations/${projectId}`, {
    data: {
      elitea_title: title,
      label: title,
      type: 'azure_open_ai',
      section: 'ai_credentials',
      data: { api_key: 'not-needed-against-the-mock', api_base: 'http://llm-mock:8090' },
      shared: false,
    },
  });
  expect(created.status(), await created.text()).toBeLessThan(300);
  const providerId = String(((await created.json()) as { id?: unknown }).id ?? '');
  try {
    await page.goto(BASE_URL + '/app/settings/model-configuration');
    await loaded(page);
    await expect(page.getByText(title).first()).toBeVisible();

    await page.getByTestId('add-open').click();
    const dialog = page.getByTestId('add-dialog');
    await expect(dialog).toBeVisible();
    await checkA11y(page);
    await expect(page.getByTestId('add-choice-llm')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(dialog).toHaveCount(0);

    await page.getByTestId('add-open').click();
    await page.getByTestId('add-choice-provider').click();
    await expect(page).toHaveURL(/\/settings\/create-configuration\?.*\bsection=ai_credentials\b/);
  } finally {
    if (providerId !== '') {
      await page.request
        .delete(`${BASE_URL}/api/v2/configurations/configuration/${projectId}/${providerId}`)
        .catch(() => undefined);
    }
  }
});

test('AIP3: without the right to edit, the page says so and offers no edit, add, delete or default action', async ({ page }) => {
  await page.route(
    (url) => /\/api\/v2\/auth\/permissions\/prompt_lib\/[^/]+$/.test(url.pathname),
    async (route) => {
      const response = await route.fetch();
      const body = (await response.json()) as { name: string }[];
      await route.fulfill({ response, json: body.filter((item) => !item.name.endsWith('configuration.update')) });
    },
  );
  await page.goto(BASE_URL + '/app/settings/model-configuration');
  await loaded(page);

  await expect(page.getByTestId('ai-providers-read-only')).toBeVisible();
  await expect(page.locator('[data-configuration-id]').first()).toBeVisible();
  for (const prefix of ['model-edit-', 'model-remove-', 'model-default-', 'configuration-revalidate-', 'provider-edit-', 'provider-remove-', 'provider-add-model-']) {
    await expect(page.locator(`[data-testid^="${prefix}"]`), prefix).toHaveCount(0);
  }
  await expect(page.getByTestId('add-open')).toHaveCount(0);
  await expect(page.getByTestId('check-connections')).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Request a model connection' })).toBeVisible();
});

test('AIP4: a list that cannot be loaded says so, offers to try again, and is not called empty', async ({ page }) => {
  await page.route(
    (url) => /\/api\/v2\/configurations\/configurations\/[^/]+$/.test(url.pathname),
    (route) => route.fulfill({ status: 500, json: { message: 'The configurations service did not answer.' } }),
  );
  await page.goto(BASE_URL + '/app/settings/model-configuration');
  const alert = page.getByTestId('ai-providers-error');
  await expect(alert).toBeVisible({ timeout: 30_000 });
  await expect(alert.getByRole('button', { name: 'Try again' })).toBeVisible();
  await expect(page.getByTestId('ai-providers-empty')).toHaveCount(0);
});

test('AIP5: a project with no provider and no model shows the first-run state with a way to connect one', async ({ page }) => {
  await page.route(
    (url) => /\/api\/v2\/configurations\/configurations\/[^/]+$/.test(url.pathname),
    (route) => route.fulfill({ json: { total: 0, items: [] } }),
  );
  await page.route(
    (url) => /\/api\/v2\/configurations\/models\/[^/]+$/.test(url.pathname),
    (route) => route.fulfill({ json: { total: 0, items: [] } }),
  );
  await page.goto(BASE_URL + '/app/settings/model-configuration');
  await expect(page.getByTestId('ai-providers-empty')).toBeVisible({ timeout: 30_000 });
  await expect(page.getByTestId('empty-add')).toBeEnabled();
  await expect(page.getByTestId('ai-providers-defaults')).toHaveCount(0);
});
