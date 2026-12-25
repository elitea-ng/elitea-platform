/**
 * Agent lifecycle governance (ADR-0040, #1497): the tier-aware Publish
 * (Request publish), the 409 `change_request_required` fallback, the
 * governance dialog's approve and its refusals, and the lapsed banner. Every
 * test asserts the request that reached the server or the sentence the
 * server's answer produced.
 */
import { shortId } from '@/shared/ui/IdText';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { AgentChangeRequest, AgentRegistryRecord } from '@/shared/api/generated/model';
import { getGetPlatformSettingsMockHandler, getGetPlatformSettingsResponseMock } from '@/shared/api/generated/admin/admin.msw';
import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { EliteaApiError, configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';

import { lifecycleErrorMessage } from '../model/useEntityLifecycle';
import { EntityLifecycleControls } from '../ui/EntityLifecycleControls';
import { GovernanceDialog } from '../ui/GovernanceDialog';
import { renderWithProviders } from './testUtils';

const BASE = '/api/v2';
const PROJECT = '00000002-0000-4000-8001-000000000000';
const CORE = `${BASE}/elitea_core`;

const REGISTRY: AgentRegistryRecord = {
  project_id: '00000002-0000-4000-8001-000000000000',
  application_id: '00000007-0000-4000-8001-000000000000',
  application_name: 'Audit Agent',
  business_owner_id: '00000004-0000-4000-8001-000000000000',
  technical_owner_id: '00000004-0000-4000-8001-000000000000',
  risk_tier: 'medium',
  intended_use: 'Answers audit questions.',
  out_of_scope_use: '',
  data_classes: ['customer_pii'],
  certification_state: 'uncertified',
  certified_release_id: null,
  certified_at: null,
  recertify_by: null,
  state_reason: '',
  state_changed_at: '2026-10-29T09:00:00Z',
  suspension_id: null,
  circuit_breaker: {},
  updated_at: '2026-10-29T09:00:00Z',
};

const CHANGE: AgentChangeRequest = {
  id: '00000041-0000-4000-8001-000000000000',
  application_id: '00000007-0000-4000-8001-000000000000',
  kind: 'release',
  state: 'submitted',
  risk_tier: 'medium',
  candidate_version_id: '00000011-0000-4000-8001-000000000000',
  candidate_revision_id: '00000003-0000-4000-8001-000000000000',
  version_name: 'v2',
  category: 'Development',
  summary: 'Adds the refund policy.',
  proposed_by: '00000004-0000-4000-8001-000000000000',
  self_approved: false,
  required_approvals: 1,
  required_governance_approvals: 0,
  gate_id: '00000012-0000-4000-8001-000000000000',
  gate: { id: '00000012-0000-4000-8001-000000000000', state: 'failed', failures: ['gate_regression'], overridden: false },
  override_reason: '',
  overridden_by: null,
  overridden_at: null,
  current_release_id: '00000005-0000-4000-8001-000000000000',
  release_id: null,
  decided_by: null,
  decided_at: null,
  decision_reason: '',
  created_at: '2026-10-29T09:00:00Z',
  submitted_at: '2026-10-29T09:01:00Z',
  published_at: null,
  approvals: [],
};

let registry: AgentRegistryRecord;
let registryReads: number;
let calls: { url: string; body: unknown }[];

function refusal(code: string, status: number, extra: Record<string, unknown> = {}) {
  return HttpResponse.json({ error: code, code, message: `server text for ${code}`, ...extra }, { status });
}

beforeEach(() => {
  registry = { ...REGISTRY };
  registryReads = 0;
  calls = [];
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    // The author holds the publish right and publishing is open (issues 3466, 3553 gate the item on both).
    getPermissionListMockHandler([{ name: PERMISSIONS.applications.publish, enabled: true }]),
    getGetPlatformSettingsMockHandler(getGetPlatformSettingsResponseMock({ is_publish_blocked: false, publish_whitelist_project_ids: [] })),
    http.get(`${CORE}/agent_registry/prompt_lib/:p/:a`, () => {
      registryReads += 1;
      return HttpResponse.json(registry);
    }),
    http.post(`${CORE}/change_requests/prompt_lib/:p/:a`, async ({ request }) => {
      calls.push({ url: request.url, body: await request.json() });
      return HttpResponse.json({ ...CHANGE, state: 'draft', gate_id: null, gate: undefined }, { status: 201 });
    }),
    http.post(`${CORE}/change_requests/prompt_lib/:p/:a/:cr/submit`, ({ request }) => {
      calls.push({ url: request.url, body: null });
      return HttpResponse.json(CHANGE);
    }),
    http.get(`${CORE}/change_requests/prompt_lib/:p/:a`, () => HttpResponse.json({ total: 1, rows: [CHANGE] })),
    http.get(`${CORE}/change_requests/prompt_lib/:p/:a/:cr`, () => HttpResponse.json(CHANGE)),
    http.get(`${CORE}/release_gates/prompt_lib/:p/:a/:gate`, () =>
      HttpResponse.json({
        id: '00000012-0000-4000-8001-000000000000',
        application_id: '00000007-0000-4000-8001-000000000000',
        kind: 'change',
        candidate_version_id: '00000011-0000-4000-8001-000000000000',
        current_release_id: '00000005-0000-4000-8001-000000000000',
        baseline_version_id: '00000009-0000-4000-8001-000000000000',
        state: 'failed',
        suites: [],
        runs: [],
        outcome: [
          {
            dataset_id: '00000003-0000-4000-8001-000000000000',
            regression: true,
            criteria: [],
            regressed_cases: [
              { case_id: 'c1', name: 'Refund after 30 days', dimension_ids: ['00000005-0000-4000-8001-000000000000'], dimension_names: ['correct'] },
            ],
          },
        ],
        failures: [{ code: 'gate_regression', message: '1 case regressed on the regression suite.' }],
        created_by: '00000004-0000-4000-8001-000000000000',
        created_at: '2026-10-29T09:01:00Z',
        evaluated_at: '2026-10-29T09:05:00Z',
        override: null,
        blocks: true,
      }),
    ),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

function controls() {
  return (
    <EntityLifecycleControls
      entity="agents"
      projectId={PROJECT}
      projects={[{ id: '2', name: 'Team' }]}
      entityId="7"
      entityName="Audit Agent"
      tab="all"
      activeVersionId={'00000011-0000-4000-8001-000000000000'}
      activeVersionStatus="draft"
    />
  );
}

/** The tier decides what Publish opens, so the tests wait for its read to settle. */
async function registryRead(): Promise<void> {
  await waitFor(() => expect(registryReads).toBeGreaterThan(0));
  await new Promise((resolve) => setTimeout(resolve, 20));
}

async function fillRequest(user: ReturnType<typeof userEvent.setup>): Promise<void> {
  const dialog = await screen.findByTestId('request-publish-dialog');
  await user.type(within(dialog).getByTestId('request-publish-summary'), 'Adds the refund policy.');
  await user.type(within(dialog).getByTestId('publish-version-name'), 'v2');
  await user.click(within(dialog).getByRole('combobox'));
  await user.click(await screen.findByRole('option', { name: 'Development' }));
  await user.click(within(dialog).getByTestId('publish-terms-agree'));
}


/** The Publish item once the platform policy has answered: until then it renders disabled (issue 3553). */
async function enabledPublishItem(): Promise<HTMLElement> {
  await waitFor(() => expect(screen.getByTestId('agent-publish-menuitem')).not.toHaveAttribute('aria-disabled', 'true'));
  return screen.getByTestId('agent-publish-menuitem');
}

describe('Publish of a governed agent', () => {
  it('opens Request publish for tier medium, creates and submits a change request, and shows its state', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await registryRead();
    await user.click(screen.getByTestId('agent-lifecycle-menu-button'));
    await user.click(await enabledPublishItem());

    expect(screen.queryByTestId('publish-version-dialog')).not.toBeInTheDocument();
    await fillRequest(user);
    await user.click(screen.getByTestId('request-publish-submit'));

    expect(await screen.findByTestId('request-publish-outcome')).toHaveTextContent(
      `Change request #${shortId('00000041-0000-4000-8001-000000000000')} is Submitted. It needs 1 approval(s)`,
    );
    expect(calls[0]?.body).toEqual({
      kind: 'release',
      version_id: '00000011-0000-4000-8001-000000000000',
      version_name: 'v2',
      category: 'Development',
      summary: 'Adds the refund policy.',
    });
    expect(calls[1]?.url).toContain('/change_requests/prompt_lib/00000002-0000-4000-8001-000000000000/7/00000041-0000-4000-8001-000000000000/submit');
  });

  it('opens the same dialog when a direct publish answers 409 change_request_required', async () => {
    registry = { ...REGISTRY, risk_tier: 'low' };
    server.use(
      http.post(`${CORE}/publish_validate/prompt_lib/:p/:v`, () =>
        HttpResponse.json({ status: 'PASS', critical_issues: [], warnings: [], recommendations: [], validation_token: 'tok' }),
      ),
      http.post(`${CORE}/publish/prompt_lib/:p/:v`, () =>
        refusal('change_request_required', 409, { risk_tier: 'medium', required_approvals: 1 }),
      ),
    );
    const user = userEvent.setup();
    renderWithProviders(controls());
    await registryRead();
    await user.click(screen.getByTestId('agent-lifecycle-menu-button'));
    await user.click(await enabledPublishItem());
    await user.type(screen.getByTestId('publish-version-name'), 'v2');
    await user.click(screen.getByRole('combobox'));
    await user.click(await screen.findByRole('option', { name: 'Development' }));
    await user.click(screen.getByTestId('publish-terms-agree'));
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await screen.findByTestId('publish-validation-status');
    await user.click(screen.getByRole('button', { name: 'Publish' }));

    expect(await screen.findByTestId('request-publish-dialog')).toBeInTheDocument();
    expect(screen.queryByText(/change_request_required/)).not.toBeInTheDocument();
  });
});

describe('refusal messages', () => {
  const error = (code: string, extra: Record<string, unknown> = {}) =>
    new EliteaApiError({ kind: 'http', status: 409, url: '/x', body: { error: code, code, message: 'm', ...extra } });

  it.each([
    ['self_approval_refused', 'You proposed this change, so someone else must approve it.'],
    ['approver_role_required', 'At this risk tier an approval must come from someone with the governance role.'],
    ['change_request_required', 'This agent’s risk tier needs an approved change request before it is published. Request publish instead.'],
    ['agent_certification_lapsed', 'This agent’s certification has lapsed, so its runs are refused until it is recertified.'],
  ])('%s reads as a sentence, not a code', (code, text) => {
    expect(lifecycleErrorMessage(error(code))).toBe(text);
  });

  it('names the failures of a failed gate and the missing attestations', () => {
    expect(lifecycleErrorMessage(error('release_gate_failed', { failures: ['gate_regression'] }))).toContain(
      '(gate_regression)',
    );
    expect(lifecycleErrorMessage(error('attestation_missing', { missing: ['legal', 'model_risk'] }))).toContain(
      '(legal, model_risk)',
    );
  });
});

describe('Governance dialog', () => {
  async function openChange(user: ReturnType<typeof userEvent.setup>): Promise<void> {
    renderWithProviders(
      <GovernanceDialog
        open
        projectId={PROJECT}
        applicationId={'00000007-0000-4000-8001-000000000000'}
        onClose={() => {}}
      />,
    );
    await user.click(screen.getByTestId('governance-tab-changes'));
    await user.click(await screen.findByTestId('change-request-open-00000041-0000-4000-8001-000000000000'));
    await screen.findByTestId('change-request-detail');
  }

  it('shows the gate failures and the regressed cases by name', async () => {
    const user = userEvent.setup();
    await openChange(user);
    expect(screen.getByTestId('change-request-gate-state')).toHaveTextContent('Failed');
    expect(await screen.findByTestId('change-request-gate-failures')).toHaveTextContent(
      '1 case regressed on the regression suite.',
    );
    // The regressed dimension is named, not shown by its id (issue 4164).
    expect(screen.getByTestId('change-request-gate-regressions')).toHaveTextContent('Refund after 30 days · correct');
  });

  it('approves with the note, and says so when that approval published the version', async () => {
    let approved: unknown;
    server.use(
      http.post(`${CORE}/change_requests/prompt_lib/:p/:a/:cr/approve`, async ({ request }) => {
        approved = await request.json();
        return HttpResponse.json({
          change_request: { ...CHANGE, state: 'published' },
          complete: true,
          published: { version_id: '00000015-0000-4000-8001-000000000000', release_id: '00000006-0000-4000-8001-000000000000', version_name: 'v2' },
        });
      }),
    );
    const user = userEvent.setup();
    await openChange(user);
    await user.type(screen.getByTestId('change-request-note'), 'Looks right');
    await user.click(screen.getByTestId('change-request-approve'));
    expect(await screen.findByTestId('change-request-outcome')).toHaveTextContent('version v2 is published');
    expect(approved).toEqual({ note: 'Looks right' });
  });

  it('shows a refused approval as its sentence', async () => {
    server.use(
      http.post(`${CORE}/change_requests/prompt_lib/:p/:a/:cr/approve`, () => refusal('self_approval_refused', 403)),
    );
    const user = userEvent.setup();
    await openChange(user);
    await user.click(screen.getByTestId('change-request-approve'));
    expect(await screen.findByTestId('change-request-error')).toHaveTextContent(
      'You proposed this change, so someone else must approve it.',
    );
  });

  it('sends the gate override reason, capped at 200 characters', async () => {
    let body: unknown;
    server.use(
      http.post(`${CORE}/change_requests/prompt_lib/:p/:a/:cr/gate_override`, async ({ request }) => {
        body = await request.json();
        return HttpResponse.json({ ...CHANGE, gate: { ...CHANGE.gate, overridden: true } });
      }),
    );
    const user = userEvent.setup();
    await openChange(user);
    await user.click(screen.getByTestId('change-request-override-reason'));
    await user.paste('x'.repeat(250));
    await user.click(screen.getByTestId('change-request-override'));
    await waitFor(() => expect(body).toEqual({ reason: 'x'.repeat(200) }));
  });

  it('warns when the certification lapsed', async () => {
    registry = { ...REGISTRY, certification_state: 'suspended' };
    renderWithProviders(
      <GovernanceDialog
        open
        projectId={PROJECT}
        applicationId={'00000007-0000-4000-8001-000000000000'}
        onClose={() => {}}
      />,
    );
    expect(await screen.findByTestId('governance-lapsed-banner')).toHaveTextContent('agent_certification_lapsed');
  });
});
