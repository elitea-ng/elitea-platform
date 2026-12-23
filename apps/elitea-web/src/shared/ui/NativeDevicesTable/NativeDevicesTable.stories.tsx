import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import type { NativeDevice } from '@/shared/api/generated/model';

import { NativeDeviceRevokeDialog, NativeDevicesTable } from '.';

const phone: NativeDevice = {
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
  current: true,
  resource: null,
  default_project_id: null,
  default_project_name: null,
};

/** A sign-in of a tool to the model endpoint: it has an endpoint, a project that pays, and no version. */
const terminal: NativeDevice = {
  ...phone,
  id: '0b6f2f6e-6c55-4d0e-9a51-3f1f3c1a0002',
  client_id: 'cli',
  client_name: 'Command line',
  device_name: 'Build server',
  platform: 'linux',
  client_version: '',
  current: false,
  resource: 'https://example.com/llm',
  default_project_id: 7,
  default_project_name: 'Search',
};

const oldLaptop: NativeDevice = {
  ...phone,
  id: '0b6f2f6e-6c55-4d0e-9a51-3f1f3c1a0003',
  client_id: 'desktop',
  client_name: 'Desktop app',
  device_name: 'Old laptop',
  platform: 'windows',
  revoked_at: '2026-12-01T09:00:00Z',
  revoke_reason: 'admin',
  current: false,
};

const meta = {
  title: 'shared/ui/NativeDevicesTable',
  component: NativeDevicesTable,
  parameters: { a11y: { test: 'error' } },
  args: { devices: [phone, terminal, oldLaptop], busyId: undefined, onRevoke: fn(), label: 'Your devices' },
} satisfies Meta<typeof NativeDevicesTable>;

export default meta;
type Story = StoryObj<typeof meta>;

/** Three sign-ins: this device, a tool with an endpoint, and one that is revoked and says why. */
export const Default: Story = {
  play: async ({ canvasElement }) => {
    const table = within(within(canvasElement).getByRole('table', { name: 'Your devices' }));
    const rowOf = (name: RegExp) => within(table.getByRole('row', { name }));
    await expect(rowOf(/Work phone/).getByText('This device')).toBeVisible();
    await expect(rowOf(/Build server/).getByText('Model endpoint')).toBeVisible();
    await expect(rowOf(/Build server/).getByText('Bills Search')).toBeVisible();
    await expect(rowOf(/Old laptop/).getByText('Revoked by an administrator')).toBeVisible();
    await expect(rowOf(/Old laptop/).queryByRole('button')).not.toBeInTheDocument();
  },
};

export const RevokesByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Revoke Work phone' })).toHaveFocus();
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Revoke Build server' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onRevoke).toHaveBeenCalledWith(terminal);
  },
};

/** The server revokes one device: only its button waits. */
export const Revoking: Story = {
  args: { busyId: terminal.id },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('button', { name: 'Revoke Build server' })).toBeDisabled();
    await expect(canvas.getByRole('button', { name: 'Revoke Work phone' })).toBeEnabled();
  },
};

/** An administrator with a view-only role sees the devices and can revoke none. */
export const ViewOnly: Story = {
  args: { revokeDisabled: true },
  play: async ({ canvasElement }) => {
    for (const button of within(canvasElement).getAllByRole('button')) await expect(button).toBeDisabled();
  },
};

const confirm = fn();
const cancel = fn();

/** The question before a device is revoked: it names the device and the app. */
export const Confirmation: Story = {
  render: () => <NativeDeviceRevokeDialog device={phone} busy={false} onCancel={cancel} onConfirm={confirm} />,
  play: async ({ canvasElement }) => {
    const dialog = within(within(canvasElement.ownerDocument.body).getByRole('dialog', { name: 'Revoke device' }));
    const question = dialog.getByText(/^“Work phone” \(Mobile app\) will be signed out at once\./);
    await waitFor(() => expect(question).toBeVisible());
    await userEvent.tab();
    await expect(dialog.getByRole('button', { name: 'Cancel' })).toHaveFocus();
    await userEvent.tab();
    await expect(dialog.getByRole('button', { name: 'Revoke' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(confirm).toHaveBeenCalledWith(phone);
    await userEvent.keyboard('{Escape}');
    await expect(cancel).toHaveBeenCalledTimes(1);
  },
};

export const ConfirmationBusy: Story = {
  render: () => <NativeDeviceRevokeDialog device={phone} busy onCancel={cancel} onConfirm={confirm} />,
  play: async ({ canvasElement }) => {
    const dialog = within(within(canvasElement.ownerDocument.body).getByRole('dialog', { name: 'Revoke device' }));
    await expect(dialog.getByRole('button', { name: 'Cancel' })).toBeDisabled();
    await expect(dialog.getByRole('button', { name: 'Revoke' })).toBeDisabled();
  },
};
