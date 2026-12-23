import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { NativeDeviceRevokeDialog } from '.';

const meta = {
  title: 'shared/ui/NativeDeviceRevokeDialog',
  component: NativeDeviceRevokeDialog,
  parameters: { a11y: { test: 'error' } },
  args: {
    device: {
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
      current: true,
      resource: null,
      default_project_id: null,
      default_project_name: null,
    },
    busy: false,
    onCancel: fn(),
    onConfirm: fn(),
  },
} satisfies Meta<typeof NativeDeviceRevokeDialog>;

export default meta;
type Story = StoryObj<typeof meta>;

const dialogOf = (canvasElement: HTMLElement) =>
  within(within(canvasElement.ownerDocument.body).getByRole('dialog', { name: 'Revoke device' }));

/** The question names the device and the app. Cancel is the first stop, and Escape cancels too. */
export const ByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const dialog = dialogOf(canvasElement);
    const question = dialog.getByText(/^“Work phone” \(Mobile app\) will be signed out at once\./);
    await waitFor(() => expect(question).toBeVisible());
    await userEvent.tab();
    await expect(dialog.getByRole('button', { name: 'Cancel' })).toHaveFocus();
    await userEvent.tab();
    await expect(dialog.getByRole('button', { name: 'Revoke' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onConfirm).toHaveBeenCalledWith(args.device);
    await userEvent.keyboard('{Escape}');
    await expect(args.onCancel).toHaveBeenCalledTimes(1);
  },
};

/** The server revokes the device: both buttons are off, and Escape does not cancel. */
export const Busy: Story = {
  args: { busy: true },
  play: async ({ canvasElement, args }) => {
    const dialog = dialogOf(canvasElement);
    await expect(dialog.getByRole('button', { name: 'Cancel' })).toBeDisabled();
    await expect(dialog.getByRole('button', { name: 'Revoke' })).toBeDisabled();
    await userEvent.keyboard('{Escape}');
    await expect(args.onCancel).not.toHaveBeenCalled();
  },
};
