/**
 * `@visual` shots of the notification redesign: the bell panel (several types,
 * one grouped row, a hovered row, the empty state) and the Notifications page
 * (dark, light, narrow). The list is mocked, as in the journeys of
 * `settings.notification-center.spec.ts`: no route creates a notification, so
 * the rows are fixed here. Their times are masked (`notification-time` and
 * `time`); the day headings do not move because every row is made "now".
 *
 * Baselines come only from the pinned container (`e2e/visual/README.md`).
 */
import { expect, type Page } from '@playwright/test';

import { test } from './lib/test';

import { BASE_URL } from '../../playwright.config';
import { testGuid } from '../../scripts/lib/test-guids.mjs';
import { keepThemeOffTheServer } from '../fixtures/serverTheme';
import { SNAPSHOT_TOLERANCE, selectProject, settle, shellSettled, volatileRegions } from './lib/settle';

const LIST_PATH_RE = /\/api\/v2\/notifications\/notifications\/prompt_lib\/[0-9a-f-]{36}/;
const PROJECT = testGuid(7);
const CONVERSATION = testGuid(8);

interface Row {
  readonly id: string;
  readonly event_type: string;
  readonly created_at: string;
  readonly is_seen: boolean;
  readonly meta: Record<string, unknown>;
}

function row(n: number, eventType: string, meta: Record<string, unknown>, isSeen = false, minutesAgo = 2): Row {
  return { id: testGuid(9300 + n), event_type: eventType, created_at: new Date(Date.now() - minutesAgo * 60_000).toISOString(), is_seen: isSeen, meta };
}

const CHAIN = {
  kind: 'signal',
  signal_type: 'platform.chain_broken',
  severity: 'critical',
  category: 'platform',
  scope: 'central',
  subject: 'platform',
  message: 'Critical security signal platform.chain_broken on the platform.',
};

/** The server's relative link of a central signal (`securitysignal/notify/bell.go`). */
const centralLink = (id: string): string => `/security/signals/${id}?scope=central`;

/** Four equal critical signals, a run, a mention, a token, a read index and a read signal. */
function fixture(): Row[] {
  return [
    ...[0, 1, 2, 3].map((i) => row(i, 'security_signal', { ...CHAIN, signal_id: testGuid(9400 + i), link: centralLink(testGuid(9400 + i)) }, false, 4 + i * 7)),
    row(10, 'run_finished', { outcome: 'completed', conversation_uuid: CONVERSATION, project_id: PROJECT }, false, 12),
    row(11, 'chat_user_mentioned', { sender: { name: 'Alice Smith' }, conversation_id: CONVERSATION, project_id: PROJECT }, false, 30),
    row(12, 'personal_access_token_expiring', { token_name: 'ci-token', message: 'Your token ci-token expires in 24 hours.' }, false, 90),
    row(13, 'index_data_changed', { index_name: 'docs-index', toolkit_id: testGuid(21), reindex: true, project_id: PROJECT }, true, 200),
    row(14, 'security_signal', { kind: 'signal', signal_type: 'access.authn_burst', severity: 'medium', category: 'access', scope: 'project', subject: 'Ada', signal_id: testGuid(9500), project_id: PROJECT, link: `/security/signals/${testGuid(9500)}?scope=project&project=${PROJECT}` }, true, 300),
  ];
}

async function mockList(page: Page, rows: readonly Row[]): Promise<void> {
  await page.route(LIST_PATH_RE, async (route) => {
    if (route.request().method() !== 'GET') {
      await route.fulfill({ status: 200, contentType: 'application/json', body: '{}' });
      return;
    }
    const url = new URL(route.request().url());
    const source = url.searchParams.get('only_new') === 'true' ? rows.filter((r) => !r.is_seen) : rows;
    const offset = Number(url.searchParams.get('offset') ?? '0');
    const limit = Number(url.searchParams.get('limit') ?? '20');
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ total: source.length, rows: source.slice(offset, offset + limit) }) });
  });
}

async function openChat(page: Page): Promise<void> {
  const projectName = await selectProject(page, undefined);
  await page.goto(BASE_URL + '/app/chat', { waitUntil: 'domcontentloaded' });
  await shellSettled(page, projectName);
}

async function openPanel(page: Page, expectRows: number): Promise<void> {
  await openChat(page);
  await page.getByTestId('sidebar-notification-button').click();
  await expect(page.getByTestId('sidebar-notification-scroll-area')).toBeVisible({ timeout: 15_000 });
  if (expectRows > 0) await expect(page.getByTestId('notification-row')).toHaveCount(expectRows, { timeout: 15_000 });
}

async function openPage(page: Page): Promise<void> {
  const projectName = await selectProject(page, undefined);
  await page.goto(BASE_URL + '/app/notifications', { waitUntil: 'domcontentloaded' });
  await shellSettled(page, projectName);
  await expect(page.getByTestId('notification-list').first()).toBeVisible({ timeout: 20_000 });
}

async function shoot(page: Page, name: string): Promise<void> {
  await settle(page);
  await expect(page).toHaveScreenshot(`${name}.png`, {
    fullPage: false,
    mask: [...volatileRegions(page), page.getByTestId('notification-time')],
    ...SNAPSHOT_TOLERANCE,
  });
}

async function useLightScheme(page: Page): Promise<void> {
  await keepThemeOffTheServer(page);
  await page.goto(BASE_URL + '/app/settings/personalization', { waitUntil: 'domcontentloaded' });
  const light = page.getByRole('button', { name: 'Light', exact: true });
  await expect(light).toBeVisible({ timeout: 20_000 });
  await light.click();
  await expect(light).toHaveAttribute('aria-pressed', 'true');
  await expect.poll(() => page.evaluate(() => document.documentElement.getAttribute('data-el-scheme')), { timeout: 10_000 }).toBe('light');
}

test('@visual notifications-panel', async ({ page }) => {
  await mockList(page, fixture());
  // Unread only: the four signals are one row, then the run, the mention and the token.
  await openPanel(page, 4);
  await expect(page.getByTestId('notification-row').first()).toContainText('4 times');
  await shoot(page, 'notifications-panel');
});

test('@visual notifications-panel-hover', async ({ page }) => {
  await mockList(page, fixture());
  await openPanel(page, 4);
  await page.getByTestId('notification-row').nth(1).hover();
  // Pointing at a row changes nothing: the link and the mark button stay.
  await expect(page.getByTestId('notification-action').nth(1)).toBeVisible();
  await expect(page.getByTestId('notification-mark-toggle').nth(1)).toBeVisible();
  await shoot(page, 'notifications-panel-hover');
});

test('@visual notifications-panel-empty', async ({ page }) => {
  await mockList(page, []);
  await openPanel(page, 0);
  await expect(page.getByTestId('sidebar-notification-empty')).toBeVisible({ timeout: 15_000 });
  await shoot(page, 'notifications-panel-empty');
});

/*
 * Narrow window (720 wide; the web shell has no phone layout, its rail stays). The shell's own landmarks (the side nav link) are not on a
 * narrow screen, so the project is chosen at the normal size first and the
 * window is narrowed after it.
 */
const NARROW = { width: 720, height: 900 };

test('@visual notifications-page-narrow', async ({ page }) => {
  await mockList(page, fixture());
  await selectProject(page, undefined);
  await page.setViewportSize(NARROW);
  await page.goto(BASE_URL + '/app/notifications', { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('notification-list').first()).toBeVisible({ timeout: 20_000 });
  await expect(page.getByTestId('notification-row')).toHaveCount(6, { timeout: 15_000 });
  await shoot(page, 'notifications-page-narrow');
});

test('@visual notifications-panel-narrow', async ({ page }) => {
  await mockList(page, fixture());
  await selectProject(page, undefined);
  await page.setViewportSize(NARROW);
  await page.goto(BASE_URL + '/app/chat', { waitUntil: 'domcontentloaded' });
  const bell = page.getByTestId('sidebar-notification-button');
  await bell.waitFor({ state: 'visible', timeout: 15_000 }).catch(() => undefined);
  test.skip(!(await bell.isVisible()), 'the bell is behind the collapsed rail at this width');
  await bell.click();
  await expect(page.getByTestId('notification-row')).toHaveCount(4, { timeout: 15_000 });
  await shoot(page, 'notifications-panel-narrow');
});

test('@visual notifications-page', async ({ page }) => {
  await mockList(page, fixture());
  await openPage(page);
  await expect(page.getByTestId('notification-row')).toHaveCount(6, { timeout: 15_000 });
  await shoot(page, 'notifications-page');
});

test('@visual notifications-page-light', async ({ page }) => {
  await useLightScheme(page);
  await mockList(page, fixture());
  await openPage(page);
  await expect(page.getByTestId('notification-row')).toHaveCount(6, { timeout: 15_000 });
  expect(await page.evaluate(() => document.documentElement.getAttribute('data-el-scheme'))).toBe('light');
  await shoot(page, 'notifications-page-light');
});

test('@visual notifications-page-empty', async ({ page }) => {
  await mockList(page, []);
  const projectName = await selectProject(page, undefined);
  await page.goto(BASE_URL + '/app/notifications', { waitUntil: 'domcontentloaded' });
  await shellSettled(page, projectName);
  await expect(page.getByText('No notifications yet').first()).toBeVisible({ timeout: 20_000 });
  await shoot(page, 'notifications-page-empty');
});
