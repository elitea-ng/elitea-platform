import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderPipelinesRoute } from './__tests__/testRouter';
import { PipelineRunHistory } from './PipelineRunHistory';

const PROJECT = '00000001-0000-4000-8001-000000000000';
const identity = { revision: 1, actor_id: '00000001-0000-4000-8001-000000000000', project_id: PROJECT, application_id: '00000007-0000-4000-8001-000000000000', application_version_id: '00000012-0000-4000-8001-000000000000' };

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('/api/v2/elitea_core/application/prompt_lib/00000001-0000-4000-8001-000000000000/00000007-0000-4000-8001-000000000000', () =>
      HttpResponse.json({
        id: '00000007-0000-4000-8001-000000000000',
        name: 'Audit Pipeline',
        versions: [{ id: '00000012-0000-4000-8001-000000000000', name: 'v-shallow', status: 'draft', created_at: '2026-10-01T10:00:00Z' }],
        version_details: { id: '00000012-0000-4000-8001-000000000000', name: 'v-shallow' },
      }),
    ),
    http.get('/api/v2/elitea_core/conversations/prompt_lib/00000001-0000-4000-8001-000000000000', () =>
      HttpResponse.json({
        total: 1,
        rows: [
          {
            id: '00000042-0000-4000-8001-000000000000',
            name: 'Saved Test',
            created_at: '2026-10-02T15:00:00Z',
            updated_at: '2026-10-02T15:00:00Z',
            duration: 0,
            message_groups_count: 2,
            is_pinned: false,
            is_archived: false,
            meta: { is_hidden: true, editor_test: identity },
          },
        ],
      }),
    ),
    http.get('/api/v2/elitea_core/conversation/prompt_lib/00000001-0000-4000-8001-000000000000/00000042-0000-4000-8001-000000000000', () =>
      HttpResponse.json({
        id: '00000042-0000-4000-8001-000000000000',
        source: 'editor_test',
        is_private: true,
        name: 'Saved Test',
        meta: { is_hidden: true, editor_test: identity },
        editor_test_runs: {
          rows: [
            {
              execution_id: 'run-1',
              execution_generation: 'gen-1',
              response_message_id: '20000000-0000-4000-8000-000000000001',
              question_id: '30000000-0000-4000-8000-000000000001',
              admitted_at: '2026-10-02T15:00:00Z',
              settled_at: '2026-10-02T15:01:04Z',
              state: 'COMPLETED',
              desired_state: 'RUN',
              phase: 'TERMINAL',
              can_control: false,
              input_reference: { bundle_id: 'b', entry_id: 'e', immutable_version: '00000001-0000-4000-8001-000000000000', content_digest: 'a'.repeat(64) },
            },
          ],
          limit: 50,
          offset: 0,
          has_more: false,
        },
      }),
    ),
  );
});

afterEach(resetGeneratedClient);

describe('PipelineRunHistory', () => {
  it('shows the runs of the pipeline in a table with the name of the version they ran on', async () => {
    renderPipelinesRoute(<PipelineRunHistory />, '/pipelines/all/00000007-0000-4000-8001-000000000000/history', { projectId: PROJECT });

    const row = await screen.findByTestId('editor-test-run-history-row');
    expect(screen.getByTestId('pipeline-run-history-page')).toContainElement(row);
    expect(within(row).getByText('COMPLETED')).toBeInTheDocument();
    expect(within(row).getByText('v-shallow')).toBeInTheDocument();
  });

  it('goes back to the editor when the history is closed', async () => {
    const user = userEvent.setup();
    const { router } = renderPipelinesRoute(<PipelineRunHistory />, '/pipelines/all/00000007-0000-4000-8001-000000000000/history', { projectId: PROJECT });

    await user.click(await screen.findByTestId('run-history-close'));

    await waitFor(() => expect(router.state.location.pathname).toBe('/pipelines/all/00000007-0000-4000-8001-000000000000'));
  });

  it('goes back to the version the editor had open', async () => {
    const user = userEvent.setup();
    const { router } = renderPipelinesRoute(<PipelineRunHistory />, '/pipelines/all/00000007-0000-4000-8001-000000000000/history?version=00000012-0000-4000-8001-000000000000', { projectId: PROJECT });

    await user.click(await screen.findByTestId('run-history-close'));

    await waitFor(() => expect(router.state.location.pathname).toBe('/pipelines/all/00000007-0000-4000-8001-000000000000/00000012-0000-4000-8001-000000000000'));
  });
});
