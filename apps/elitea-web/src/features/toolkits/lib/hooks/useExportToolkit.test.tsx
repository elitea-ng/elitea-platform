import type { ComponentProps } from 'react';

import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useExportToolkit } from './useExportToolkit';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
  vi.restoreAllMocks();
});

type ExportProps = Parameters<typeof useExportToolkit>[0];

/** A row of a menu, as the toolkit page's menu draws it: it calls the action and shows nothing else. */
function ExportRow(props: ExportProps & { readonly disabled?: boolean }) {
  const { exportToolkit, isExporting } = useExportToolkit(props);
  return (
    <button type="button" aria-label="export toolkit" disabled={isExporting || props.disabled === true} onClick={exportToolkit}>
      Export
    </button>
  );
}

function renderButton(props: Partial<ComponentProps<typeof ExportRow>> = {}) {
  const rootRoute = createRootRoute({
    component: () => <ExportRow toolkitId="tk-1" name="My Toolkit" {...props} />,
  });
  const router = createRouter({
    routeTree: rootRoute,
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth: { getSelectedProjectId: () => 'proj-1' } },
  });
  return render(<RouterProvider router={router} />);
}

describe('useExportToolkit', () => {
  it('fetches the real export endpoint and triggers a blob download on success', async () => {
    server.use(http.get('/api/v2/elitea_core/export_toolkit/prompt_lib/:projectId/:id', () => HttpResponse.json({ id: 'tk-1', type: 'github', settings: {} })));
    vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:mock-url');
    vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => undefined);
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);

    renderButton();
    (await screen.findByRole('button', { name: 'export toolkit' })).click();

    await waitFor(() => expect(clickSpy).toHaveBeenCalledTimes(1));
  });

  it('calls onError when the export request fails', async () => {
    server.use(http.get('/api/v2/elitea_core/export_toolkit/prompt_lib/:projectId/:id', () => HttpResponse.json({ error: 'nope' }, { status: 404 })));
    const onError = vi.fn();

    renderButton({ onError });
    (await screen.findByRole('button', { name: 'export toolkit' })).click();

    await waitFor(() => expect(onError).toHaveBeenCalledTimes(1));
  });

  it('does nothing when the toolkit id is not yet known', async () => {
    const onError = vi.fn();
    renderButton({ toolkitId: undefined, onError });
    (await screen.findByRole('button', { name: 'export toolkit' })).click();
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(onError).not.toHaveBeenCalled();
  });
});
