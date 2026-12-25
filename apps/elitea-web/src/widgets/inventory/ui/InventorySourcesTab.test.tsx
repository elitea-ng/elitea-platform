/**
 * The Sources tab's own wiring (issue 3889): the three dialogs it opens and
 * what each of their exits does.
 *
 * Each exit is a different promise. Cancel saves nothing and starts nothing.
 * A failed scope save keeps the dialog open with the reason. A refused
 * estimate starts no run. An engine with no numbers still runs, without
 * `confirm`, so the engine's own guard applies. A save of a toolkit the
 * legacy UI last wrote keeps every other source's scope.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { useState } from 'react';
import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import type { InventorySource, InventoryTarget } from '@/entities/inventory';
import type { IngestionRun, InventorySourcesView } from '@/features/inventory-sources';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithProviders } from '../__tests__/testUtils';
import { InventorySourcesTab } from './InventorySourcesTab';

const BASE = 'http://elitea.test/api/v2';
const INVOKE_ROUTE = `${BASE}/inventory/tools/:projectId/:family/:tool/invoke`;
const INVOCATION_ROUTE = `${BASE}/inventory/invocations/:projectId/:family/:tool/:invocationId`;
const PUT_ROUTE = `${BASE}/elitea_core/tool/prompt_lib/:projectId/:toolkitId`;

const SOURCE: InventorySource = {
  toolkitId: '00009110-0000-4000-8001-000000000000',
  name: 'e2e-github',
  type: 'github',
  branch: '',
  filePatterns: '',
  excludePatterns: '',
  preset: '',
  autoRefresh: false,
  minIntervalMinutes: '',
  refreshReason: '',
  refreshCheckedAt: '',
  commitSha: '',
  indexedAt: '',
  status: 'completed',
  entityCount: 6,
  relationCount: 5,
  lastUpdated: '',
  errorMessage: '',
};

const VIEW: InventorySourcesView = {
  sources: [SOURCE],
  ingestion: {
    running: false,
    lastStatus: 'completed',
    entityCount: null,
    relationCount: null,
    source: '',
    sourceId: '',
    message: '',
    progress: null,
    invocationId: '',
    stopRequested: false,
  },
  isPending: false,
  statusError: null,
};

function target(settings: Record<string, unknown>): InventoryTarget {
  return { projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', settings };
}

function ingestionRun(): IngestionRun {
  return {
    runningSourceId: null,
    steps: [],
    error: null,
    summary: null,
    artifacts: [],
    start: vi.fn(),
    stop: vi.fn(),
    stopRunning: vi.fn(),
  };
}

function envelope(data: string): string {
  return JSON.stringify([{ object_type: 'message', result_target: 'response', data }]);
}

/** The estimate's poll: a terminal answer, or one that keeps running. */
function serveEstimate(poll: Record<string, unknown>): { readonly cancelled: string[] } {
  const cancelled: string[] = [];
  server.use(
    http.post(INVOKE_ROUTE, () => HttpResponse.json({ invocation_id: 'est-1', status: 'Started' })),
    http.get(INVOCATION_ROUTE, () => HttpResponse.json(poll)),
    http.delete(INVOCATION_ROUTE, ({ params }) => {
      cancelled.push(String(params['invocationId']));
      return new HttpResponse(null, { status: 204 });
    }),
  );
  return { cancelled };
}

function show(
  settings: Record<string, unknown> = { llm_model: 'gpt-5', sources: ['00009110-0000-4000-8001-000000000000'] },
  candidates: readonly { id: string; name: string; type: string }[] = [],
) {
  const ingestion = ingestionRun();
  const onSaveSourceIds = vi.fn();
  // A view the test can replace: the screen's own refresh, not a remount.
  let setView: (view: InventorySourcesView) => void = () => {};
  function Harness() {
    const [view, set] = useState(VIEW);
    setView = set;
    return tab(view);
  }
  const tab = (view: InventorySourcesView) => (
    <InventorySourcesTab
      target={target(settings)}
      toolkit={{ id: '00000042-0000-4000-8001-000000000000', name: 'Inventory', type: 'inventory' }}
      sources={view}
      ingestion={ingestion}
      candidates={candidates}
      allEligibleAdded={candidates.length === 0}
      onSaveSourceIds={onSaveSourceIds}
    />
  );
  const rendered = renderWithProviders(<Harness />);
  return {
    unmount: rendered.unmount,
    ingestion,
    onSaveSourceIds,
    refresh: (view: InventorySourcesView) => {
      act(() => {
        setView(view);
      });
    },
  };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('InventorySourcesTab', () => {
  it('adds the candidate a reader picks to the source list', async () => {
    const { onSaveSourceIds } = show(undefined, [{ id: '00009111-0000-4000-8001-000000000000', name: 'docs', type: 'github' }]);
    await userEvent.click(screen.getByTestId('inventory-add-source'));
    await userEvent.click(await screen.findByTestId('inventory-source-candidate'));
    expect(onSaveSourceIds).toHaveBeenCalledWith(['00009110-0000-4000-8001-000000000000', '00009111-0000-4000-8001-000000000000']);
  });

  it('saves nothing when the add dialog is cancelled', async () => {
    const { onSaveSourceIds } = show(undefined, [{ id: '00009111-0000-4000-8001-000000000000', name: 'docs', type: 'github' }]);
    await userEvent.click(screen.getByTestId('inventory-add-source'));
    const dialog = await screen.findByTestId('inventory-add-source-dialog');
    expect(dialog).toBeVisible();
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    await waitFor(() => {
      expect(screen.queryByTestId('inventory-add-source-dialog')).toBeNull();
    });
    expect(onSaveSourceIds).not.toHaveBeenCalled();
  });

  it('keeps the scope dialog open with the reason when the save fails', async () => {
    server.use(http.put(PUT_ROUTE, () => HttpResponse.json({ error: 'The toolkit is locked.' }, { status: 409 })));
    show();
    await userEvent.click(screen.getByTestId('inventory-edit-scope'));
    await userEvent.type(await screen.findByTestId('inventory-scope-include'), 'docs/*');
    const dialog = screen.getByTestId('inventory-scope-dialog');
    await userEvent.click(screen.getByTestId('inventory-scope-save'));
    // The reason is shown in the dialog, which stays open for another try.
    expect(await within(dialog).findByText(/409/)).toBeVisible();
    expect(screen.getByTestId('inventory-scope-save')).toBeEnabled();
    // Cancel closes it, and the next editor starts without the old error.
    await userEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    await waitFor(() => {
      expect(screen.queryByTestId('inventory-scope-dialog')).toBeNull();
    });
    await userEvent.click(screen.getByTestId('inventory-edit-scope'));
    const again = await screen.findByTestId('inventory-scope-dialog');
    expect(within(again).queryByText(/409/)).toBeNull();
  });

  it('saves the auto-refresh toggle and its interval, and the dialog shows them again after a reload', async () => {
    const saved: Array<Record<string, unknown>> = [];
    server.use(
      http.put(PUT_ROUTE, async ({ request }) => {
        saved.push(((await request.json()) as { settings: Record<string, unknown> }).settings);
        return HttpResponse.json({ ok: true });
      }),
    );
    const first = show({ llm_model: 'gpt-5', sources: [SOURCE.toolkitId] });
    await userEvent.click(screen.getByTestId('inventory-edit-scope'));
    // Off by default, and no interval field while it is off.
    expect(await screen.findByRole('switch', { name: 'Keep the graph up to date with the branch' })).not.toBeChecked();
    expect(screen.queryByTestId('inventory-scope-min-interval')).toBeNull();
    await userEvent.click(screen.getByRole('switch', { name: 'Keep the graph up to date with the branch' }));
    await userEvent.type(screen.getByTestId('inventory-scope-min-interval'), '30');
    await userEvent.click(screen.getByTestId('inventory-scope-save'));
    await waitFor(() => {
      expect(saved).toEqual([
        {
          llm_model: 'gpt-5',
          sources: [SOURCE.toolkitId],
          // The JSON true and a number: the only forms the refresh job reads.
          source_configs: { [SOURCE.toolkitId]: { auto_refresh: true, min_interval_minutes: 30 } },
        },
      ]);
    });
    await waitFor(() => {
      expect(screen.queryByTestId('inventory-scope-dialog')).toBeNull();
    });
    first.unmount();

    // A reload: the saved settings come back, and the dialog starts from them.
    show({ llm_model: 'gpt-5', sources: [SOURCE.toolkitId], source_configs: saved[0]?.['source_configs'] });
    await userEvent.click(screen.getByTestId('inventory-edit-scope'));
    expect(await screen.findByRole('switch', { name: 'Keep the graph up to date with the branch' })).toBeChecked();
    expect(screen.getByTestId('inventory-scope-min-interval')).toHaveValue('30');
  });

  it('switching auto-refresh off removes the flag and the job\'s last note and keeps the interval', async () => {
    const saved: Array<Record<string, unknown>> = [];
    server.use(
      http.put(PUT_ROUTE, async ({ request }) => {
        saved.push(((await request.json()) as { settings: Record<string, unknown> }).settings);
        return HttpResponse.json({ ok: true });
      }),
    );
    show({
      llm_model: 'gpt-5',
      sources: [SOURCE.toolkitId],
      source_configs: {
        [SOURCE.toolkitId]: {
          auto_refresh: true,
          min_interval_minutes: 30,
          auto_refresh_reason: 'inventory.refresh_run_failed',
          branch: 'dev',
        },
      },
    });
    await userEvent.click(screen.getByTestId('inventory-edit-scope'));
    await userEvent.click(await screen.findByRole('switch', { name: 'Keep the graph up to date with the branch' }));
    await userEvent.click(screen.getByTestId('inventory-scope-save'));
    await waitFor(() => {
      expect(saved).toEqual([
        { llm_model: 'gpt-5', sources: [SOURCE.toolkitId], source_configs: { [SOURCE.toolkitId]: { branch: 'dev', min_interval_minutes: 30 } } },
      ]);
    });
  });

  it('keeps the other sources of a legacy-saved toolkit when one scope is saved', async () => {
    const saved: unknown[] = [];
    server.use(
      http.put(PUT_ROUTE, async ({ request }) => {
        saved.push(((await request.json()) as { settings?: unknown }).settings);
        return HttpResponse.json({ ok: true });
      }),
    );
    show({
      llm_model: 'gpt-5',
      sources: ['00009110-0000-4000-8001-000000000000', '00009111-0000-4000-8001-000000000000'],
      source_configs: '',
      toolkit_configuration_source_configs: { '00009111-0000-4000-8001-000000000000': { file_patterns: 'b/*' } },
    });
    await userEvent.click(screen.getByTestId('inventory-edit-scope'));
    await userEvent.type(await screen.findByTestId('inventory-scope-include'), 'a/*');
    await userEvent.click(screen.getByTestId('inventory-scope-save'));
    await waitFor(() => {
      expect(saved).toEqual([
        {
          llm_model: 'gpt-5',
          sources: ['00009110-0000-4000-8001-000000000000', '00009111-0000-4000-8001-000000000000'],
          source_configs: { '00009111-0000-4000-8001-000000000000': { file_patterns: 'b/*' }, '00009110-0000-4000-8001-000000000000': { file_patterns: 'a/*' } },
        },
      ]);
    });
    await waitFor(() => {
      expect(screen.queryByTestId('inventory-scope-dialog')).toBeNull();
    });
  });

  it('starts no run, and stops the estimate, when the estimate dialog is cancelled', async () => {
    const { cancelled } = serveEstimate({ status: 'InProgress' });
    const { ingestion } = show();
    await userEvent.click(screen.getByTestId('inventory-run-ingestion'));
    const dialog = await screen.findByTestId('inventory-estimate-dialog');
    expect(within(dialog).getByTestId('inventory-estimate-pending')).toBeVisible();
    expect(within(dialog).getByTestId('inventory-estimate-run')).toBeDisabled();
    await userEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    await waitFor(() => {
      expect(cancelled).toEqual(['est-1']);
    });
    expect(screen.queryByTestId('inventory-estimate-dialog')).toBeNull();
    expect(ingestion.start).not.toHaveBeenCalled();
  });

  it('starts no run from a refused estimate, and shows the provider reason', async () => {
    serveEstimate({
      status: 'Error',
      result: envelope('The source toolkit 9110 is not allowed.'),
      error_category: 'validation',
    });
    const { ingestion } = show();
    await userEvent.click(screen.getByTestId('inventory-run-ingestion'));
    const error = await screen.findByTestId('inventory-estimate-error', undefined, { timeout: 10_000 });
    expect(error).toHaveTextContent('The source toolkit 9110 is not allowed.');
    expect(screen.getByTestId('inventory-estimate-run')).toBeDisabled();
    expect(ingestion.start).not.toHaveBeenCalled();
  });

  it('runs below the threshold with the confirmation the reader gave', async () => {
    serveEstimate({
      status: 'Completed',
      result: envelope(
        JSON.stringify({
          files: 12,
          files_selected: 12,
          bytes: 48_000,
          chunks: 60,
          model_calls: 132,
          threshold: { files: 2000, chunks: 20_000 },
          confirmation_required: false,
        }),
      ),
    });
    const { ingestion } = show();
    await userEvent.click(screen.getByTestId('inventory-run-ingestion'));
    await screen.findByTestId('inventory-estimate-numbers', undefined, { timeout: 10_000 });
    expect(screen.queryByTestId('inventory-estimate-accept')).toBeNull();
    await userEvent.click(screen.getByTestId('inventory-estimate-run'));
    expect(ingestion.start).toHaveBeenCalledWith('00009110-0000-4000-8001-000000000000', false, true);
    await waitFor(() => {
      expect(screen.queryByTestId('inventory-estimate-dialog')).toBeNull();
    });
  });

  it('runs WITHOUT confirm when an older engine gives no numbers', async () => {
    serveEstimate({ status: 'Completed', result: envelope('# Ingestion Complete: e2e-github') });
    const { ingestion } = show();
    await userEvent.click(screen.getByTestId('inventory-run-ingestion'));
    const unavailable = await screen.findByTestId('inventory-estimate-unavailable', undefined, {
      timeout: 10_000,
    });
    expect(unavailable).toHaveTextContent('Ingestion Complete');
    await userEvent.click(screen.getByTestId('inventory-estimate-run'));
    // No numbers were confirmed, so the engine's guard decides.
    expect(ingestion.start).toHaveBeenCalledWith('00009110-0000-4000-8001-000000000000', false, false);
  });

  it('names a source the list dropped by its id while its estimate is open', async () => {
    serveEstimate({ status: 'InProgress' });
    const { refresh } = show();
    await userEvent.click(screen.getByTestId('inventory-run-ingestion'));
    const dialog = await screen.findByTestId('inventory-estimate-dialog');
    expect(dialog).toHaveTextContent('e2e-github');
    refresh({ ...VIEW, sources: [] });
    await waitFor(() => {
      expect(screen.getByTestId('inventory-estimate-dialog')).toHaveTextContent('Run ingestion of 00009110-0000-4000-8001-000000000000');
    });
  });

  it('offers no run without an llm_model', () => {
    show({ sources: ['00009110-0000-4000-8001-000000000000'] });
    expect(screen.getByTestId('inventory-run-ingestion')).toBeDisabled();
  });
});
