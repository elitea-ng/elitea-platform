/**
 * The estimate dialog (issue 3889): the numbers before the run, and the
 * explicit confirmation above the threshold.
 */
import { describe, expect, it, vi } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithProviders } from '../__tests__/testUtils';
import type { IngestionEstimate } from '../lib/estimate';
import type { EstimateState } from '../model/useIngestionEstimate';
import { IngestionEstimateDialog } from './IngestionEstimateDialog';

const SMALL: IngestionEstimate = {
  files: 12,
  filesSelected: 12,
  bytes: 48_000,
  chunks: 60,
  modelCalls: 132,
  thresholdFiles: 2000,
  thresholdChunks: 20_000,
  confirmationRequired: false,
};

function state(patch: Partial<EstimateState>): EstimateState {
  return { sourceId: '9', isPending: false, estimate: null, text: '', error: null, ...patch };
}

function renderDialog(estimateState: EstimateState, onRun = vi.fn()) {
  renderWithProviders(
    <IngestionEstimateDialog open sourceName="repo" state={estimateState} onRun={onRun} onClose={vi.fn()} />,
  );
  return onRun;
}

describe('IngestionEstimateDialog', () => {
  it('offers no run while the estimate is counted', () => {
    renderDialog(state({ isPending: true }));
    expect(screen.getByTestId('inventory-estimate-pending')).toBeVisible();
    expect(screen.getByTestId('inventory-estimate-run')).toBeDisabled();
  });

  it('runs a small run as confirmed, with the numbers on screen', async () => {
    const onRun = renderDialog(state({ estimate: SMALL }));
    expect(screen.getByTestId('inventory-estimate-calls')).toHaveTextContent('132');
    expect(screen.queryByTestId('inventory-estimate-accept')).toBeNull();
    await userEvent.click(screen.getByTestId('inventory-estimate-run'));
    expect(onRun).toHaveBeenCalledWith(true);
  });

  it('needs the confirmation above the threshold', async () => {
    const onRun = renderDialog(state({ estimate: { ...SMALL, files: 5000, confirmationRequired: true } }));
    const run = screen.getByTestId('inventory-estimate-run');
    expect(run).toBeDisabled();
    await userEvent.click(screen.getByRole('checkbox'));
    await userEvent.click(run);
    expect(onRun).toHaveBeenCalledWith(true);
  });

  it('does not confirm a run it has no numbers for', async () => {
    const onRun = renderDialog(state({ text: 'Ingestion completed.' }));
    expect(screen.getByTestId('inventory-estimate-unavailable')).toHaveTextContent('Ingestion completed.');
    await userEvent.click(screen.getByTestId('inventory-estimate-run'));
    // The engine applies its own guard to a run nobody confirmed.
    expect(onRun).toHaveBeenCalledWith(false);
  });

  it('shows a failed estimate and offers no run', () => {
    renderDialog(state({ error: 'This deployment may not clone from that repository host.' }));
    expect(screen.getByText(/may not clone/)).toBeVisible();
    expect(screen.getByTestId('inventory-estimate-run')).toBeDisabled();
  });
});
