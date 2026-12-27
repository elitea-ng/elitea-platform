/**
 * Journey: the approval of a critical plan for the client that made it, on the
 * page of the plan (ADR-0064 section 5, issue 3836).
 *
 * The plan and the two routes of the approval answer from the contract's shape
 * (the Go tests over PostgreSQL hold every refusal): opening the page approves
 * nothing, the request takes the typed name and a reason and sends the browser
 * to the sign-in of Main, and only the person's press of "Approve the plan"
 * after the return records the approval, with the flow it returned with. The
 * real sign-in, and the client's apply that follows, are in
 * `admin.agent-plan-approval.real.spec.ts`.
 */
import { test, expect } from '@playwright/test';

import { checkA11y } from '../../fixtures/axe';
import { confirmDangerousAction } from '../../fixtures/dangerousAction';
import { signInThroughOidc } from '../../fixtures/session';
import { BASE_URL } from '../../../playwright.config';

test.use({ storageState: { cookies: [], origins: [] } });

const PLAN_ID = 'pl_0123456789abcdef0123456789abcdef';
const FLOW = '0b5c3a52-6d0e-4d4e-9e27-0c1f0a4d9c11';
const PAGE = `/console/plans/${PLAN_ID}`;

type Status = 'none' | 'requested' | 'approved';

function plan(status: Status) {
  return {
    id: PLAN_ID,
    state: 'ready',
    decision: 'apply',
    tool: 'plan_example',
    client: 'e2e.admin.agent',
    via: 'mcp',
    level: 'critical',
    console_only: false,
    summary: 'Remove the model example-1.',
    target: 'example-1',
    people: null,
    projects: 3,
    slots: [],
    steps: [
      { index: 0, kind: 'k', summary: 'Remove the model.', danger: 'critical', console_only: false, grants_access: false, status: 'not_run', error_code: '', created_id: '' },
    ],
    diff: [{ step: 0, field: 'model', before: 'example-1' }],
    digest: 'a'.repeat(64),
    confirmation: null,
    approval: {
      available: true,
      status,
      flow: status === 'requested' ? FLOW : '',
      expires_at: status === 'approved' ? new Date(Date.now() + 300_000).toISOString() : null,
      client_name: 'Coding agent',
      granted_at: '2026-12-20T09:00:00Z',
    },
    outcome_code: '',
    created_at: new Date().toISOString(),
    expires_at: new Date(Date.now() + 1_800_000).toISOString(),
    closed_at: null,
  };
}

test('agent plan approval: opening approves nothing; the sign-in and one press approve', async ({ page }) => {
  test.setTimeout(120_000);
  await signInThroughOidc(page, 'e2e-admin@autotest.local');
  let status: Status = 'none';
  const writes: { path: string; body: unknown }[] = [];
  await page.route(`**/api/v2/console/plans/${PLAN_ID}`, (route) => route.fulfill({ json: plan(status) }));
  await page.route(`**/api/v2/console/plans/${PLAN_ID}/approval`, (route) => {
    writes.push({ path: 'approval', body: route.request().postDataJSON() });
    status = 'requested';
    // The mock identity provider of the stack signs the person in again at Main's own sign-in;
    // the journey stands on the return it ends with.
    return route.fulfill({ json: { url: `${PAGE}?fresh_flow=${FLOW}`, flow: FLOW, expires_at: new Date(Date.now() + 600_000).toISOString() } });
  });
  await page.route(`**/api/v2/console/plans/${PLAN_ID}/approval/complete`, (route) => {
    writes.push({ path: 'approval/complete', body: route.request().postDataJSON() });
    status = 'approved';
    return route.fulfill({ json: plan('approved') });
  });

  await page.goto(`${BASE_URL}${PAGE}`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('agent-plan-approval-client')).toHaveText('Coding agent', { timeout: 20_000 });
  await expect(page.getByTestId('agent-plan-approval-granted')).toBeVisible();
  await expect(page.getByTestId('agent-plan-approval-none')).toBeVisible();
  await checkA11y(page);
  expect(writes, 'opening the page approves nothing').toEqual([]);

  await page.getByTestId('agent-plan-approval-open').click();
  await expect(page.getByTestId('admin-dangerous-confirm')).toBeDisabled();
  expect(writes).toEqual([]);
  await confirmDangerousAction(page, 'example-1');

  // The return from the sign-in: the page offers the approval and records nothing by itself.
  await expect(page.getByTestId('agent-plan-approval-signed-in')).toBeVisible({ timeout: 20_000 });
  expect(writes.map((write) => write.path)).toEqual(['approval']);
  expect(writes[0]?.body).toEqual({ digest: 'a'.repeat(64), typed_name: 'example-1', reason_code: 'maintenance', reason: 'e2e journey' });

  await page.getByTestId('agent-plan-approval-complete').click();
  await expect(page.getByTestId('agent-plan-approval-approved')).toBeVisible();
  expect(writes[1]).toEqual({ path: 'approval/complete', body: { flow: FLOW } });
  await expect(page.getByTestId('agent-plan-approval-open')).toHaveCount(0);
});
