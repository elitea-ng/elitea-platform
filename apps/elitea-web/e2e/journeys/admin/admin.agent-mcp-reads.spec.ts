/**
 * Journey: a scripted MCP client signed in as every built-in administration
 * role and read; the browser shows what it left (ADR-0064 M0.10, issue 3819).
 *
 * The client is the Go program in `conformance/adminmcp`. It runs before this
 * project, on the same stack, and does the protocol: discovery, the native
 * sign-in with PKCE and `resource`, `tools/list` against the golden of each
 * role on two protocol versions, one read per area, refresh and revocation
 * (both ways), and the checks of the device list and of the Audit Trail through
 * the API. It keeps one session per person and writes who and which
 * (`ADMIN_MCP_EVIDENCE`, no credential in it). This journey is the other
 * side:
 *
 *  1. each kept session is in the administrator's drawer of its person, with
 *     the session name, the client and exactly the scopes the person granted;
 *  2. the Audit Trail, filtered to the rows an agent made, shows the client
 *     and the tools the client called;
 *  3. no page of the journey shows a credential of the native sign-in;
 *  4. the sessions are ended from the administrator's side, and an ended one
 *     is gone from the list of active sessions.
 *
 * There is no skip: without the evidence the journey fails and says which
 * command writes it.
 */
import { existsSync, readFileSync } from 'node:fs';

import { expect, test, type Page } from '@playwright/test';

import { API_BASE } from '../../fixtures/api';
import { openMuiSelect } from '../../fixtures/muiSelect';
import { ADMIN_MCP_EVIDENCE, BASE_URL } from '../../../playwright.config';

interface KeptSession {
  device_id: string;
  name: string;
  scopes: string[];
  tools: string[];
}

interface PersonaEvidence {
  role: string;
  email: string;
  sessions: { version: string; tools: string[] }[];
  kept?: KeptSession;
}

interface Evidence {
  client_id: string;
  personas: PersonaEvidence[];
}

/** The shape of a native access token, refresh token or authorization code. */
const CREDENTIAL = /eln(?:at|rt|ac)_[A-Za-z0-9_-]{43}/;

function readEvidence(): Evidence {
  if (!existsSync(ADMIN_MCP_EVIDENCE)) {
    throw new Error(
      `${ADMIN_MCP_EVIDENCE} is missing: run the conformance client first (ELITEA_ADMINMCP_EVIDENCE=<that path> ` +
        'go test -tags conformance ./... in conformance/adminmcp, against this stack)',
    );
  }
  return JSON.parse(readFileSync(ADMIN_MCP_EVIDENCE, 'utf8')) as Evidence;
}

async function expectNoCredential(page: Page, where: string): Promise<void> {
  const text = await page.locator('body').innerText();
  expect(CREDENTIAL.test(text), `${where} shows a credential`).toBe(false);
  expect(CREDENTIAL.test(await page.content()), `${where} holds a credential in its markup`).toBe(false);
}

test('MCP reads: the sessions the client kept are in the drawers, its rows are in the Audit Trail', async ({ page }) => {
  test.setTimeout(240_000);
  const evidence = readEvidence();
  const kept = evidence.personas.filter((persona) => persona.kept);

  // Every role that can grant something was run on both versions, and the
  // one that cannot (emergency_access) kept nothing: the evidence says so.
  expect(evidence.personas.length, 'the client ran no persona').toBeGreaterThan(0);
  for (const persona of evidence.personas) {
    if (persona.kept) expect(persona.sessions.map((s) => s.version), `${persona.role} sessions`).toEqual(['2026-07-28', '2025-06-18']);
    else expect(persona.role, 'only emergency_access keeps nothing').toBe('emergency_access');
  }
  expect(kept.length, 'no session was kept for the browser').toBeGreaterThan(0);

  /* ── 1. each kept session is in its person's drawer ─────────────────── */
  for (const persona of kept) {
    const session = persona.kept as KeptSession;
    await page.goto(`${BASE_URL}/admin/app/users`, { waitUntil: 'domcontentloaded' });
    await page.getByTestId('admin-users-search').fill(persona.email);
    // The search answers after a pause and moves the buttons of the row: click when only this row is left.
    await expect(page.getByRole('table').getByRole('row')).toHaveCount(2, { timeout: 20_000 });
    await page.getByRole('row').filter({ hasText: persona.email }).getByRole('button', { name: 'Devices' }).click();
    const row = page.getByTestId(`native-device-row-${session.device_id}`);
    await expect(row, `${persona.role}: the kept session in the drawer`).toBeVisible({ timeout: 15_000 });
    await expect(row).toContainText(session.name);
    await expect(row).toContainText('E2E Agent');
    for (const scope of session.scopes) await expect(row, `${persona.role}: scope ${scope}`).toContainText(scope);
    await expectNoCredential(page, `the drawer of ${persona.role}`);
  }

  /* ── 2. the Audit Trail shows the client and its tools ──────────────── */
  const listing = page.waitForRequest((r) => r.url().includes('/elitea_core/audit_traces/administration') && r.method() === 'GET');
  await page.goto(`${BASE_URL}/admin/app/audit`, { waitUntil: 'domcontentloaded' });
  await listing;
  await page.getByRole('tab', { name: 'Spans' }).click();
  await openMuiSelect(page.getByRole('combobox', { name: 'Made by' }));
  await page.getByRole('option', { name: 'Any agent' }).click();
  const filtered = page.waitForResponse(
    (r) => r.url().includes('/elitea_core/audit/administration') && new URL(r.url()).searchParams.get('via') === 'any_agent',
  );
  await page.getByRole('button', { name: 'Apply', exact: true }).click();
  expect((await filtered).status()).toBe(200);
  const rows = page.getByTestId('audit-span-row').filter({ hasText: 'Client: e2e.admin.agent' });
  await expect(rows.first(), 'a row of the client in the trail').toBeVisible({ timeout: 20_000 });
  await expect(rows.filter({ hasText: 'Tool: whoami' }).first()).toBeVisible();
  // Every row of the filtered list names the client: a row of a person has no agent details.
  await expect(page.getByTestId('audit-span-row').filter({ hasNot: page.getByTestId('audit-agent-details') })).toHaveCount(0);
  await expectNoCredential(page, 'the Audit Trail');

  /* ── 4. the administrator ends the kept sessions ────────────────────── */
  for (const persona of kept) {
    const session = persona.kept as KeptSession;
    const ended = await page.request.delete(`${API_BASE}/admin/native_devices/administration/${session.device_id}`);
    expect([200, 204], `ending ${persona.role}'s session: ${ended.status()}`).toContain(ended.status());
  }
  const listed = await page.request.get(`${API_BASE}/admin/native_devices/administration?client_id=${evidence.client_id}&state=active&limit=100`);
  expect(listed.status()).toBe(200);
  const body = await listed.text();
  for (const persona of kept) {
    expect(body.includes((persona.kept as KeptSession).device_id), `${persona.role}: the ended session is still active`).toBe(false);
  }
});
