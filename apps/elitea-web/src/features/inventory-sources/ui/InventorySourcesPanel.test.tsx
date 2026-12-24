/**
 * The Sources table and the control that ingests.
 *
 * Four states of this panel are each other's opposites on screen, and getting
 * one wrong reads as a working screen telling the user something false:
 *
 *  - a FAILED status read must still list the configured sources. Rendering
 *    "no sources configured" sends a user to add ones they already have.
 *  - a toolkit with NO llm_model must say so. Otherwise the ingest button is
 *    live and the provider refuses every click with a message about a field the
 *    user never saw.
 *  - an ORPHAN row — a source in the graph that the toolkit no longer names —
 *    has no id to send, so it must offer no ingest control at all.
 *  - a count nobody reported is `—`, not `0`: "not measured" and "none" are
 *    different facts.
 */
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import type { IngestionStatus, InventorySource } from '@/entities/inventory';

import { renderWithProviders } from '../__tests__/testUtils';
import { InventorySourcesPanel } from './InventorySourcesPanel';

/** Nothing is running anywhere: the state most of these tests are about. */
const IDLE: IngestionStatus = {
  running: false,
  lastStatus: '',
  entityCount: null,
  relationCount: null,
  source: '',
  sourceId: '',
  message: '',
  progress: null,
  invocationId: '',
  stopRequested: false,
};

function source(overrides: Partial<InventorySource> = {}): InventorySource {
  return {
    toolkitId: '00009010-0000-4000-8001-000000000000',
    name: 'Checkout repo',
    type: 'github',
    branch: 'main',
    filePatterns: '',
    excludePatterns: '',
    preset: '',
    status: 'completed',
    entityCount: 4,
    relationCount: 3,
    lastUpdated: '',
    errorMessage: '',
    ...overrides,
  };
}

function show(overrides: Partial<React.ComponentProps<typeof InventorySourcesPanel>> = {}) {
  const props = {
    sources: [source()],
    isPending: false,
    statusError: null,
    ingestion: IDLE,
    runningSourceId: null,
    canIngest: true,
    onIngest: vi.fn(),
    onStop: vi.fn(),
    onAddSource: vi.fn(),
    onRemoveSource: vi.fn(),
    onEditScope: vi.fn(),
    ...overrides,
  };
  renderWithProviders(<InventorySourcesPanel {...props} />);
  return props;
}

describe('InventorySourcesPanel', () => {
  it('says it is reading rather than showing an empty table', () => {
    show({ isPending: true });
    expect(screen.getByTestId('inventory-sources-pending')).toBeInTheDocument();
    expect(screen.queryByTestId('inventory-sources-table')).not.toBeInTheDocument();
  });

  it('renders one row per source, with its counts and branch', () => {
    show();
    const row = screen.getByTestId('inventory-source-row');
    expect(row).toHaveAttribute('data-source-id', '00009010-0000-4000-8001-000000000000');
    expect(within(row).getByText('Checkout repo')).toBeInTheDocument();
    expect(within(row).getByText('github')).toBeInTheDocument();
    expect(within(row).getByText('main')).toBeInTheDocument();
    expect(within(row).getByTestId('inventory-source-status')).toHaveAttribute('data-status', 'done');
  });

  it('shows an unreported count as — and not as zero', () => {
    show({ sources: [source({ entityCount: null, relationCount: null, branch: '' })] });
    const cells = within(screen.getByTestId('inventory-source-row')).getAllByText('—');
    expect(cells).toHaveLength(3);
  });

  it('offers the empty state only when there really are no sources', () => {
    show({ sources: [] });
    expect(screen.getByTestId('inventory-no-sources')).toBeInTheDocument();
  });

  it('keeps the rows when the status read failed, and says the states are unknown', () => {
    show({ statusError: 'The graph could not be read.' });
    expect(screen.getByTestId('inventory-source-row')).toBeInTheDocument();
    expect(
      screen.getByText(/The ingestion status could not be read/),
    ).toBeInTheDocument();
  });

  it('warns and disables the ingest control when no model is configured', () => {
    // The provider refuses an ingestion with no llm_model. A live button here
    // reports the refusal as a failure of the click.
    show({ canIngest: false });
    expect(screen.getByText(/configures no LLM model/)).toBeInTheDocument();
    expect(screen.getByTestId('inventory-run-ingestion')).toBeDisabled();
  });

  it('starts an ingestion for the row that was clicked', async () => {
    const user = userEvent.setup();
    const props = show({ sources: [source(), source({ toolkitId: '00009011-0000-4000-8001-000000000000', name: 'Docs' })] });
    await user.click(screen.getAllByTestId('inventory-run-ingestion')[1] as HTMLElement);
    expect(props.onIngest).toHaveBeenCalledWith('00009011-0000-4000-8001-000000000000');
  });

  it('disables EVERY ingest control while one run is going', () => {
    // A second concurrent ingestion is refused by the provider.
    show({
      sources: [source(), source({ toolkitId: '00009011-0000-4000-8001-000000000000', name: 'Docs', status: '' })],
      runningSourceId: '00009010-0000-4000-8001-000000000000',
    });
    for (const button of screen.getAllByTestId('inventory-run-ingestion')) {
      expect(button).toBeDisabled();
    }
  });

  it('shows the running row as ingesting, whatever its stored status says', () => {
    show({ sources: [source({ status: 'completed' })], runningSourceId: '00009010-0000-4000-8001-000000000000' });
    expect(screen.getByTestId('inventory-source-status')).toHaveAttribute('data-status', 'ingesting');
  });

  it('offers the stop control only while a run is going', async () => {
    const user = userEvent.setup();
    const props = show({ runningSourceId: '00009010-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('inventory-stop-ingestion'));
    expect(props.onStop).toHaveBeenCalledWith(null);
  });

  it('hides the stop control when nothing is running', () => {
    show();
    expect(screen.queryByTestId('inventory-stop-ingestion')).not.toBeInTheDocument();
  });

  it('offers no ingest control on an orphan row, which has no id to send', () => {
    show({
      sources: [source({ toolkitId: '', name: 'docs', type: '', branch: '', status: 'completed' })],
    });
    expect(screen.queryByTestId('inventory-run-ingestion')).not.toBeInTheDocument();
    expect(screen.getByText(/No longer configured/)).toBeInTheDocument();
  });

  it('does not mark an orphan row as the running one', () => {
    // Both carry an empty toolkit id; treating them as equal would show a
    // removed source as the one being ingested.
    show({ sources: [source({ toolkitId: '', name: 'docs', status: 'completed' })], runningSourceId: '' });
    expect(screen.getByTestId('inventory-source-status')).toHaveAttribute('data-status', 'done');
  });

  it('reports an ingestion the PROVIDER says is running, whoever started it', async () => {
    // A run begun in another tab, by another user, or before this page opened
    // is invisible to the local controller — and a second one against a busy
    // provider is refused.
    show({ ingestion: { ...IDLE, running: true, source: 'github:00009010-0000-4000-8001-000000000000' } });
    expect(await screen.findByText('An ingestion is already running for github:00009010-0000-4000-8001-000000000000.')).toBeInTheDocument();
    expect(screen.getByTestId('inventory-run-ingestion')).toBeDisabled();
  });

  it('says an ingestion is running even when the provider names no source', () => {
    show({ ingestion: { ...IDLE, running: true } });
    expect(screen.getByText('An ingestion is already running for this inventory.')).toBeInTheDocument();
  });

  it('shows the live progress under the running source, wherever the run was started (issue 3924)', () => {
    show({
      ingestion: {
        ...IDLE,
        running: true,
        source: 'Checkout repo',
        sourceId: '00009010-0000-4000-8001-000000000000',
        message: 'Extracting entities: 12/40 files',
        invocationId: 'inv-1',
        progress: {
          phase: 'extract',
          filesTotal: 40,
          filesDone: 12,
          filesFailed: 1,
          failedFiles: 1,
          currentFiles: ['src/a.py', 'src/b.py'],
          calls: 30,
          promptTokens: 9000,
          completionTokens: 1200,
          etaSeconds: 150,
        },
      },
    });
    const row = screen.getByTestId('inventory-source-progress');
    expect(screen.getByTestId('inventory-source-progress-headline')).toHaveTextContent(
      'Extracting entities · 12 of 40 files, 1 failed',
    );
    expect(screen.getByTestId('inventory-source-progress-details')).toHaveTextContent(
      /9,000 tokens in, 1,200 out \(30 model calls\) · about 3 min left in this step/,
    );
    expect(row).toHaveTextContent('Reading src/a.py and 1 more');
    expect(screen.getByRole('progressbar', { name: 'Ingestion progress' })).toHaveAttribute('aria-valuenow', '30');
    expect(screen.getByTestId('inventory-source-status')).toHaveAttribute('data-status', 'ingesting');
  });

  it('keeps the run failed files on a step that does not count files (issues 3924, 3925)', () => {
    show({
      ingestion: {
        ...IDLE,
        running: true,
        sourceId: '00009010-0000-4000-8001-000000000000',
        progress: {
          phase: 'communities',
          filesTotal: 0,
          filesDone: 0,
          filesFailed: 0,
          failedFiles: 2,
          currentFiles: [],
          calls: 4,
          promptTokens: 100,
          completionTokens: 10,
          etaSeconds: null,
        },
      },
    });
    expect(screen.getByTestId('inventory-source-progress-headline')).toHaveTextContent('Detecting communities');
    expect(screen.getByTestId('inventory-source-progress-details')).toHaveTextContent(
      '100 tokens in, 10 out (4 model calls) · Files failed so far: 2 (the next run reads them again)',
    );
  });

  it('stops a run this browser did not start by the invocation the status names (issue 3924)', async () => {
    const props = show({
      ingestion: { ...IDLE, running: true, sourceId: '00009010-0000-4000-8001-000000000000', invocationId: 'inv-1' },
    });
    await userEvent.click(screen.getByTestId('inventory-stop-ingestion'));
    expect(props.onStop).toHaveBeenCalledWith('inv-1');
  });

  it('shows a remote run that was asked to stop as stopping, not as stoppable (issue 3924)', () => {
    show({ ingestion: { ...IDLE, running: true, sourceId: '00009010-0000-4000-8001-000000000000', invocationId: 'inv-1', stopRequested: true } });
    expect(screen.queryByTestId('inventory-stop-ingestion')).not.toBeInTheDocument();
    expect(screen.getByTestId('inventory-stopping-ingestion')).toBeDisabled();
    expect(screen.getByTestId('inventory-stopping-ingestion')).toHaveTextContent('Stopping…');
  });

  it('offers no Stop for a run elsewhere whose invocation the status does not name', () => {
    show({ ingestion: { ...IDLE, running: true, sourceId: '00009010-0000-4000-8001-000000000000' } });
    expect(screen.queryByTestId('inventory-stop-ingestion')).not.toBeInTheDocument();
  });

  it('does not call its own run busy elsewhere once the status reports it', () => {
    show({ runningSourceId: '00009010-0000-4000-8001-000000000000', ingestion: { ...IDLE, running: true, sourceId: '00009010-0000-4000-8001-000000000000', source: 'Checkout repo' } });
    expect(screen.queryByText(/already running/)).not.toBeInTheDocument();
    expect(screen.getByTestId('inventory-source-progress-headline')).toHaveTextContent('Starting the ingestion…');
  });

  it('shows the provider own sentence for a source that failed', () => {
    show({ sources: [source({ status: 'error', errorMessage: 'branch "dev" not found' })] });
    expect(screen.getByTestId('inventory-source-error')).toHaveTextContent('branch "dev" not found');
  });

  it('offers Resume on a failed or interrupted row, and it starts an ordinary run (issue 3926)', async () => {
    const user = userEvent.setup();
    const props = show({
      sources: [
        source({ status: 'error', errorMessage: 'cancelled' }),
        source({
          toolkitId: '00009011-0000-4000-8001-000000000000',
          name: 'Docs',
          status: 'error',
          errorMessage: 'Interrupted: the ingestion run stopped before it finished.',
        }),
        source({ toolkitId: '00009012-0000-4000-8001-000000000000', name: 'Wiki', status: 'completed' }),
      ],
    });
    const rows = screen.getAllByTestId('inventory-source-row');
    expect(within(rows[2] as HTMLElement).queryByTestId('inventory-resume-ingestion')).not.toBeInTheDocument();
    const resume = within(rows[1] as HTMLElement).getByTestId('inventory-resume-ingestion');
    expect(resume).toHaveTextContent('Resume');
    await user.hover(resume);
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'Any files the last run finished are reused, so only the others are sent to the model.',
    );
    await user.click(resume);
    // The same callback as Run ingestion: the estimate, then a normal run.
    expect(props.onIngest).toHaveBeenCalledWith('00009011-0000-4000-8001-000000000000');
    expect(within(rows[0] as HTMLElement).getByTestId('inventory-resume-ingestion')).toBeEnabled();
  });

  it('offers no Resume on the running row, and disables it while another run is going', () => {
    show({
      sources: [source({ status: 'error' }), source({ toolkitId: '00009011-0000-4000-8001-000000000000', name: 'Docs', status: 'error' })],
      runningSourceId: '00009010-0000-4000-8001-000000000000',
    });
    const rows = screen.getAllByTestId('inventory-source-row');
    expect(within(rows[0] as HTMLElement).queryByTestId('inventory-resume-ingestion')).not.toBeInTheDocument();
    expect(within(rows[1] as HTMLElement).getByTestId('inventory-resume-ingestion')).toBeDisabled();
  });

  it('disables Resume when no model is configured', () => {
    show({ sources: [source({ status: 'error' })], canIngest: false });
    expect(screen.getByTestId('inventory-resume-ingestion')).toBeDisabled();
  });

  it('shows a completed source message as a warning, not an error (issue 3925)', () => {
    const errorMessage = 'Completed with 2 files failed: the model failed on part of them after every retry.';
    show({ sources: [source({ status: 'completed', errorMessage })] });
    expect(screen.getByTestId('inventory-source-warning')).toHaveTextContent('Completed with 2 files failed');
    expect(screen.queryByTestId('inventory-source-error')).toBeNull();
  });

  it('shows the effective scope on the row and opens its editor (issue 3889)', async () => {
    const props = show({
      sources: [source({ filePatterns: 'services/a/*,docs/*', excludePatterns: '*_test.go' })],
    });
    expect(screen.getByTestId('inventory-source-scope')).toHaveTextContent(
      'Scope: services/a/*, docs/* · excludes *_test.go',
    );
    await userEvent.click(screen.getByTestId('inventory-edit-scope'));
    expect(props.onEditScope).toHaveBeenCalledWith(source().toolkitId);
  });

  it('removes a source from the list, and not while an ingestion runs', async () => {
    const props = show();
    await userEvent.click(screen.getByTestId('inventory-remove-source'));
    expect(props.onRemoveSource).toHaveBeenCalledWith(source().toolkitId);

    show({ ingestion: { ...IDLE, running: true, sourceId: 'another' } });
    expect(screen.getAllByTestId('inventory-remove-source').at(-1)).toBeDisabled();
  });

  it('shows no progress row for a run whose source the status does not name', () => {
    show({ ingestion: { ...IDLE, running: true, source: 'Checkout repo' } });
    expect(screen.getByText('An ingestion is already running for Checkout repo.')).toBeInTheDocument();
    expect(screen.queryByTestId('inventory-source-progress')).not.toBeInTheDocument();
  });
});
