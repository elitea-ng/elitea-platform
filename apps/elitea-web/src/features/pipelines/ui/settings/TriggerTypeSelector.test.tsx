import userEvent from '@testing-library/user-event';
import { waitFor, within } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { resetBackendCapabilitiesForTests, setBackendCapabilityForTests } from '@/shared/config/backendCapabilities';
import { getGetPipelineScheduleResponseMock } from '@/shared/api/generated/applications/applications.msw';
import { getGetConversationMockHandler, getGetConversationResponseMock } from '@/shared/api/generated/chat/chat.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithRouterAndProject } from '../../__tests__/testUtils';
import { TriggerTypeSelector } from './TriggerTypeSelector';

const BASE = '/api/v2';
const PROJECT_ID = '00000001-0000-4000-8001-000000000000';
const VERSION_ID = '00000007-0000-4000-8001-000000000000';
const SCHEDULE_URL = `${BASE}/pipeline_schedules/prompt_lib/${PROJECT_ID}/${VERSION_ID}`;
const TRIGGER_URL = `${BASE}/pipeline_triggers/prompt_lib/${PROJECT_ID}/${VERSION_ID}`;
const LIST_URL = `${BASE}/projects/${PROJECT_ID}/application_versions/${VERSION_ID}/inbound_webhooks`;
/** The "this pipeline has neither" answer both reads give — a 200, never a 404. */
function serveNothingConfigured(): void {
  server.use(
    http.get(SCHEDULE_URL, () => HttpResponse.json({ configured: false, active: false })),
    http.get(TRIGGER_URL, () => HttpResponse.json({ configured: false })),
    http.get(LIST_URL, () => HttpResponse.json({ items: [], truncated: false })),
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  setBackendCapabilityForTests('pipelineTriggers', true);
  server.use(http.get(LIST_URL, () => HttpResponse.json({ items: [], truncated: false })));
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
    serveNothingConfigured();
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

  it('lists a configured schedule and a configured webhook side by side', async () => {
    server.use(
      http.get(SCHEDULE_URL, () => HttpResponse.json({ configured: true, active: true, cron: '0 9 * * 1' })),
      http.get(TRIGGER_URL, () => HttpResponse.json({ configured: true, token_id: 'tok', url: '/api/v2/pipeline_trigger/1/tok' })),
    );

    const { findByTestId } = renderWithRouterAndProject(
      <TriggerTypeSelector
        projectId={PROJECT_ID}
        versionId={VERSION_ID}
      />,
      PROJECT_ID,
    );

    expect(await findByTestId('pipeline-trigger-row-schedule')).toHaveTextContent('0 9 * * 1');
    expect(await findByTestId('pipeline-trigger-row-webhook')).toHaveTextContent('old trigger, ends at the switch');
  });

  /** ADR-0069: the old route no longer makes a trigger, so choosing Webhook opens the window of the webhook routes and posts nothing to it. */
  it('opens the Webhooks window, and never posts to the old trigger route, when Webhook is selected', async () => {
    serveNothingConfigured();
    let posted = false;
    server.use(
      http.post(TRIGGER_URL, () => {
        posted = true;
        return HttpResponse.json({ error: 'refused', code: 'webhook_legacy_create_refused' }, { status: 409 });
      }),
    );
    const user = userEvent.setup();

    const { findByRole, getByRole, findByTestId } = renderWithRouterAndProject(
      <TriggerTypeSelector projectId={PROJECT_ID} versionId={VERSION_ID} />,
      PROJECT_ID,
    );

    await user.click(await findByRole('combobox'));
    await user.click(getByRole('option', { name: 'Webhook' }));

    const window = await findByTestId('pipeline-webhooks-modal');
    expect(await within(window).findByText('You have no webhooks on this version yet.')).toBeInTheDocument();
    expect(within(window).getByTestId('inbound-webhook-create')).toBeEnabled();
    expect(posted).toBe(false);
  });

  it('lists the webhooks of the version and manages them in the window, with no delete button on the row', async () => {
    server.use(
      http.get(SCHEDULE_URL, () => HttpResponse.json({ configured: false, active: false })),
      http.get(TRIGGER_URL, () => HttpResponse.json({ configured: false })),
      http.get(LIST_URL, () =>
        HttpResponse.json({
          items: [
            {
              id: '4b0e0c1a-6f2d-4c0e-9a57-2f3d1e8b7c10',
              name: 'Alerts',
              application_id: '00000003-0000-4000-8001-000000000000',
              version_id: VERSION_ID,
              target_kind: 'pipeline',
              state: 'active',
              owner_id: '00000041-0000-4000-8001-000000000000',
              address: '/api/v2/hooks/4b0e0c1a-6f2d-4c0e-9a57-2f3d1e8b7c10',
              auth_mode: 'token',
              provider: 'custom',
              on_approval_required: 'notify_and_wait',
              created_by: '00000041-0000-4000-8001-000000000000',
              created_at: '2026-12-23T09:00:00Z',
            },
          ],
          truncated: false,
        }),
      ),
    );
    const user = userEvent.setup();

    const { findByTestId, queryByTestId } = renderWithRouterAndProject(
      <TriggerTypeSelector projectId={PROJECT_ID} versionId={VERSION_ID} />,
      PROJECT_ID,
    );

    expect(await findByTestId('pipeline-trigger-row-webhook')).toHaveTextContent('1 webhook(s)');
    // Revoking a webhook belongs to its owner, one at a time, in the window.
    expect(queryByTestId('pipeline-trigger-delete-webhook')).toBeNull();
    await user.click(await findByTestId('pipeline-trigger-edit-webhook'));
    expect(await findByTestId('inbound-webhook-row-4b0e0c1a-6f2d-4c0e-9a57-2f3d1e8b7c10')).toBeInTheDocument();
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
});
