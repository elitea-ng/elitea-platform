import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useListApplications } from '@/shared/api/generated/applications/applications';
import { getDeleteApplicationMockHandler, getListApplicationsMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { usePipelineEntityActions } from './usePipelineEntityActions';

let listReads = 0;
let deletes = 0;

beforeEach(() => {
  listReads = 0;
  deletes = 0;
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    getListApplicationsMockHandler(() => {
      listReads += 1;
      return { rows: [], total: 0, page: 1, page_size: 20, total_pages: 0 };
    }),
    getDeleteApplicationMockHandler(() => {
      deletes += 1;
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

/** The Pipelines list (an active list query of project 7) beside the editor's delete action. */
function EditorWithList(): ReactNode {
  useListApplications('00000007-0000-4000-8001-000000000000', { limit: 20, offset: 0 });
  const { deletePipeline } = usePipelineEntityActions({
    projectId: '00000007-0000-4000-8001-000000000000',
    applicationId: '00000005-0000-4000-8001-000000000000',
    name: 'My pipeline',
    versionId: undefined,
    tab: 'all',
    onExportError: vi.fn(),
    onDeleteError: vi.fn(),
  });
  return (
    <button type="button" onClick={() => void deletePipeline()}>
      delete
    </button>
  );
}

/** The list page the delete returns to: it reads the same cached list. */
function PipelineList(): ReactNode {
  useListApplications('00000007-0000-4000-8001-000000000000', { limit: 20, offset: 0 });
  return null;
}

function renderEditor() {
  // Never stale on its own: only an invalidation can make the list read again,
  // so a second read proves the delete invalidated it (a remount alone does not).
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  const rootRoute = createRootRoute();
  const editorRoute = createRoute({ getParentRoute: () => rootRoute, path: '/pipelines/all/00000005-0000-4000-8001-000000000000', component: EditorWithList });
  const listRoute = createRoute({ getParentRoute: () => rootRoute, path: '/pipelines/$tab', component: PipelineList });
  const router = createRouter({
    routeTree: rootRoute.addChildren([editorRoute, listRoute]),
    history: createMemoryHistory({ initialEntries: ['/pipelines/all/00000005-0000-4000-8001-000000000000'] }),
  });
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router as never} />
    </QueryClientProvider>,
  );
  return { router };
}

describe('usePipelineEntityActions', () => {
  it("issue 3394: deleting the pipeline refetches the project's pipeline list and leaves for it", async () => {
    const user = userEvent.setup();
    const { router } = renderEditor();

    await waitFor(() => expect(listReads).toBe(1));
    await user.click(await screen.findByRole('button', { name: 'delete' }));

    await waitFor(() => expect(deletes).toBe(1));
    // The list read again after the delete: before the fix it kept its cached rows.
    await waitFor(() => expect(listReads).toBeGreaterThan(1));
    await waitFor(() => expect(router.state.location.pathname).toBe('/pipelines/all'));
  });
});
