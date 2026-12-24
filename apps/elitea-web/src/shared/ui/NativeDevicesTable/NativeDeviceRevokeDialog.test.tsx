import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import type { NativeDevice } from '@/shared/api/generated/model';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { NativeDeviceRevokeDialog } from './NativeDeviceRevokeDialog';

const device: NativeDevice = {
  id: '0b6f2f6e-6c55-4d0e-9a51-3f1f3c1a0001',
  client_id: 'mobile',
  client_name: 'Mobile app',
  device_name: 'Work phone',
  platform: 'ios',
  client_version: '7.6.0',
  created_at: '2026-11-02T08:15:00Z',
  last_seen_at: '2026-12-21T17:40:00Z',
  revoked_at: null,
  revoke_reason: null,
  kind: 'app',
  scopes: [],
  current: false,
  resource: null,
  default_project_id: null,
  default_project_name: null,
};

describe('NativeDeviceRevokeDialog', () => {
  it('cancels on Escape', async () => {
    const onCancel = vi.fn();
    renderWithTheme(<NativeDeviceRevokeDialog device={device} busy={false} onCancel={onCancel} onConfirm={vi.fn()} />);
    await userEvent.keyboard('{Escape}');
    expect(onCancel).toHaveBeenCalledOnce();
  });

  it('does not cancel on Escape while the revoke is running', async () => {
    const onCancel = vi.fn();
    renderWithTheme(<NativeDeviceRevokeDialog device={device} busy onCancel={onCancel} onConfirm={vi.fn()} />);
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled();
    await userEvent.keyboard('{Escape}');
    expect(onCancel).not.toHaveBeenCalled();
  });
});
