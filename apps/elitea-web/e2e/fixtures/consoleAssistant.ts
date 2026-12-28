/**
 * What the console assistant needs before its button shows (ADR-0064 section 4,
 * issue 3831), made true through the product's own routes, and put back.
 *
 * The server decides "available" in one place (`Handler.Availability`); the
 * capability document carries its answer (`assistant_available`). In the order
 * the server asks:
 *
 *  1. a browser session (the person signed in through the OIDC mock);
 *  2. the section `agentic_administration`: `enabled` AND `assistant_enabled`
 *     on, not forced off by the boot flag. Plans need `writes_enabled`, and the
 *     reads of people need `personal_data_external` (the mock model is not
 *     internal). The chat stack seeds none of them, the E2E stack seeds some;
 *  3. no running elevation, and a standing administration set (the global
 *     administrator has both);
 *  4. the agent plane wired (this stack has the worker and the start use case);
 *  5. the hidden project, made by elitea-main at start;
 *  6. a model the hidden project may use: a platform model, see
 *     `publishChatModel`.
 *
 * Settings are cached for some seconds in each replica, so the journey waits on
 * the capability document, never on a fixed time.
 */
import { expect, type APIRequestContext, type Browser, type Page } from '@playwright/test';

import { API_BASE, AUTOTEST_PREFIX } from './api';
import { API_REASON_HEADERS } from './dangerousAction';
import { signInThroughOidc } from './session';

const AGENTIC = `${API_BASE}/console/plugin_config_values/console/agentic_administration`;
const CAPABILITIES = `${API_BASE}/console/capabilities`;
const PANELS = `${API_BASE}/console/assistant/panels`;
const MOCK_MODEL = process.env['E2E_MOCK_MODEL'] ?? 'vllm/E2E-MOCK-MODEL';

const PROVIDERS = `${API_BASE}/console/gateway/providers`;
const MODELS = `${API_BASE}/console/gateway/platform_models`;
/** Holds the catalogue permission in the chat stack (see chat.admin-providers.spec.ts). */
const CATALOGUE_ADMIN = 'e2e-admin@autotest.local';
const SWITCHES = ['enabled', 'writes_enabled', 'assistant_enabled', 'personal_data_external'] as const;
type Switch = (typeof SWITCHES)[number];
export type SwitchValues = Readonly<Record<Switch, boolean>>;

interface PlatformRow {
  readonly id: string;
  readonly elitea_title: string;
  readonly type?: string;
  readonly status_ok?: boolean;
}

export async function readSwitches(request: APIRequestContext): Promise<SwitchValues> {
  const response = await request.get(AGENTIC);
  expect(response.status(), `reading ${AGENTIC}: ${await response.text()}`).toBe(200);
  const values = ((await response.json()) as { values?: Record<string, unknown> }).values ?? {};
  return Object.fromEntries(SWITCHES.map((key) => [key, values[key] === true])) as SwitchValues;
}

export async function writeSwitches(request: APIRequestContext, values: Partial<SwitchValues>): Promise<void> {
  const saved = await request.put(AGENTIC, { headers: API_REASON_HEADERS, data: { values } });
  expect(saved.status(), `saving ${JSON.stringify(values)}: ${await saved.text()}`).toBe(200);
}

/** One call of the publishing steps; a refusal says which step and what the server answered. */
async function call(
  request: APIRequestContext,
  step: string,
  method: 'GET' | 'POST' | 'DELETE',
  url: string,
  data?: unknown,
): Promise<string> {
  const response = await request.fetch(url, {
    method,
    headers: { ...(method === 'GET' ? {} : API_REASON_HEADERS), ...(data === undefined ? {} : { 'Content-Type': 'application/json' }) },
    ...(data === undefined ? {} : { data }),
  });
  const body = await response.text();
  if (!response.ok()) throw new Error(`${step}: ${method} ${url} answered ${String(response.status())}: ${body.slice(0, 300)}`);
  return body;
}

async function listOf(request: APIRequestContext, step: string, url: string): Promise<readonly PlatformRow[]> {
  return ((JSON.parse(await call(request, step, 'GET', url)) as { items?: PlatformRow[] }).items ?? []);
}

/**
 * The chat model of the platform, published the way an administrator does it:
 * a platform credential and a platform model (`/console/gateway/providers` and
 * `/console/gateway/platform_models`, both rows of the public project with
 * `shared = true`). The chat seed writes its model into the default and the
 * personal projects only, not shared, and the hidden project of the assistant
 * holds no rows of its own, so without these two rows no model resolves for it.
 *
 * The route group asks the catalogue permission, which the global
 * administrator is not seeded with: a second browser context signs the admin
 * persona in afresh (the write is critical and wants a recent sign-in), for
 * these calls only. Both rows are made once for the file and removed after it.
 * The gateway keeps a model list per project for a minute, and that list names
 * each model's credential by id, with nothing that drops it when a credential is
 * deleted. A delete and a re-create inside that minute therefore answers
 * LINKED_CREDENTIAL_NOT_FOUND. So the titles are fixed, one publication covers
 * both journeys, and the spec keeps the rows between the retries of a failed
 * run (`keepForRetry`) and removes them after the last.
 */
export interface PublishedModel {
  remove(): Promise<void>;
}

export async function publishChatModel(browser: Browser): Promise<PublishedModel> {
  const context = await browser.newContext();
  const page = await context.newPage();
  const request = page.request;
  // Fixed titles: a retry in a new worker finds the rows of the attempt before and
  // reuses them, so the gateway's cached list of the hidden project (60 s) never
  // names a credential that was deleted and made again under another id.
  const credential = `${AUTOTEST_PREFIX}assistant_credential`;
  const model = `${AUTOTEST_PREFIX}assistant_model`;
  const published: PublishedModel = {
    async remove() {
      try {
        // Found by title, so a row whose create answered an error after writing is removed too.
        for (const [url, title] of [[MODELS, model], [PROVIDERS, credential]] as const) {
          for (const row of await listOf(request, 'listing for the removal', url)) {
            if (row.elitea_title === title) await call(request, `removing ${title}`, 'DELETE', `${url}/${row.id}`);
          }
        }
      } finally {
        await context.close();
      }
    },
  };
  try {
    await signInThroughOidc(page, CATALOGUE_ADMIN);
    const existing = await listOf(request, 'listing the platform models', MODELS);
    const ours = existing.find((row) => row.elitea_title === model);
    if (ours === undefined && existing.some((row) => row.type === 'llm_model' && row.status_ok === true)) {
      await context.close();
      return { remove: async () => undefined };
    }
    const present = await listOf(request, 'listing the platform credentials', PROVIDERS);
    if (!present.some((row) => row.elitea_title === credential)) {
      // The values the chat seed uses for the mock (standalone-stack.sh, seed-llm).
      await call(request, 'publishing the platform credential', 'POST', PROVIDERS, {
        elitea_title: credential,
        type: 'vllm',
        data: { api_key: 'mock-key-console-assistant', api_base: 'http://llm-mock:8090' },
      });
    }
    const rows = await listOf(request, 'listing the platform credentials', PROVIDERS);
    expect(rows.find((row) => row.elitea_title === credential)?.status_ok, 'the platform credential was admitted (status_ok)').toBe(true);
    if (ours === undefined) {
      await call(request, 'publishing the platform model', 'POST', MODELS, {
        elitea_title: model,
        type: 'llm_model',
        data: { name: MOCK_MODEL, ai_credentials: { elitea_title: credential } },
      });
    }
    const models = await listOf(request, 'listing the platform models', MODELS);
    expect(models.find((row) => row.elitea_title === model)?.status_ok, 'the platform model was admitted (status_ok)').toBe(true);
    return published;
  } catch (error) {
    await published.remove().catch(() => undefined);
    throw error;
  }
}

/** Waits until the capability document says the button may show. */
async function waitUntilAvailable(request: APIRequestContext): Promise<void> {
  await expect
    .poll(
      async () => {
        const response = await request.get(CAPABILITIES);
        if (response.status() !== 200) return `capabilities answered ${String(response.status())}`;
        return ((await response.json()) as { assistant_available?: boolean }).assistant_available === true;
      },
      { timeout: 90_000, intervals: [1_000, 2_000, 3_000], message: 'assistant_available never became true' },
    )
    .toBe(true);
}

/** What opening a panel answers now, for the message of a failure; a panel that opens is closed. */
export async function whyNotOpen(request: APIRequestContext): Promise<string> {
  const response = await request.post(PANELS);
  const text = await response.text();
  if (response.status() === 201) {
    const id = (JSON.parse(text) as { panel_id?: string }).panel_id;
    if (id !== undefined) await request.delete(`${PANELS}/${id}`);
  }
  return `opening a panel answers ${String(response.status())}: ${text.slice(0, 300)}`;
}

/**
 * Turns the assistant on for a journey and waits until it is available. The
 * returned function puts back exactly what was there (call it in `finally`).
 */
export async function turnAssistantOn(page: Page): Promise<() => Promise<void>> {
  const request = page.request;
  const before = await readSwitches(request);
  try {
    await writeSwitches(request, { enabled: true, writes_enabled: true, assistant_enabled: true, personal_data_external: true });
    await waitUntilAvailable(request);
  } catch (error) {
    const reason = await whyNotOpen(request).catch((failure: unknown) => String(failure));
    await writeSwitches(request, before);
    throw new Error(`The console assistant did not become available: ${String(error)}\n${reason}`);
  }
  return () => writeSwitches(request, before);
}

/** Opens the panel from the button, on the page `url`; a button that does not show says why. */
export async function openAssistantPanel(page: Page, url: string): Promise<void> {
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  const button = page.getByTestId('assistant-open');
  try {
    await button.click({ timeout: 30_000 });
  } catch (error) {
    throw new Error(`The assistant button did not show on ${url}: ${await whyNotOpen(page.request)}\n${String(error)}`);
  }
  await expect(page.getByTestId('assistant-input')).toBeVisible({ timeout: 30_000 });
}
