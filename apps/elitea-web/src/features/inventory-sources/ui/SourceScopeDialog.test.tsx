/**
 * The scope editor (issue 3889): its draft, the comma guard and the save.
 */
import { describe, expect, it, vi } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithProviders } from '../__tests__/testUtils';
import { SourceScopeDialog } from './SourceScopeDialog';

const INITIAL = { branch: 'main', include: 'src/*', exclude: '' };

function renderDialog(overrides: Partial<React.ComponentProps<typeof SourceScopeDialog>> = {}) {
  const props = {
    open: true,
    sourceName: 'repo',
    initial: INITIAL,
    saving: false,
    error: null,
    onSave: vi.fn(),
    onClose: vi.fn(),
    ...overrides,
  };
  renderWithProviders(<SourceScopeDialog {...props} />);
  return props;
}

describe('SourceScopeDialog', () => {
  it('starts from the saved scope and saves the edited draft', async () => {
    const props = renderDialog();
    expect(screen.getByText('Scope of repo')).toBeInTheDocument();
    expect(screen.getByTestId('inventory-scope-branch')).toHaveValue('main');

    await userEvent.clear(screen.getByTestId('inventory-scope-branch'));
    await userEvent.type(screen.getByTestId('inventory-scope-branch'), 'dev');
    await userEvent.type(screen.getByTestId('inventory-scope-include'), '{enter}docs/*');
    await userEvent.type(screen.getByTestId('inventory-scope-exclude'), '*_test.go');
    await userEvent.click(screen.getByTestId('inventory-scope-save'));

    expect(props.onSave).toHaveBeenCalledWith({ branch: 'dev', include: 'src/*\ndocs/*', exclude: '*_test.go' });
  });

  it('refuses a pattern with a comma, naming it', async () => {
    const props = renderDialog();
    await userEvent.type(screen.getByTestId('inventory-scope-exclude'), 'a,b');
    expect(screen.getByText(/A pattern cannot contain a comma: a,b/)).toBeInTheDocument();
    expect(screen.getByTestId('inventory-scope-save')).toBeDisabled();
    expect(props.onSave).not.toHaveBeenCalled();
  });

  it('shows a refused save and offers no second save while one is in flight', () => {
    renderDialog({ saving: true, error: 'forbidden' });
    expect(screen.getByText('forbidden')).toBeInTheDocument();
    expect(screen.getByTestId('inventory-scope-save')).toBeDisabled();
  });

  it('closes on Cancel', async () => {
    const props = renderDialog();
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(props.onClose).toHaveBeenCalled();
  });
});
