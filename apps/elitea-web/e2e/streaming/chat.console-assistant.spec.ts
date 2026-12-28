/**
 * Journey: the console assistant answers a REAL turn (ADR-0064 section 4, issue
 * 3831): the panel opens after a real sign-in, the worker runs the turn with the
 * scripted mock model, the assistant reads and plans through its grant, and the
 * person applies the plan on its page.
 *
 * It runs in the `chat-stream` project: the only stack with a worker and a
 * model, one worker at a time, which is also what the deployment-wide switch
 * `assistant_enabled` needs. The switch is put back in `finally`.
 *
 * The mock model decides nothing: each question carries the tool call it
 * scripts (`[[mock:call_tool call_console_tool {...}]]`, see `deploy/mock-llm`).
 * What is shown:
 *
 *  1. the assistant lists the people of the console: its grant reads as the person;
 *  1b. it reads the e-mail settings, and no relay login is in the answer;
 *  2. it plans a budget for a project; the plan shows as a card (title, steps,
 *     expiry) and nothing has changed yet;
 *  3. its own `apply_plan` is refused: the plan is still open afterwards;
 *  4. "Review plan" opens the plan's page in the console, which names the
 *     Console assistant as its maker, and the person applies the plan there with
 *     a typed name and a reason: the budget is now what the plan said;
 *  5. an answer with an outside image, an outside link and an HTML image shows
 *     none of them as such, and the browser requests nothing from outside; a link
 *     to a console page stays a link.
 *
 * The assistant also reads the e-mail settings (`read_platform`, view
 * `email_settings`); the answer says whether a relay login is set and holds no
 * login name and no password.
 */
import { expect, test, type Page } from '@playwright/test';

import { API_BASE } from '../fixtures/api';
import { checkA11y } from '../fixtures/axe';
import { openAssistantPanel, publishChatModel, turnAssistantOn, type PublishedModel } from '../fixtures/consoleAssistant';
import { confirmDangerousAction } from '../fixtures/dangerousAction';
import { DEFAULT_PROJECT_ID } from '../fixtures/project';
import { signInThroughOidc } from '../fixtures/session';
import { BASE_URL } from '../../playwright.config';

test.use({ storageState: { cookies: [], origins: [] } });

const GLOBAL_ADMIN = 'e2e-global-admin@autotest.local';
const SENTINEL = 'MOCKCALLTOOLEND';

// One publication of the platform model for both journeys, removed after them (also when it failed half way).
test.describe.configure({ mode: 'serial' });
let published: PublishedModel | undefined;

test.beforeAll(async ({ browser }) => {
  test.setTimeout(120_000);
  published = await publishChatModel(browser);
});

// Rows stay for the retry of a failed run and go after the last attempt (see publishChatModel).
let failed = false;
test.afterEach(({ page: _page }, testInfo) => {
  if (testInfo.status !== testInfo.expectedStatus) failed = true;
});
test.afterAll(async () => {
  const info = test.info();
  const keepForRetry = failed && info.retry < info.project.retries;
  if (!keepForRetry) await published?.remove();
});

/**
 * One question; resolves when the turn has ended. Each step that can fail
 * without a sign says which step it was and what the server answered: the start
 * of the turn (its status and body), the events of the run, and the end of the
 * turn (a failed turn names itself in the log).
 */
async function ask(page: Page, question: string): Promise<void> {
  await page.getByTestId('assistant-input').fill(question);
  const started = page.waitForResponse((r) => r.url().endsWith('/turns') && r.request().method() === 'POST', { timeout: 30_000 });
  await page.getByTestId('assistant-send').click();
  const response = await started;
  expect(response.status(), `the start of the turn answered ${String(response.status())}: ${(await response.text()).slice(0, 300)}`).toBe(202);
  const log = page.getByTestId('assistant-log');
  try {
    await expect(page.getByTestId('assistant-working')).toBeVisible({ timeout: 30_000 });
    await expect(page.getByTestId('assistant-working')).toHaveCount(0, { timeout: 120_000 });
  } catch (error) {
    throw new Error(`the run of "${question.slice(0, 40)}" did not end (events of the run, grant redemption, model call): ${String(error)}\nlog: ${(await log.innerText()).slice(-400)}`);
  }
  const text = await log.innerText();
  expect(text, `the turn of "${question.slice(0, 40)}" failed (the worker, its grant or the model): ${text.slice(-400)}`).not.toContain('could not finish this answer');
}

async function budgetRow(page: Page): Promise<string> {
  const response = await page.request.get(`${API_BASE}/elitea_core/project_budgets/console?limit=100`);
  expect(response.status()).toBe(200);
  const rows = ((await response.json()) as { rows: { project_id: string }[] }).rows;
  return JSON.stringify(rows.find((row) => row.project_id === DEFAULT_PROJECT_ID) ?? null);
}

async function planState(page: Page, planId: string): Promise<string> {
  const response = await page.request.get(`${API_BASE}/console/plans/${planId}`);
  expect(response.status()).toBe(200);
  return ((await response.json()) as { state: string }).state;
}

test('console assistant: it reads, plans, cannot apply, and the person applies the plan on its page', async ({
  page,
}) => {
  test.setTimeout(420_000);
  await signInThroughOidc(page, GLOBAL_ADMIN);
  const putBack = await turnAssistantOn(page);
  try {
    await openAssistantPanel(page, `${BASE_URL}/console/users`);
    await expect(page.getByTestId('assistant-refusal')).toHaveCount(0);
    await checkA11y(page);

    /* ── 1. it reads ───────────────────────────────────────────────── */
    await ask(
      page,
      'List the users [[mock:call_tool call_console_tool {"name":"read_users","arguments":{"view":"accounts"}}]]',
    );
    const log = page.getByTestId('assistant-log');
    await expect(log).toContainText(SENTINEL);
    await expect(log).not.toContainText('refused the call');

    // The e-mail settings: the answer holds what the platform says and no relay login (no login name, no password).
    await ask(
      page,
      'Read the e-mail settings [[mock:call_tool call_console_tool {"name":"read_platform","arguments":{"view":"email_settings"}}]]',
    );
    const emailAnswer = page.getByTestId('assistant-answer').last();
    await expect(emailAnswer).toContainText(SENTINEL);
    const emailText = await emailAnswer.innerText();
    expect(emailText, 'the call was refused').not.toContain('refused the call');
    // `sources` names the setting `username` and says where it comes from. What may not be there is a field that holds the login.
    expect(emailText, 'the e-mail settings carry a relay login').not.toMatch(/password|username\\*"\s*:/i);

    // The questions below go to the same panel after a finished turn: each answer must be its own, never a replay of the one before.

    /* ── 2. it plans ───────────────────────────────────────────────── */
    const limit = 5000 + Math.floor(Math.random() * 4000);
    const before = await budgetRow(page);
    await ask(
      page,
      `Set a budget [[mock:call_tool call_console_tool {"name":"plan_set_budget","arguments":{"project_id":"${DEFAULT_PROJECT_ID}","monthly_limit":${String(limit)}}}]]`,
    );
    const card = page.getByTestId('assistant-plan-card');
    await expect(card).toBeVisible({ timeout: 30_000 });
    await expect(page.getByTestId('assistant-plan-expires')).toContainText(
      'Nothing changes until you apply it on its page',
    );
    expect(await budgetRow(page), 'a plan changes nothing').toBe(before);

    /* ── 3. its own apply is refused ───────────────────────────────── */
    await page.getByTestId('assistant-plan-review').click();
    await expect(page.getByTestId('agent-plan-summary')).toBeVisible({ timeout: 30_000 });
    const planId = new URL(page.url()).pathname.split('/').pop() ?? '';
    expect(planId).toMatch(/^pl_[0-9a-f]{32}$/);
    // The panel stays open beside the page, and the question can go on there.
    await expect(page.getByTestId('assistant-panel')).toBeVisible();
    await ask(
      page,
      `Apply it [[mock:call_tool call_console_tool {"name":"apply_plan","arguments":{"plan_id":"${planId}"}}]]`,
    );
    await expect(log).toContainText(SENTINEL);
    expect(await planState(page, planId), 'the assistant applied nothing').toBe('ready');
    expect(await budgetRow(page)).toBe(before);

    /* ── 4. the person applies it on the page ──────────────────────── */
    await page.reload({ waitUntil: 'domcontentloaded' });
    await expect(page.getByTestId('agent-plan-state')).toHaveText('Open', { timeout: 30_000 });
    await expect(page.getByTestId('agent-plan-summary')).toContainText('Console assistant');
    const target = (await page.getByTestId('agent-plan-target').innerText()).trim();
    await page.getByTestId('agent-plan-decide').click();
    await confirmDangerousAction(page, target);
    await expect(page.getByTestId('agent-plan-state')).toHaveText('Applied', { timeout: 60_000 });
    const after = await budgetRow(page);
    expect(after, 'the budget after the apply').not.toBe(before);
    expect(after).toContain(String(limit));
  } finally {
    await putBack();
  }
});

test('console assistant: an answer shows no outside image and no outside link', async ({ page }) => {
  test.setTimeout(240_000);
  await signInThroughOidc(page, GLOBAL_ADMIN);
  const putBack = await turnAssistantOn(page);
  try {
    const outside: string[] = [];
    page.on('request', (request) => {
      if (request.url().includes('assistant-outside.invalid')) outside.push(request.url());
    });
    await openAssistantPanel(page, `${BASE_URL}/console/users`);
    await ask(page, 'Show me the chart [[mock:console_answer]]');
    const answer = page.getByTestId('assistant-answer').last();
    await expect(answer).toContainText('CONSOLE_ANSWER_END', { timeout: 60_000 });
    await expect(answer).toContainText('open the report');
    await expect(answer.locator('img')).toHaveCount(0);
    await expect(answer.locator('a')).toHaveCount(1);
    await expect(answer.locator('a')).toHaveAttribute('href', '/console/budgets');
    await expect(answer.getByTestId('assistant-answer-note')).toHaveCount(2);
    expect(outside, 'the browser asked for nothing outside').toEqual([]);
  } finally {
    await putBack();
  }
});
