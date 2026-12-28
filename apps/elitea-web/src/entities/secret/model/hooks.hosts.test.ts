import { act, renderHook } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { useSecretsActions, type SecretMutations, type SecretRow } from './hooks';

function mutationsSpy(): SecretMutations {
  return {
    createSecret: vi.fn(),
    updateSecret: vi.fn(),
    deleteSecret: vi.fn(),
    hideSecret: vi.fn(),
    showSecret: vi.fn(),
  };
}

const saved: SecretRow = {
  id: 'existing-API',
  name: 'API',
  secretName: '{{secret.API}}',
  isDefault: false,
  allowedHosts: ['api.example.com'],
  hostsText: 'api.example.com',
  secretValue: '',
  isNew: false,
};

function setup(row: SecretRow) {
  const mutations = mutationsSpy();
  const view = renderHook(() => useSecretsActions());
  act(() => {
    view.result.current.setMutations(mutations);
    view.result.current.setRows([row]);
  });
  return { view, mutations };
}

describe('saving the allowed hosts of a secret', () => {
  it('sends the normalised list with a new secret', async () => {
    const { view, mutations } = setup({
      ...saved,
      id: 'new-1',
      isNew: true,
      allowedHosts: [],
      hostsText: 'API.example.com., *.Example.org api.example.com',
      secretValue: 'v',
    });
    await act(() => view.result.current.onSave('new-1')());
    expect(mutations.createSecret).toHaveBeenCalledWith('API', 'v', ['api.example.com', '*.example.org']);
  });

  // Fails without the change: an empty value was a no-op, so a list could not be edited alone.
  it('saves a change of the list alone and keeps the stored value', async () => {
    const { view, mutations } = setup({ ...saved, hostsText: 'api.example.com, other.example.com' });
    await act(() => view.result.current.onSave(saved.id)());
    expect(mutations.updateSecret).toHaveBeenCalledWith('API', 'API', undefined, ['api.example.com', 'other.example.com']);
  });

  it('keeps the stored list when only the value changes', async () => {
    const { view, mutations } = setup({ ...saved, secretValue: 'new-value' });
    await act(() => view.result.current.onSave(saved.id)());
    expect(mutations.updateSecret).toHaveBeenCalledWith('API', 'API', 'new-value', undefined);
  });

  it('sends an empty list to remove the limit', async () => {
    const { view, mutations } = setup({ ...saved, hostsText: '' });
    await act(() => view.result.current.onSave(saved.id)());
    expect(mutations.updateSecret).toHaveBeenCalledWith('API', 'API', undefined, []);
  });

  it('sends nothing when nothing changed', async () => {
    const { view, mutations } = setup(saved);
    await act(() => view.result.current.onSave(saved.id)());
    expect(mutations.updateSecret).not.toHaveBeenCalled();
  });

  it('sends nothing when an entry is not a host', async () => {
    const { view, mutations } = setup({ ...saved, hostsText: 'https://evil.example', secretValue: 'v' });
    await act(() => view.result.current.onSave(saved.id)());
    expect(mutations.updateSecret).not.toHaveBeenCalled();
  });
});
