/**
 * Journey: an administrator manages an export sink from the console
 * (ADR-0058 section 6, E4.17 issue 2666).
 *
 * On Console › Security signals › Export the administrator:
 *
 *  1. creates a webhook sink to a local receiver (`oidc.localhost`, the one
 *     host of the stack's target allowlist) and sends a test event, which
 *     the audit export's egress guard refuses because the address is
 *     private: the page shows that outcome;
 *  2. edits its filter, which the server stores;
 *  3. asks for a backfill without a reason, which the form refuses before
 *     sending, and the route refuses the same request
 *     (`backfill_reason_required`);
 *  4. deletes the sink.
 *
 * Throughout, the HMAC secret the administrator typed appears in no response
 * the page received: the routes name the secrets that are set, never a value.
 */
import { expect, test, type Page } from '@playwright/test';

import { API_BASE, AUTOTEST_PREFIX } from '../../fixtures/api';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

test.use({ storageState: STORAGE_STATE.admin });

const SINKS = `${API_BASE}/console/audit_export/sinks`;
/**
 * The local receiver: the one host of the stack's sink target allowlist
 * (deploy/e2e-audit-export/allowed-targets.json). Plain http needs the
 * sink's own egress allowlist to name it.
 */
const RECEIVER = 'http://oidc.localhost:8099/in';
const RECEIVER_HOST = 'oidc.localhost';

interface SinkRow {
  readonly id: string;
  readonly name: string;
  readonly filter: { readonly sources?: readonly string[] };
}

/** Every response body the page received from the API, as text. */
function recordResponses(page: Page): string[] {
  const bodies: string[] = [];
  page.on('response', (response) => {
    if (!response.url().includes('/api/v2/')) return;
    void response
      .text()
      .then((text) => bodies.push(text))
      .catch(() => undefined);
  });
  return bodies;
}

async function findSink(page: Page, name: string): Promise<SinkRow | undefined> {
  const listed = await page.request.get(SINKS);
  expect(listed.status(), await listed.text()).toBe(200);
  const body = (await listed.json()) as { sinks: SinkRow[] };
  return body.sinks.find((sink) => sink.name === name);
}

test('an administrator creates, edits, backfills and deletes an export sink, and never receives its secret', async ({
  page,
}) => {
  test.setTimeout(180_000);
  const name = `${AUTOTEST_PREFIX}sink_${String(Date.now()).slice(-8)}`;
  const secret = `e2e-hmac-${String(Date.now())}-secret-of-32-bytes-or-more`;
  const bodies = recordResponses(page);
  const backfillRequests: string[] = [];
  page.on('request', (request) => {
    if (request.url().includes('/backfill')) backfillRequests.push(request.url());
  });

  try {
    await page.goto(`${BASE_URL}/console/security/signals/export`, { waitUntil: 'domcontentloaded' });
    await expect(page.getByTestId('security-export')).toBeVisible({ timeout: 30_000 });

    /* ── create ────────────────────────────────────────────────────────── */
    await page.getByTestId('security-export-add').click();
    const dialog = page.getByTestId('sink-dialog');
    await expect(dialog.getByTestId('sink-identity-mode')).toBeVisible({ timeout: 20_000 });
    await dialog.getByTestId('sink-name').fill(name);
    await dialog.getByTestId('sink-target').fill(RECEIVER);
    await dialog.getByTestId('sink-egress-allowlist').fill(RECEIVER_HOST);
    await dialog.getByTestId('sink-secret-hmac_keys-input').fill(secret);
    // Under a pseudonymous deployment default an identified sink asks for a reason.
    if (await dialog.getByTestId('sink-reason').isVisible()) {
      await dialog.getByTestId('sink-reason').fill('E2E receiver of the export sink journey');
    }
    await dialog.getByRole('button', { name: 'Save' }).click();
    const row = page.getByTestId(`security-export-sink-${name}`);
    await expect(row).toBeVisible({ timeout: 20_000 });

    // The receiver's address is private (the container network, or loopback
    // on the native stack), and an administrator sink never reaches a private
    // address: the egress guard refuses the send, and the page shows why.
    await row.getByTestId('security-export-test').click();
    const result = row.getByTestId('security-export-test-result');
    await expect(result).toHaveAttribute('data-outcome', 'failed', { timeout: 20_000 });
    await expect(result).toContainText('the egress guard refused the destination');

    /* ── edit the filter ───────────────────────────────────────────────── */
    await row.getByTestId('security-export-edit').click();
    const edit = page.getByTestId('sink-dialog');
    await expect(edit.getByTestId('sink-secret-hmac_keys-state')).toHaveText('Set', { timeout: 20_000 });
    await edit.getByTestId('sink-filter-sources').fill('security_audit');
    await edit.getByRole('button', { name: 'Save' }).click();
    await expect(edit).toBeHidden({ timeout: 20_000 });
    await expect.poll(async () => (await findSink(page, name))?.filter.sources).toEqual(['security_audit']);

    /* ── a backfill without a reason ───────────────────────────────────── */
    await row.getByTestId('security-export-backfill').click();
    const backfill = page.getByTestId('sink-backfill-dialog');
    const hourAgo = new Date(Date.now() - 3600_000);
    const local = new Date(hourAgo.getTime() - hourAgo.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
    await backfill.getByTestId('sink-backfill-from').fill(local);
    await backfill.getByRole('button', { name: 'Backfill' }).click();
    await expect(backfill).toContainText('(backfill_reason_required)');
    expect(backfillRequests, 'the form sends no backfill without a reason').toEqual([]);
    const sink = await findSink(page, name);
    expect(sink).toBeDefined();
    const refused = await page.request.post(`${SINKS}/${sink!.id}/backfill`, {
      data: { from: hourAgo.toISOString(), reason: '' },
    });
    expect(refused.status()).toBe(400);
    expect(((await refused.json()) as { code: string }).code).toBe('backfill_reason_required');
    await page.keyboard.press('Escape');
    await expect(backfill).toBeHidden();

    /* ── delete ────────────────────────────────────────────────────────── */
    await row.getByTestId('security-export-delete').click();
    await page.getByTestId('sink-delete-dialog').getByRole('button', { name: 'Delete' }).click();
    await expect(row).toBeHidden({ timeout: 20_000 });
    expect(await findSink(page, name)).toBeUndefined();

    /* ── no secret in any answer ───────────────────────────────────────── */
    expect(bodies.length).toBeGreaterThan(0);
    expect(bodies.filter((text) => text.includes(secret))).toEqual([]);
  } finally {
    const left = await findSink(page, name).catch(() => undefined);
    if (left !== undefined) await page.request.delete(`${SINKS}/${left.id}`);
  }
});
