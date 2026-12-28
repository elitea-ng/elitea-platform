import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import { EditApplicationEditorTabs } from './EditApplicationEditorTabs';

const testContext = {
  id: '00000042-0000-4000-8001-000000000000',
  name: 'Saved Test 42',
  created_at: '2026-12-09T10:00:00Z',
  updated_at: '2026-12-09T10:00:00Z',
  duration: 0,
  message_groups_count: 2,
  is_pinned: false,
  is_archived: false,
  meta: {
    is_hidden: true,
    editor_test: { revision: 1, actor_id: '00000001-0000-4000-8001-000000000000', project_id: '00000001-0000-4000-8001-000000000000', application_id: '00000009-0000-4000-8001-000000000000', application_version_id: '00000012-0000-4000-8001-000000000000' },
  },
};

let listReads: URL[] = [];

beforeEach(() => {
  listReads = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('/api/v2/elitea_core/conversations/prompt_lib/00000001-0000-4000-8001-000000000000', ({ request }) => {
      const url = new URL(request.url);
      listReads.push(url);
      // Only the editor Test scope holds the Test chat's runs.
      const rows = url.searchParams.get('source') === 'editor_test' ? [testContext] : [];
      return HttpResponse.json({ total: rows.length, rows });
    }),
    http.get('/api/v2/elitea_core/conversation/prompt_lib/00000001-0000-4000-8001-000000000000/00000042-0000-4000-8001-000000000000', () =>
      HttpResponse.json({
        id: '00000042-0000-4000-8001-000000000000',
        source: 'editor_test',
        is_private: true,
        name: 'Saved Test 42',
        meta: testContext.meta,
        editor_test_runs: { rows: [], limit: 50, offset: 0, has_more: false },
      }),
    ),
  );
});

afterEach(resetGeneratedClient);

describe('EditApplicationEditorTabs History', () => {
  /*
   * Issue 3402 (owner decision 2026-12-09): the agent History tab lists the
   * agent's Test chat runs, as the pipeline History does. It used to list the
   * ordinary conversations that carried the agent, so the Test chat's runs
   * never appeared and the rows showed "0 messages".
   */
  it("issue 3402: lists the agent's Test chat runs, not its ordinary conversations", async () => {
    const user = userEvent.setup();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderWithTheme(
      <QueryClientProvider client={client}>
        <EditApplicationEditorTabs
          projectId={'00000001-0000-4000-8001-000000000000'}
          applicationId={'00000009-0000-4000-8001-000000000000'}
          applicationVersionId={'00000012-0000-4000-8001-000000000000'}
          configurationPanel={<div />}
          versions={[{ id: '00000012-0000-4000-8001-000000000000', name: 'base' }]}
        />
      </QueryClientProvider>,
    );

    await user.click(screen.getByTestId('edit-application-tab-history'));

    expect(await screen.findByTestId('editor-test-context')).toHaveTextContent('Saved Test 42');
    expect(screen.getByTestId('editor-test-context')).toHaveTextContent('Saved version base');
    expect(listReads.length).toBeGreaterThan(0);
    for (const url of listReads) {
      expect(url.searchParams.get('entity_meta_id')).toBe('00000009-0000-4000-8001-000000000000');
      expect(url.searchParams.get('source')).toBe('editor_test');
      expect(url.searchParams.get('hidden')).toBe('only');
    }
    client.clear();
  });
});
