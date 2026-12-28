/**
 * AI Providers (`/app/settings/model-configuration`) in the states a person
 * meets: a project with providers and models, a new project with none, a
 * failed load, a caller who may not edit, the add dialog, and a narrow window.
 *
 * The page's reads are served here, from rows built in this file, so each
 * state is the same on every run. They are registered before the page loads,
 * and the landmark of each state is the part only its answer can draw.
 */
import { expect, type Page, type Route } from '@playwright/test';

import { test } from './lib/test';
import { keepThemeOffTheServer } from '../fixtures/serverTheme';

import { BASE_URL } from '../../playwright.config';
import { SNAPSHOT_TOLERANCE, selectProject, settle, shellSettled, volatileRegions } from './lib/settle';

const configurationsUrl = (url: URL): boolean => /\/api\/v2\/configurations\/configurations\/[^/]+$/.test(url.pathname);
const modelsUrl = (url: URL): boolean => /\/api\/v2\/configurations\/models\/[^/]+$/.test(url.pathname);
const permissionsUrl = (url: URL): boolean => /\/api\/v2\/auth\/permissions\/prompt_lib\/[^/]+$/.test(url.pathname);

const projectOf = (route: Route): string => new URL(route.request().url()).pathname.split('/').pop() ?? '';

function provider(
  project: string,
  id: string,
  title: string,
  type: string,
  host: string,
  ok = true,
): Record<string, unknown> {
  return {
    id,
    project_id: project,
    elitea_title: title,
    label: title,
    type,
    section: 'ai_credentials',
    shared: false,
    status_ok: ok,
    data: { api_base: `https://${host}/v1` },
  };
}

function model(
  project: string,
  id: string,
  name: string,
  section: string,
  ref: string,
  extra: Record<string, unknown> = {},
  ok = true,
): Record<string, unknown> {
  return {
    id,
    project_id: project,
    elitea_title: id,
    label: name,
    type: `${section}_model`,
    section,
    shared: false,
    status_ok: ok,
    data: { name, ai_credentials: { elitea_title: ref, private: false }, ...extra },
  };
}

function rowsFor(project: string): Record<string, unknown[]> {
  return {
    ai_credentials: [
      provider(project, 'prov-openai', 'Team OpenAI', 'open_ai', 'api.openai.example'),
      provider(project, 'prov-local', 'Local vLLM', 'vllm', 'llm.internal.example', false),
      provider(project, 'prov-empty', 'Anthropic (not used yet)', 'anthropic', 'api.anthropic.example'),
    ],
    llm: [
      model(project, 'm-4o', 'gpt-4o', 'llm', 'Team OpenAI', { high_tier: true }),
      model(project, 'm-mini', 'gpt-4o-mini', 'llm', 'Team OpenAI', { low_tier: true }),
      model(project, 'm-qwen', 'qwen3-32b', 'llm', 'Local vLLM', {}, false),
    ],
    embedding: [model(project, 'm-emb', 'text-embedding-3-small', 'embedding', 'Team OpenAI')],
  };
}

const CATALOGUE = (project: string, section: string): Record<string, unknown> => {
  if (section === 'embedding') {
    return {
      total: 1,
      items: [{ name: 'text-embedding-3-small', project_id: project, shared: false, default: true }],
      default_model_name: 'text-embedding-3-small',
      default_model_project_id: project,
    };
  }
  if (section !== 'llm') return { total: 0, items: [] };
  return {
    total: 3,
    items: [
      {
        name: 'gpt-4o',
        project_id: project,
        shared: false,
        default: true,
        supports_vision: true,
        supports_reasoning: false,
      },
      { name: 'gpt-4o-mini', project_id: project, shared: false, default: false },
      { name: 'qwen3-32b', project_id: project, shared: false, default: false, supports_reasoning: true },
    ],
    default_model_name: 'gpt-4o',
    default_model_project_id: project,
  };
};

interface Served {
  readonly rows?: (project: string) => Record<string, unknown[]>;
  readonly fail?: number;
  readonly readOnly?: boolean;
}

async function serve(page: Page, served: Served): Promise<void> {
  await page.route(configurationsUrl, (route) => {
    if (served.fail !== undefined)
      return route.fulfill({ status: served.fail, json: { message: 'The configurations service did not answer.' } });
    const section = new URL(route.request().url()).searchParams.get('section') ?? '';
    const items = (served.rows?.(projectOf(route)) ?? {})[section] ?? [];
    return route.fulfill({ json: { total: items.length, items } });
  });
  await page.route(modelsUrl, (route) =>
    route.fulfill({
      json: CATALOGUE(projectOf(route), new URL(route.request().url()).searchParams.get('section') ?? 'llm'),
    }),
  );
  if (served.readOnly === true) {
    await page.route(permissionsUrl, async (route) => {
      const response = await route.fetch();
      const body = (await response.json()) as { name: string }[] | Record<string, unknown>;
      const filtered = Array.isArray(body) ? body.filter((item) => !item.name.endsWith('configuration.update')) : body;
      await route.fulfill({ response, json: filtered });
    });
  }
}

/** Switches to the light scheme through the app's own control (as routes.visual.spec.ts does), before the page is opened. */
async function useLightScheme(page: Page): Promise<void> {
  await keepThemeOffTheServer(page);
  await page.goto(BASE_URL + '/app/settings/personalization', { waitUntil: 'domcontentloaded' });
  const light = page.getByRole('button', { name: 'Light', exact: true });
  await expect(light).toBeVisible({ timeout: 20_000 });
  await light.click();
  await expect(light).toHaveAttribute('aria-pressed', 'true');
  await expect
    .poll(() => page.evaluate(() => document.documentElement.getAttribute('data-el-scheme')), { timeout: 10_000 })
    .toBe('light');
}

async function open(page: Page, served: Served, landmark: string, narrow = false): Promise<void> {
  const projectName = await selectProject(page, undefined);
  await serve(page, served);
  await page.goto(BASE_URL + '/app/settings/model-configuration', { waitUntil: 'domcontentloaded' });
  await shellSettled(page, projectName);
  await expect(page.getByTestId(landmark)).toBeVisible({ timeout: 20_000 });
  // The narrow window is applied after the shell has settled at full width: its sidebar folds away below the
  // breakpoint, and `shellSettled` looks for the sidebar's links.
  if (narrow) await page.setViewportSize({ width: 900, height: 844 });
  await settle(page);
}

async function shoot(page: Page, name: string): Promise<void> {
  await expect(page).toHaveScreenshot(`${name}.png`, {
    fullPage: false,
    mask: volatileRegions(page),
    ...SNAPSHOT_TOLERANCE,
  });
}

test.describe('AI Providers states', () => {
  test('@visual ai-providers-full', async ({ page }) => {
    // @covers /settings/model-configuration
    await open(page, { rows: rowsFor }, 'provider-prov-openai');
    await shoot(page, 'ai-providers-full');
  });

  test('@visual ai-providers-empty', async ({ page }) => {
    // @covers /settings/model-configuration
    await open(page, { rows: () => ({}) }, 'ai-providers-empty');
    await shoot(page, 'ai-providers-empty');
  });

  test('@visual ai-providers-error', async ({ page }) => {
    // @covers /settings/model-configuration
    await open(page, { fail: 500 }, 'ai-providers-error');
    await shoot(page, 'ai-providers-error');
  });

  test('@visual ai-providers-read-only', async ({ page }) => {
    // @covers /settings/model-configuration
    await open(page, { rows: rowsFor, readOnly: true }, 'ai-providers-read-only');
    await shoot(page, 'ai-providers-read-only');
  });

  test('@visual ai-providers-add-dialog', async ({ page }) => {
    // @covers /settings/model-configuration
    await open(page, { rows: rowsFor }, 'provider-prov-openai');
    await page.getByTestId('add-open').click();
    await expect(page.getByTestId('add-dialog')).toBeVisible();
    await settle(page);
    await shoot(page, 'ai-providers-add-dialog');
  });

  test('@visual ai-providers-narrow', async ({ page }) => {
    // @covers /settings/model-configuration
    await open(page, { rows: rowsFor }, 'provider-prov-openai', true);
    await shoot(page, 'ai-providers-narrow');
  });

  test('@visual ai-providers-full-light', async ({ page }) => {
    // @covers /settings/model-configuration
    await useLightScheme(page);
    await open(page, { rows: rowsFor }, 'provider-prov-openai');
    await shoot(page, 'ai-providers-full-light');
  });

  test('@visual ai-providers-read-only-light', async ({ page }) => {
    // @covers /settings/model-configuration
    await useLightScheme(page);
    await open(page, { rows: rowsFor, readOnly: true }, 'ai-providers-read-only');
    await shoot(page, 'ai-providers-read-only-light');
  });
});
