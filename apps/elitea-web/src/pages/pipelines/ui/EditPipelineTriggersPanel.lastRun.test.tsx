/**
 * Issue 3552: the schedule card says how the last run ENDED,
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
  author_id: '00000006-0000-4000-8001-000000000000',
  last_result: 'dispatched',
  last_execution_id: 'execution-1',
};

function serve(schedule: Record<string, unknown>): void {
  server.use(
    http.get('*/projects/:projectId/application_versions/:versionId/inbound_webhooks', () => HttpResponse.json({ items: [], truncated: false })),
    http.get('*/pipeline_schedules/prompt_lib/:projectId/:versionId', () => HttpResponse.json(schedule as JsonBodyType)),
  );
}

function renderPanel(): void {
  renderPipelinesRoute(<EditPipelineTriggersPanel projectId="00000009-0000-4000-8001-000000000000" versionId="00000001-0000-4000-8001-000000000000" isReadOnly={false} />, '/pipelines/all/42', { projectId: '00000009-0000-4000-8001-000000000000' });
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('the last run of a schedule (issue 3552)', () => {
  it('says a run over the waiting limit was stopped for that reason', async () => {
    serve({ ...DISPATCHED, last_run_status: 'failed', last_run_error_code: 'too_many_waiting', last_run_conversation_uuid: RUN_CHAT });
    renderPanel();

    const line = await screen.findByTestId('pipeline-schedule-last-run');
    expect(line).toHaveTextContent('too many runs of this trigger already wait for an approval');
    expect(line).toHaveTextContent('too_many_waiting');
  });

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
