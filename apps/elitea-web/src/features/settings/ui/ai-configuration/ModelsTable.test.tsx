import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithQueryAndTheme } from '../../../../test/renderWithQueryAndTheme';
import type { ModelRow } from '../../lib/ai-configuration/providerModel';

import { ModelsTable } from './ModelsTable';
import type { PageActions } from './providerActions';

const row = (over: Partial<ModelRow> = {}): ModelRow => ({
  id: 'm1',
  name: 'gpt-4o',
  origin: 'own',
  ownerProjectId: 'p',
  status: 'ready',
  editable: true,
  modelName: 'gpt-4o',
  purpose: 'llm',
  providerRef: 'x',
  isDefault: false,
  tiers: [],
  onlyOfPurpose: false,
  capabilities: [],
  ...over,
});

const actions = (): PageActions => ({
  editModel: vi.fn(),
  editProvider: vi.fn(),
  check: vi.fn(),
  setDefault: vi.fn(),
  removeModel: vi.fn(),
  removeProvider: vi.fn(),
  openAdd: vi.fn(),
});

describe('ModelsTable', () => {
  it('sets a model as the default and checks its connection', async () => {
    const a = actions();
    renderWithQueryAndTheme(<ModelsTable providerKey="k" providerName="X" rows={[row()]} actions={a} canSetDefault checkingId={undefined} />);
    await userEvent.click(screen.getByTestId('model-default-m1'));
    await userEvent.click(screen.getByTestId('configuration-revalidate-m1'));
    expect(a.setDefault).toHaveBeenCalledOnce();
    expect(a.check).toHaveBeenCalledWith('m1');
  });

  it('offers no "set as default" for the model that already is the default', () => {
    renderWithQueryAndTheme(<ModelsTable providerKey="k" providerName="X" rows={[row({ isDefault: true })]} actions={actions()} canSetDefault checkingId={undefined} />);
    expect(screen.queryByTestId('model-default-m1')).not.toBeInTheDocument();
  });

  it('disables edit on a row the caller cannot change, and offers no delete', () => {
    renderWithQueryAndTheme(
      <ModelsTable providerKey="k" providerName="X" rows={[row({ editable: false, origin: 'platform', readOnlyReason: 'origin' })]} actions={actions()} canSetDefault={false} checkingId={undefined} />,
    );
    expect(screen.getByTestId('model-edit-m1')).toBeDisabled();
    expect(screen.queryByTestId('model-remove-m1')).not.toBeInTheDocument();
    expect(screen.queryByTestId('model-default-m1')).not.toBeInTheDocument();
    expect(screen.queryByTestId('configuration-revalidate-m1')).not.toBeInTheDocument();
  });

  it('offers no action at all to a caller without the right to edit', () => {
    renderWithQueryAndTheme(
      <ModelsTable providerKey="k" providerName="X" rows={[row({ editable: false, readOnlyReason: 'permission' })]} actions={actions()} canSetDefault={false} checkingId={undefined} />,
    );
    expect(screen.queryByTestId('model-actions-m1')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /edit|delete|check|default/i })).not.toBeInTheDocument();
  });

  it('keeps the only embedding model from being deleted', () => {
    renderWithQueryAndTheme(
      <ModelsTable providerKey="k" providerName="X" rows={[row({ purpose: 'embedding', onlyOfPurpose: true })]} actions={actions()} canSetDefault checkingId={undefined} />,
    );
    expect(screen.getByTestId('model-remove-m1')).toBeDisabled();
  });

  it('says on a model the gateway never uses which model holds its name', () => {
    renderWithQueryAndTheme(
      <ModelsTable providerKey="k" providerName="X" rows={[row({ shadowedBy: { name: 'gpt-4o-main', shared: false } })]} actions={actions()} canSetDefault checkingId={undefined} />,
    );
    expect(screen.getByTestId('model-shadowed-m1')).toHaveTextContent('Not used in this project. gpt-4o-main holds this name instead.');
  });

  it('names a platform model as the platform\'s', () => {
    renderWithQueryAndTheme(
      <ModelsTable providerKey="k" providerName="X" rows={[row({ shadowedBy: { name: 'gpt-4o-main', shared: true } })]} actions={actions()} canSetDefault checkingId={undefined} />,
    );
    expect(screen.getByTestId('model-shadowed-m1')).toHaveTextContent('Not used in this project. gpt-4o-main of the platform holds this name instead.');
  });

  it('draws a model that is used without a note', () => {
    renderWithQueryAndTheme(<ModelsTable providerKey="k" providerName="X" rows={[row()]} actions={actions()} canSetDefault checkingId={undefined} />);
    expect(screen.queryByTestId('model-shadowed-m1')).not.toBeInTheDocument();
  });
});
