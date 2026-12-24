/**
 * Issue 3552: the schedule and the trigger cards say how the last run ENDED,
 * not only that a fire dispatched it, and link to the run's chat. Before it
 * the card read "The last run started." after a run that stopped at an
 * approval step, the same line a finished run shows. The fixtures are raw
 * server bodies, as in `EditPipelineTriggersPanel.test.tsx`.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, within } from '@testing-library/react';
import { HttpResponse, http, type JsonBodyType } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderPipelinesRoute } from '../__tests__/testRouter';
import { EditPipelineTriggersPanel } from './EditPipelineTriggersPanel';

const RUN_CHAT = '7f3c2a10-1b2c-4d5e-8f90-123456789abc';

const DISPATCHED = {
  configured: true,
  cron: '* * * * *',
  active: true,
  author_id: 6,
  last_result: 'dispatched',
  last_execution_id: 'execution-1',
};

function serve(schedule: Record<string, unknown>, trigger: Record<string, unknown> = { configured: false }): void {
  server.use(
    http.get('*/pipeline_triggers/prompt_lib/:projectId/:versionId', () => HttpResponse.json(trigger as JsonBodyType)),
    http.get('*/pipeline_schedules/prompt_lib/:projectId/:versionId', () => HttpResponse.json(schedule as JsonBodyType)),
  );
}

function renderPanel(): void {
  renderPipelinesRoute(<EditPipelineTriggersPanel projectId={'00000009-0000-4000-8001-000000000000'} versionId={'00000001-0000-4000-8001-000000000000'} isReadOnly={false} />, '/pipelines/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('the last run of a schedule (issue 3552)', () => {
  it('says the run stopped at an approval step, why, and links to the run chat', async () => {
    serve({ ...DISPATCHED, last_run_status: 'failed', last_run_error_code: 'approval_required_unattended', last_run_conversation_uuid: RUN_CHAT });
    renderPanel();

    const line = await screen.findByTestId('pipeline-schedule-last-run');
    expect(line).toHaveTextContent('The last run stopped: a step needs an approval');
    expect(line).toHaveTextContent('approval_required_unattended');
    expect(within(line).getByTestId('pipeline-schedule-last-run-link')).toHaveAttribute('href', expect.stringContaining(RUN_CHAT));
    // "started" no longer stands in for an outcome that is known.
    expect(screen.queryByText('The last run started.')).not.toBeInTheDocument();
  });

  it.each([
    ['succeeded', 'The last run finished.'],
    ['running', 'The last run is running.'],
    ['awaiting_approval', 'The last run waits for an approval.'],
    ['stopped', 'The last run was stopped.'],
  ])('says %s', async (status, expected) => {
    serve({ ...DISPATCHED, last_run_status: status, last_run_conversation_uuid: RUN_CHAT });
    renderPanel();

    expect(await screen.findByTestId('pipeline-schedule-last-run')).toHaveTextContent(expected);
  });

  it('keeps the dispatch outcomes as they read, with no run line', async () => {
    serve({ ...DISPATCHED, last_result: 'skipped_overlap', last_result_detail: 'the previous run has not finished', last_run_status: 'running' });
    renderPanel();

    expect(await screen.findByTestId('pipeline-schedule-last-result')).toHaveTextContent('Skipped: the previous run had not finished.');
    // The outcome named an older run: it does not sit under a fire that started nothing.
    expect(screen.queryByTestId('pipeline-schedule-last-run')).not.toBeInTheDocument();
  });

  it('shows "The last run started." from a server that sends no run outcome', async () => {
    serve(DISPATCHED);
    renderPanel();

    expect(await screen.findByTestId('pipeline-schedule-last-result')).toHaveTextContent('The last run started.');
    expect(screen.queryByTestId('pipeline-schedule-last-run')).not.toBeInTheDocument();
  });
});

describe('the last run of a trigger (issue 3552)', () => {
  it('says how the run the last call started ended', async () => {
    serve(
      { configured: false, active: false },
      {
        configured: true,
        token_id: 'ab12cd34',
        url: '/api/v2/pipeline_trigger/00000009-0000-4000-8001-000000000000/ab12cd34',
        created_by: 6,
        created_at: '2026-02-01T10:00:00Z',
        last_execution_id: 'execution-2',
        last_run_status: 'failed',
        last_run_error_code: 'approval_required_unattended',
        last_run_conversation_uuid: RUN_CHAT,
      },
    );
    renderPanel();

    const line = await screen.findByTestId('pipeline-trigger-last-run');
    expect(line).toHaveTextContent('The last run stopped: a step needs an approval');
    expect(within(line).getByTestId('pipeline-trigger-last-run-link')).toHaveAttribute('href', expect.stringContaining(RUN_CHAT));
  });
});
