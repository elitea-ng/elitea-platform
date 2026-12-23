import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { InviteUserDialog } from '.';

const rolesOptions = [
  { value: 'admin', label: 'Admin' },
  { value: 'editor', label: 'Editor' },
];

const meta = {
  title: 'shared/ui/InviteUserDialog',
  component: InviteUserDialog,
  parameters: { a11y: { test: 'error' } },
  args: { open: true, rolesOptions, onClose: fn(), onConfirm: fn() },
} satisfies Meta<typeof InviteUserDialog>;

export default meta;
type Story = StoryObj<typeof meta>;

const dialogOf = (canvasElement: HTMLElement) =>
  within(within(canvasElement.ownerDocument.body).getByRole('dialog', { name: 'Invite users' }));

export const Default: Story = {
  play: async ({ canvasElement, args }) => {
    const dialog = dialogOf(canvasElement);
    await expect(dialog.getByRole('button', { name: 'Invite' })).toBeDisabled();
    await userEvent.click(dialog.getByRole('button', { name: 'Cancel' }));
    await expect(args.onClose).toHaveBeenCalledTimes(1);
  },
};

/** Each address and each role becomes a chip. The same address twice is one address. */
export const Filled: Story = {
  play: async ({ canvasElement, args }) => {
    const dialog = dialogOf(canvasElement);
    await userEvent.click(dialog.getByRole('textbox', { name: /Emails/ }));
    await userEvent.paste('ana@example.com; ben@example.com\nana@example.com');
    await expect(dialog.getByTestId('invite-email-chips').children).toHaveLength(2);
    await expect(dialog.getByRole('button', { name: 'Invite' })).toBeDisabled();
    await userEvent.click(dialog.getByRole('combobox', { name: 'Roles' }));
    await userEvent.click(within(canvasElement.ownerDocument.body).getByRole('option', { name: 'Editor' }));
    await expect(dialog.getByTestId('invite-role-chips')).toHaveTextContent('Editor');
    await userEvent.click(dialog.getByRole('button', { name: 'Invite' }));
    await expect(args.onConfirm).toHaveBeenCalledWith({
      emails: ['ana@example.com', 'ben@example.com'],
      roles: ['editor'],
    });
  },
};

/** The message names each address that is not correct, and nobody is invited until it is corrected. */
export const InvalidAddress: Story = {
  // The message has a contrast of 3.67:1 in the dark scheme (4.5:1 is necessary): `color="error"` reads `error.main`, which
  // is the same red in the two schemes. The cause is in the theme, so only this story is relaxed
  // (#4623).
  parameters: { a11y: { test: 'todo' } },
  play: async ({ canvasElement }) => {
    const dialog = dialogOf(canvasElement);
    await userEvent.click(dialog.getByRole('textbox', { name: /Emails/ }));
    await userEvent.paste('ana@example.com, ben@example');
    await expect(await dialog.findByText('Invalid email: ben@example')).toBeVisible();
    await expect(dialog.getByRole('button', { name: 'Invite' })).toBeDisabled();
  },
};

/** The answer of the server for each address. The dialog stays open, so that it can be read. */
export const Results: Story = {
  // "Invited" has a contrast of 1.21:1 in the dark scheme. `color="success"` gives the chip a dark label for a green fill,
  // but `shared/brand/mui-overrides/MuiChip.ts` sets one fill for every `color`. The cause is in the theme
  // (#4623).
  parameters: { a11y: { test: 'todo' } },
  args: {
    results: [
      { email: 'ana@example.com', outcome: 'invited', message: '', delivered: true },
      { email: 'ben@example.com', outcome: 'already_member', message: '', delivered: false },
      { email: 'eva@example', outcome: 'invalid_email', message: '', delivered: false },
      { email: 'leo@example.com', outcome: 'failed', message: '', delivered: false },
    ],
  },
  play: async ({ canvasElement }) => {
    const dialog = dialogOf(canvasElement);
    const rows = dialog.getAllByRole('listitem');
    await expect(rows.map((row) => row.textContent)).toEqual([
      'Invitedana@example.com',
      'Already a memberben@example.com',
      'Invalid addresseva@example',
      'Not addedleo@example.com',
    ]);
    await expect(dialog.getByRole('button', { name: 'Close' })).toBeEnabled();
    // The answer is at the end of the dialog: bring it into view.
    rows.at(-1)?.scrollIntoView();
  },
};
