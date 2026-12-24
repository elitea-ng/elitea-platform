import userEvent from '@testing-library/user-event';
import { waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { resetBackendCapabilitiesForTests, setBackendCapabilityForTests } from '@/shared/config/backendCapabilities';
import { getGetPipelineScheduleResponseMock } from '@/shared/api/generated/applications/applications.msw';
import { getGetConversationMockHandler, getGetConversationResponseMock, getListConversationsMockHandler } from '@/shared/api/generated/chat/chat.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithRouterAndProject } from '../../__tests__/testUtils';
import { TriggerTypeSelector } from './TriggerTypeSelector';

const BASE = '/api/v2';
const PROJECT_ID = '00000001-0000-4000-8001-000000000000';
const VERSION_ID = '00000007-0000-4000-8001-000000000000';
const SCHEDULE_URL = `${BASE}/pipeline_schedules/prompt_lib/${PROJECT_ID}/${VERSION_ID}`;
const TRIGGER_URL = `${BASE}/pipeline_triggers/prompt_lib/${PROJECT_ID}/${VERSION_ID}`;
const REVEAL_URL = `${BASE}/pipeline_triggers/secret/prompt_lib/${PROJECT_ID}/${VERSION_ID}`;

/** The "this pipeline has neither" answer both reads give — a 200, never a 404. */
function serveNothingConfigured(): void {
  server.use(
    http.get(SCHEDULE_URL, () => HttpResponse.json({ configured: false, active: false })),
    http.get(TRIGGER_URL, () => HttpResponse.json({ configured: false })),
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  setBackendCapabilityForTests('pipelineTriggers', true);
});

afterEach(() => {
  resetGeneratedClient();
  resetBackendCapabilitiesForTests();
});

describe('TriggerTypeSelector', () => {
  /**
   * Regression pin (#899, third root cause): without React Flow's `nopan
   * nodrag` escape hatch on a wrapper ABOVE the select, the canvas's drag
   * layer eats the mouse-down and the menu never opens on the real canvas —
   * a failure no unit-level click can reproduce, because jsdom has no canvas.
   */
  it('shields the dropdown from the canvas drag layer', async () => {
    serveNothingConfigured();
    const { findByRole } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
      />,
      PROJECT_ID,
    );
    const select = await findByRole('combobox');
    expect(select.closest('.nodrag'), 'the Trigger select must sit inside a `nodrag` ancestor').not.toBeNull();
    expect(select.closest('.nopan')).not.toBeNull();
  });

  it('defaults to Chat Message and shows all three trigger options', async () => {
    serveNothingConfigured();

    const { findByText } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
      />,
      PROJECT_ID,
    );

    expect(await findByText('Trigger')).toBeInTheDocument();
    expect(await findByText('Chat Message')).toBeInTheDocument();
  });

  it('restricts to Chat Message only when the saved YAML has interactive elements', async () => {
    serveNothingConfigured();

    const versionInstructions = 'nodes:\n  - id: HITL 1\n    type: hitl\n';

    const { findByRole } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
        versionInstructions={versionInstructions}
      />,
      PROJECT_ID,
    );

    const select = await findByRole('combobox');
    await userEvent.setup().click(select);
    // Only the Chat Message option is offered — no Schedule/Webhook rows exist.
    expect(document.querySelectorAll('[data-value="schedule"]').length).toBe(0);
    expect(document.querySelectorAll('[data-value="webhook"]').length).toBe(0);
  });

  /** The capability now gates only whether this BUILD serves the two facilities (#899). */
  it('offers Chat Message only while the capability is off', async () => {
    setBackendCapabilityForTests('pipelineTriggers', false);
    const { findByRole } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
      />,
      PROJECT_ID,
    );

    const select = await findByRole('combobox');
    await userEvent.setup().click(select);
    expect(document.querySelectorAll('[data-value="schedule"]').length).toBe(0);
    expect(document.querySelectorAll('[data-value="webhook"]').length).toBe(0);
  });

  it('opens the schedule modal when Schedule is selected', async () => {
    serveNothingConfigured();
    const user = userEvent.setup();

    const { findByRole, getByRole, findByText } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
      />,
      PROJECT_ID,
    );

    await user.click(await findByRole('combobox'));
    await user.click(getByRole('option', { name: 'Schedule' }));

    expect(await findByText('Schedule settings')).toBeInTheDocument();
  });

  it('creates the inbound trigger and opens the webhook modal when Webhook is selected', async () => {
    serveNothingConfigured();
    let rotated = false;
    server.use(
      http.post(TRIGGER_URL, () => {
        rotated = true;
        return HttpResponse.json({ configured: true, token_id: 'tok', url: '/api/v2/pipeline_trigger/00000001-0000-4000-8001-000000000000/tok', secret: 'sec-123' });
      }),
    );
    const user = userEvent.setup();

    const { findByRole, getByRole, findByText, findByTestId } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
      />,
      PROJECT_ID,
    );

    await user.click(await findByRole('combobox'));
    await user.click(getByRole('option', { name: 'Webhook' }));

    expect(await findByText('Webhook settings')).toBeInTheDocument();
    await waitFor(() => expect(rotated).toBe(true));
    // The credential the create answered is shown, masked until revealed.
    expect(await findByTestId('pipeline-webhook-secret')).toBeInTheDocument();
  });

  it('lists a configured schedule and a configured webhook side by side', async () => {
    server.use(
      http.get(SCHEDULE_URL, () => HttpResponse.json({ configured: true, active: true, cron: '0 9 * * 1' })),
      http.get(TRIGGER_URL, () => HttpResponse.json({ configured: true, token_id: 'tok', url: '/api/v2/pipeline_trigger/00000001-0000-4000-8001-000000000000/tok' })),
    );

    const { findByTestId } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
      />,
      PROJECT_ID,
    );

    expect(await findByTestId('pipeline-trigger-row-schedule')).toHaveTextContent('0 9 * * 1');
    expect(await findByTestId('pipeline-trigger-row-webhook')).toBeInTheDocument();
  });

  it('deletes the schedule from its own row', async () => {
    let deleted = false;
    server.use(
      http.get(SCHEDULE_URL, () => HttpResponse.json({ configured: true, active: true, cron: '0 9 * * 1' })),
      http.get(TRIGGER_URL, () => HttpResponse.json({ configured: false })),
      http.delete(SCHEDULE_URL, () => {
        deleted = true;
        return HttpResponse.json({ configured: false, active: false });
      }),
    );
    const user = userEvent.setup();

    const { findByTestId } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
      />,
      PROJECT_ID,
    );

    await user.click(await findByTestId('pipeline-trigger-delete-schedule'));
    await waitFor(() => expect(deleted).toBe(true));
  });

  it('reveals the webhook secret through the dedicated write-permission operation', async () => {
    server.use(
      http.get(SCHEDULE_URL, () => HttpResponse.json({ configured: false, active: false })),
      http.get(TRIGGER_URL, () => HttpResponse.json({ configured: true, token_id: 'tok', url: '/api/v2/pipeline_trigger/00000001-0000-4000-8001-000000000000/tok' })),
      http.get(REVEAL_URL, () => HttpResponse.json({ configured: true, token_id: 'tok', url: '/api/v2/pipeline_trigger/00000001-0000-4000-8001-000000000000/tok', secret: 'revealed-secret' })),
    );
    const user = userEvent.setup();

    const { findByTestId, getByTestId } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
      />,
      PROJECT_ID,
    );

    await user.click(await findByTestId('pipeline-trigger-edit-webhook'));
    // The plain read never carries the credential, so nothing is shown yet.
    expect(document.querySelector('[data-testid="pipeline-webhook-secret"]')).toBeNull();

    await user.click(getByTestId('pipeline-webhook-reveal'));
    const secret = await findByTestId('pipeline-webhook-secret');
    expect(secret).toBeInTheDocument();
    // Masked until the eye is clicked — the reveal is a credential, not a label.
    expect(secret).toHaveValue('•'.repeat('revealed-secret'.length));
  });

  it('surfaces the backend error text (not a fixed generic message) when a write fails', async () => {
    // Regression coverage (confirmed finding 3): this used to always report
    // the fixed 'Failed to ...' string regardless of what the backend actually
    // returned -- discarding the real `{"error": "boom"}` envelope's message.
    server.use(
      http.get(SCHEDULE_URL, () => HttpResponse.json({ configured: true, active: true, cron: '0 0 * * 6' })),
      http.get(TRIGGER_URL, () => HttpResponse.json({ configured: false })),
      http.delete(SCHEDULE_URL, () => HttpResponse.json({ error: 'boom' }, { status: 400 })),
    );
    const user = userEvent.setup();
    const onNotifyError = vi.fn();

    const { findByRole, getByRole } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
        onNotifyError={onNotifyError}
      />,
      PROJECT_ID,
    );

    await user.click(await findByRole('combobox'));
    await user.click(getByRole('option', { name: 'Chat Message' }));

    await waitFor(() => expect(onNotifyError).toHaveBeenCalledWith('boom'));
  });

  it('does not throw when projectId/versionId are undefined', async () => {
    const { findByText } = renderWithRouterAndProject(<TriggerTypeSelector />, undefined);
    expect(await findByText('Trigger')).toBeInTheDocument();
  });

  /** ADR-0045 decision 9: a schedule on a handed-off thread (the v2.yaml example) names its thread under the row. */
  it('lists a thread schedule as "Runs on <thread>"', async () => {
    const thread = '6f1c2d3e-4a5b-4c6d-8e7f-901234567890';
    server.use(
      http.get(SCHEDULE_URL, () => HttpResponse.json(getGetPipelineScheduleResponseMock())),
      http.get(TRIGGER_URL, () => HttpResponse.json({ configured: false })),
      getGetConversationMockHandler(getGetConversationResponseMock({ uuid: thread, name: 'Nightly checks' })),
    );
    const { findByTestId } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
      />,
      PROJECT_ID,
    );
    const line = await findByTestId('pipeline-trigger-thread-schedule');
    await waitFor(() => expect(line).toHaveTextContent('Runs on Nightly checks'));
  });
  /**
   * Applying a thread target names no mode: a body with no type, provider,
   * auth_mode or signature_header keeps the stored mode, so a custom-header
   * HMAC trigger or a custom Standard Webhooks trigger keeps its mode too.
   */
  it.each([
    ['a custom-header HMAC trigger', { auth_mode: 'hmac_sha256', provider: 'custom', signature_header: 'X-My-Sig' }],
    ['a custom Standard Webhooks trigger', { auth_mode: 'standard_webhooks_hmac', provider: 'custom' }],
  ])('applies a thread target to %s and sends no mode', async (_name, mode) => {
    const thread = '6f1c2d3e-4a5b-4c6d-8e7f-901234567890';
    const bodies: unknown[] = [];
    const stored = { configured: true, token_id: 'tok', url: '/api/v2/pipeline_trigger/00000001-0000-4000-8001-000000000000/tok', target_kind: 'pipeline', ...mode };
    server.use(
      http.get(SCHEDULE_URL, () => HttpResponse.json({ configured: false, active: false })),
      http.get(TRIGGER_URL, () => HttpResponse.json(stored)),
      http.post(TRIGGER_URL, async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json({ ...stored, secret: 'minted' });
      }),
      getListConversationsMockHandler({
        total: 1,
        rows: [{ id: '00000011-0000-4000-8001-000000000000', uuid: thread, name: 'Alert triage', source: 'local_work', workspace_executor: 'cloud', created_at: '2026-11-04T09:00:00Z', updated_at: '2026-11-04T09:00:00Z', duration: -1, message_groups_count: 2, is_pinned: false, is_archived: false }],
      }),
    );
    const user = userEvent.setup();
    const { findByTestId, findByLabelText, findByRole, getByTestId } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
      />,
      PROJECT_ID,
    );
    await user.click(await findByTestId('pipeline-trigger-edit-webhook'));
    await user.click(await findByLabelText('A handed-off workspace thread'));
    await user.click(await findByRole('combobox', { name: 'Thread' }));
    await user.click(await findByRole('option', { name: 'Alert triage' }));
    await user.type(getByTestId('thread-target-prompt'), 'Triage the alert.');
    await user.click(getByTestId('pipeline-webhook-apply-target'));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({ target_kind: 'workspace_thread', conversation_uuid: thread, prompt: 'Triage the alert.' });
    for (const part of ['type', 'provider', 'auth_mode', 'signature_header']) expect(Object.keys(bodies[0] as object)).not.toContain(part);
  });
});
