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
 *  6. a model the hidden project may use. The seed writes the chat model into
 *     the default project and into personal projects, not shared, and the
 *     hidden project holds no rows of its own, so the model of the default
 *     (public) project is shared for the length of the journey.
 *
 * Settings are cached for some seconds in each replica, so the journey waits on
 * the capability document, never on a fixed time.
 */
import { expect, type APIRequestContext, type Page } from '@playwright/test';

import { API_BASE } from './api';
import { API_REASON_HEADERS } from './dangerousAction';
import { DEFAULT_PROJECT_ID } from './project';

const AGENTIC = `${API_BASE}/console/plugin_config_values/console/agentic_administration`;
const CAPABILITIES = `${API_BASE}/console/capabilities`;
const PANELS = `${API_BASE}/console/assistant/panels`;
const MOCK_MODEL = process.env['E2E_MOCK_MODEL'] ?? 'vllm/E2E-MOCK-MODEL';

const SWITCHES = ['enabled', 'writes_enabled', 'assistant_enabled', 'personal_data_external'] as const;
type Switch = (typeof SWITCHES)[number];
export type SwitchValues = Readonly<Record<Switch, boolean>>;

interface ConfigRow {
  readonly id: string;
  readonly shared?: boolean;
  readonly status_ok?: boolean;
  readonly elitea_title?: string;
  readonly name?: string;
  readonly data?: { readonly name?: string; readonly ai_credentials?: { readonly elitea_title?: string } };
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

async function rowsOf(request: APIRequestContext, section: string): Promise<readonly ConfigRow[]> {
  const response = await request.get(
    `${API_BASE}/configurations/configurations/${DEFAULT_PROJECT_ID}?section=${section}&limit=100`,
  );
  expect(response.status(), `listing ${section} of the default project: ${await response.text()}`).toBe(200);
  return ((await response.json()) as { items?: ConfigRow[] }).items ?? [];
}

async function setShared(request: APIRequestContext, id: string, shared: boolean): Promise<void> {
  const response = await request.put(`${API_BASE}/configurations/configuration/${DEFAULT_PROJECT_ID}/${id}`, {
    headers: API_REASON_HEADERS,
    data: { shared },
  });
  expect(response.status(), `setting shared=${String(shared)} on ${id}: ${await response.text()}`).toBe(200);
}

/**
 * Shares the chat model of the default project, and the credential it names,
 * unless a shared model is there already. Returns what to put back.
 */
async function shareChatModel(request: APIRequestContext): Promise<readonly string[]> {
  const models = (await rowsOf(request, 'llm')).filter((row) => row.status_ok !== false);
  if (models.some((row) => row.shared === true)) return [];
  const model = models.find((row) => row.data?.name === MOCK_MODEL) ?? models[0];
  expect(model, 'the default project holds a chat model (the stack seeds it)').toBeDefined();
  if (model === undefined) return [];
  const flipped = [model.id];
  const credentialTitle = model.data?.ai_credentials?.elitea_title;
  const credential = (await rowsOf(request, 'ai_credentials')).find(
    (row) => (row.elitea_title ?? row.name) === credentialTitle && row.shared !== true,
  );
  if (credential !== undefined) flipped.push(credential.id);
  for (const id of flipped) await setShared(request, id, true);
  return flipped;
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
  let shared: readonly string[] = [];
  try {
    await writeSwitches(request, { enabled: true, writes_enabled: true, assistant_enabled: true, personal_data_external: true });
    shared = await shareChatModel(request);
    await waitUntilAvailable(request);
  } catch (error) {
    const reason = await whyNotOpen(request).catch((failure: unknown) => String(failure));
    await putBack(request, before, shared);
    throw new Error(`The console assistant did not become available: ${String(error)}\n${reason}`);
  }
  return () => putBack(request, before, shared);
}

async function putBack(request: APIRequestContext, before: SwitchValues, shared: readonly string[]): Promise<void> {
  await writeSwitches(request, before);
  for (const id of shared) await setShared(request, id, false);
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
