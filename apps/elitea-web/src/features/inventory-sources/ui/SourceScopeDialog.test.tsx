/**
 * The scope editor (issue 3889): its draft, the comma guard and the save.
 */
import { describe, expect, it, vi } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithProviders } from '../__tests__/testUtils';
import { SourceScopeDialog } from './SourceScopeDialog';

const INITIAL = { branch: 'main', include: 'src/*', exclude: '', autoRefresh: false, minIntervalMinutes: '' };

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

    expect(props.onSave).toHaveBeenCalledWith({
      branch: 'dev',
      include: 'src/*\ndocs/*',
      exclude: '*_test.go',
      autoRefresh: false,
      minIntervalMinutes: '',
    });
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

  it('is off by default, shows the interval only when on, and saves both', async () => {
    const props = renderDialog();
    const toggle = screen.getByRole('switch', { name: 'Keep the graph up to date with the branch' });
    expect(toggle).not.toBeChecked();
    expect(screen.queryByTestId('inventory-scope-min-interval')).toBeNull();
    await userEvent.click(toggle);
    await userEvent.type(screen.getByTestId('inventory-scope-min-interval'), '90');
    await userEvent.click(screen.getByTestId('inventory-scope-save'));
    expect(props.onSave).toHaveBeenCalledWith({ ...INITIAL, autoRefresh: true, minIntervalMinutes: '90' });
  });

  it('says whose access the updates run with, and ties that text to the switch for a screen reader', () => {
    renderDialog();
    const toggle = screen.getByRole('switch', { name: 'Keep the graph up to date with the branch' });
    const hint = screen.getByTestId('inventory-scope-refresh-hint');
    expect(hint).toHaveTextContent('access of the person who switches this on');
    expect(toggle.getAttribute('aria-describedby')).toBe(hint.id);
    expect(hint.id).not.toBe('');
  });

  it('keeps the interval it was given when the switch goes off, and saves it', async () => {
    const props = renderDialog({ initial: { ...INITIAL, autoRefresh: true, minIntervalMinutes: '45' } });
    await userEvent.click(screen.getByRole('switch', { name: 'Keep the graph up to date with the branch' }));
    await userEvent.click(screen.getByTestId('inventory-scope-save'));
    expect(props.onSave).toHaveBeenCalledWith({ ...INITIAL, autoRefresh: false, minIntervalMinutes: '45' });
  });

  it('starts from the saved setting', () => {
    renderDialog({ initial: { ...INITIAL, autoRefresh: true, minIntervalMinutes: '45' } });
    expect(screen.getByRole('switch', { name: 'Keep the graph up to date with the branch' })).toBeChecked();
    expect(screen.getByTestId('inventory-scope-min-interval')).toHaveValue('45');
  });

  it('refuses an interval outside 15 to 1440 minutes, naming the range', async () => {
    const props = renderDialog({ initial: { ...INITIAL, autoRefresh: true, minIntervalMinutes: '' } });
    await userEvent.type(screen.getByTestId('inventory-scope-min-interval'), '5');
    expect(screen.getByText('Enter a whole number of minutes from 15 to 1440, or leave it empty.')).toBeInTheDocument();
    expect(screen.getByTestId('inventory-scope-save')).toBeDisabled();
    expect(props.onSave).not.toHaveBeenCalled();
  });
});
