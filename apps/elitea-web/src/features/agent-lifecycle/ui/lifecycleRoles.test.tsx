/**
 * The dialogs of an agent's lifecycle take their spacing from the scale and
 * their colours from the theme roles (ADR-0062 stage 4): the ⋮ menu, Publish,
 * Request publish, Fork, Release history, Governance and Import.
 */
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { AgentAttestation, AgentChangeRequest, AgentRegistryRecord, ApplicationRelease } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';
import { server } from '@/test/setup';

import { renderWithProviders } from '../__tests__/testUtils';
import type { ReadImportResult } from '../lib/importTypes';
import { EntityLifecycleControls } from './EntityLifecycleControls';
import { EntityLifecycleMenu } from './EntityLifecycleMenu';
import { ForkEntityDialog } from './ForkEntityDialog';
import { GovernanceDialog } from './GovernanceDialog';
import { ImportDialog } from './ImportDialog';
import { PublishVersionDialog } from './PublishVersionDialog';
import { ReleaseHistoryDialog } from './ReleaseHistoryDialog';
import { RequestPublishDialog } from './RequestPublishDialog';

const id = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;
const CORE = '/api/v2/elitea_core';
const PROJECT = id(2);
const AGENT = id(7);
const VERSION = id(11);
const CHANGE = id(41);

const styleOf = (element: Element | null | undefined): CSSStyleDeclaration => getComputedStyle(element as Element);
/** Read from the rule: jsdom does not give the sides of a `padding` or `margin` that is a `calc()`. */
const expectRule = (element: Element | null | undefined, rule: string): void => expect(rulesOf(element as Element)).toContain(rule);
const colour = (role: string): string => `color: var(--el-palette-role-${role});`;

const registry: AgentRegistryRecord = {
  project_id: PROJECT, application_id: AGENT, application_name: 'Audit Agent', business_owner_id: id(4), technical_owner_id: id(4),
  risk_tier: 'medium', intended_use: 'Answers audit questions.', out_of_scope_use: '', data_classes: [], certification_state: 'suspended',
  certified_release_id: null, certified_at: null, recertify_by: null, state_reason: '', state_changed_at: '2026-10-29T09:00:00Z',
  suspension_id: null, circuit_breaker: {}, updated_at: '2026-10-29T09:00:00Z',
};
const change: AgentChangeRequest = {
  id: CHANGE, application_id: AGENT, kind: 'release', state: 'submitted', risk_tier: 'medium', candidate_version_id: VERSION,
  candidate_revision_id: id(3), version_name: 'v2', category: 'Development', summary: 'Adds the refund policy.', proposed_by: id(4),
  self_approved: false, required_approvals: 1, required_governance_approvals: 0, gate_id: id(12),
  gate: { id: id(12), state: 'failed', failures: ['gate_regression'], overridden: false }, override_reason: '', overridden_by: null,
  overridden_at: null, current_release_id: id(5), release_id: null, decided_by: null, decided_at: null, decision_reason: '',
  created_at: '2026-10-29T09:00:00Z', submitted_at: '2026-10-29T09:01:00Z', published_at: null, approvals: [],
};
const attestation: AgentAttestation = {
  id: id(61), kind: 'legal', custom_kind: '', subject_type: 'agent', subject_id: AGENT, attester: 'Legal team', attester_user_id: null,
  valid_until: null, evidence_url: '', note: 'Reviewed.', recorded_by: id(4), created_at: '2026-10-29T09:00:00Z', revoked_at: null,
  revoked_by: null, revoke_reason: '', valid: true,
};
const release: ApplicationRelease = {
  id: id(6), application_id: AGENT, application_version_id: VERSION, source_version_id: VERSION, name: 'v2', definition_digest: 'a'.repeat(64),
  state: 'published', is_published_release: true, published_by: id(4), created_at: '2026-10-28T09:15:02Z', withdrawn_at: null, withdrawn_by: null,
};
const revision = { id: id(71), revision: 1, kind: 'baseline', actor_id: id(4), created_at: '2026-10-28T09:00:00Z', snapshot: {}, diff: [] };

const list = (rows: readonly unknown[]) => () => HttpResponse.json({ rows, total: rows.length });

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get(`${CORE}/agent_registry/prompt_lib/:p/:a`, () => HttpResponse.json(registry)),
    http.get(`${CORE}/change_requests/prompt_lib/:p/:a`, list([change])),
    http.get(`${CORE}/change_requests/prompt_lib/:p/:a/:c`, () => HttpResponse.json(change)),
    http.get(`${CORE}/release_gates/prompt_lib/:p/:a/:g`, () => HttpResponse.json({ ...change.gate, outcome: [], failures: [], suites: [], runs: [] })),
    http.get('*/agent_attestations/prompt_lib/:p', list([attestation])),
    http.get(`${CORE}/permission_trimming/prompt_lib/:p`, () => HttpResponse.json({ window_days: 30, since: '2026-09-29T00:00:00Z', items: [] })),
    http.get('*/application_releases/prompt_lib/:p/:a', list([release])),
    http.get('*/application_releases/prompt_lib/:p/:a/:r', () =>
      HttpResponse.json({ ...release, definition: {}, toolkit_pins: [], previous_release_id: null, changes: [] }),
    ),
    http.get('*/version_revisions/prompt_lib/:p/:a/:v', list([revision])),
  );
});
afterEach(() => resetGeneratedClient());

describe('the lifecycle menu', () => {
  it('has the scale and the text role in the name of a group, and the scale after an icon', async () => {
    renderWithProviders(<EntityLifecycleMenu isPublished={false} onShareEntity={vi.fn()} testIdPrefix="agent" />);
    await userEvent.click(screen.getByTestId('agent-lifecycle-menu-button'));
    const group = screen.getByText('VERSION');
    expectRule(group, `padding-top: ${spacingStep(1)};`);
    expectRule(group, `padding-bottom: ${spacingStep(0.5)};`);
    expectRule(group, `padding-left: ${spacingStep(2)};`);
    expectRule(group, `padding-right: ${spacingStep(2)};`);
    expectRule(group, colour('text'));
    expectRule(screen.getByTestId('agent-share-entity-menuitem').querySelector('svg'), `margin-right: ${spacingStep(1.5)};`);
  });

  it('has the scale between a message and the button of the menu', () => {
    renderWithProviders(
      <EntityLifecycleControls entity="agents" projectId={PROJECT} projects={[]} entityId={AGENT} entityName="Audit Agent" tab="all" activeVersionId={VERSION} activeVersionStatus="draft" />,
    );
    expect(styleOf(screen.getByTestId('agent-lifecycle-menu-button').parentElement).gap).toBe(spacingStep(0.5));
  });
});

describe('the dialogs of a version', () => {
  it('has the scale in Publish: between its parts, between the steps and above a list of findings', () => {
    renderWithProviders(
      <PublishVersionDialog
        open
        validation={{ status: 'WARN', criticalIssues: [], warnings: [{ id: 'w1', text: 'No description.' }], recommendations: [] }}
        isValidating={false}
        isPublishing={false}
        error={undefined}
        onClose={vi.fn()}
        onValidate={vi.fn()}
        onPublish={vi.fn()}
      />,
    );
    const steps = screen.getByTestId('publish-step').parentElement;
    expect(styleOf(steps).gap).toBe(spacingStep(3));
    expect(styleOf(steps?.parentElement).gap).toBe(spacingStep(1.5));
    expectRule(screen.getByText('Warnings').parentElement, `margin-top: ${spacingStep(1.5)};`);
  });

  it('has the scale in Request publish', () => {
    renderWithProviders(<RequestPublishDialog open projectId={PROJECT} applicationId={AGENT} versionId={VERSION} riskTier="medium" onClose={vi.fn()} />);
    const content = screen.getByText(/publishing needs an approved change request/).parentElement;
    expect(styleOf(content).gap).toBe(spacingStep(1.5));
    expectRule(content, `padding-top: ${spacingStep(1)};`);
  });

  it('has the scale in Fork', () => {
    renderWithProviders(
      <ForkEntityDialog open entityName="Audit Agent" entityType="agent" sourceProjectId={undefined} projects={[]} preview={undefined} previewLoading={false} previewFailed={false} onRetryPreview={vi.fn()} isForking={false} error={undefined} onClose={vi.fn()} onFork={vi.fn()} onOpenCopy={vi.fn()} />,
    );
    expect(styleOf(screen.getByTestId('fork-entity-name').parentElement).gap).toBe(spacingStep(1));
  });

  it('has the scale in Release history: under the tabs, above the changes and under a revision', async () => {
    renderWithProviders(<ReleaseHistoryDialog open projectId={PROJECT} applicationId={AGENT} versionId={VERSION} onClose={vi.fn()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Changes' }));
    const changes = await screen.findByTestId('release-changes');
    expectRule(changes, `padding-top: ${spacingStep(2)};`);
    expectRule(changes.parentElement, `padding-top: ${spacingStep(2)};`);
    await userEvent.click(screen.getByRole('tab', { name: 'Revisions of this version' }));
    expectRule((await screen.findByTestId('revision-list')).firstElementChild, `padding-bottom: ${spacingStep(1.5)};`);
  });
});

describe('Governance', () => {
  const open = async (tab: string): Promise<void> => {
    renderWithProviders(<GovernanceDialog open projectId={PROJECT} applicationId={AGENT} onClose={vi.fn()} />);
    await userEvent.click(screen.getByTestId(`governance-tab-${tab}`));
  };

  it('has the scale under the banner, under the tabs and in the registry', async () => {
    await open('registry');
    const form = await screen.findByTestId('governance-registry');
    const summary = screen.getByTestId('registry-certification');
    expectRule(screen.getByTestId('governance-lapsed-banner'), `margin-bottom: ${spacingStep(1)};`);
    expectRule(form.parentElement, `padding-top: ${spacingStep(2)};`);
    expect(styleOf(form).gap).toBe(spacingStep(1.5));
    expect(styleOf(summary.nextElementSibling).gap).toBe(spacingStep(1.5));
    expect(styleOf(summary).columnGap).toBe(spacingStep(2));
    expect(styleOf(summary).rowGap).toBe(spacingStep(0.5));
  });

  it('has the scale between the change requests and between the buttons of a recertification', async () => {
    await open('changes');
    expect(styleOf(await screen.findByTestId('governance-change-requests')).gap).toBe(spacingStep(1.5));
    await userEvent.click(screen.getByTestId('start-recertification'));
    const buttons = screen.getByTestId('recertification-submit').parentElement;
    expect(styleOf(buttons).gap).toBe(spacingStep(1));
  });

  it('has the scale in one change request, its release gate and its actions', async () => {
    await open('changes');
    await userEvent.click(await screen.findByTestId(`change-request-open-${CHANGE}`));
    const actions = await screen.findByTestId('change-request-actions');
    expect(styleOf(screen.getByTestId('change-request-detail')).gap).toBe(spacingStep(1));
    expect(styleOf(screen.getByTestId('change-request-gate')).gap).toBe(spacingStep(0.5));
    expect(styleOf(screen.getByTestId('change-request-gate-state').parentElement).gap).toBe(spacingStep(1));
    expect(styleOf(actions).gap).toBe(spacingStep(1));
    expect(styleOf(screen.getByTestId('change-request-approve').parentElement).gap).toBe(spacingStep(1));
  });

  it('has the scale between the attestations and in the form that records one', async () => {
    await open('attestations');
    expect(styleOf(await screen.findByTestId('governance-attestations')).gap).toBe(spacingStep(1.5));
    await userEvent.click(screen.getByTestId('attestation-add'));
    expect(styleOf(screen.getByTestId('attestation-add-form')).gap).toBe(spacingStep(1.5));
    expect(styleOf(screen.getByTestId('attestation-save').parentElement).gap).toBe(spacingStep(1.5));
  });

  it('has the scale in the permission trimming', async () => {
    await open('trimming');
    expect(styleOf(await screen.findByTestId('governance-trimming')).gap).toBe(spacingStep(1.5));
  });
});

describe('Import', () => {
  const pending: ReadImportResult = {
    document: { applications: [{ entity: 'agents', name: 'Coordinator', description: 'Leads the work.', versions: [{ name: 'base', llm_settings: { model_name: 'gpt-large' } }] }] },
    skipped: [],
  };

  it('has the roles in the header, in the counts and in the reason why it waits', async () => {
    renderWithProviders(<ImportDialog pending={pending} isImporting onImport={vi.fn()} onClose={vi.fn()} testIdPrefix="agents" />);
    const header = within(await screen.findByTestId('agents-import-header'));
    const stat = screen.getByTestId('agents-import-stat-agents');
    expectRule(header.getByText('Agents to import'), colour('text'));
    expectRule(header.getByRole('heading', { name: 'Coordinator' }), colour('textMuted'));
    expectRule(header.getByText('Leads the work.'), colour('text'));
    expectRule(stat, 'border: 1px solid var(--el-palette-role-border);');
    expectRule(stat.querySelector('dt'), colour('text'));
    expectRule(stat.querySelector('dd'), colour('textMuted'));
    expectRule(screen.getByTestId('agents-import-reason'), colour('text'));
  });
});
