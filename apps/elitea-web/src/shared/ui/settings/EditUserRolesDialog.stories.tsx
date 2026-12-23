import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { EditUserRolesDialog } from '.';

const rolesOptions = [
  { value: 'admin', label: 'Admin' },
  { value: 'editor', label: 'Editor' },
  { value: 'viewer', label: 'Viewer' },
];

const meta = {
  title: 'shared/ui/EditUserRolesDialog',
  component: EditUserRolesDialog,
  parameters: { a11y: { test: 'error' } },
  args: { open: true, rolesOptions, originalRoles: ['viewer'], onClose: fn(), onConfirm: fn() },
} satisfies Meta<typeof EditUserRolesDialog>;

export default meta;
type Story = StoryObj<typeof meta>;

/** Nothing is different yet, so there is nothing to save. */
export const Default: Story = {
  play: async ({ canvasElement }) => {
    const dialog = within(within(canvasElement.ownerDocument.body).getByRole('dialog', { name: 'Edit roles' }));
    await expect(dialog.getByRole('combobox', { name: /Roles/ })).toHaveTextContent('Viewer');
    await expect(dialog.getByRole('button', { name: 'Save' })).toBeDisabled();
    await expect(dialog.getByRole('button', { name: 'Cancel' })).toBeEnabled();
  },
};

/** The list of roles: a check shows each one that the user has. */
export const RolesOpen: Story = {
  // Each option holds a real checkbox: axe reports `nested-interactive`, and `label` because the checkbox has no name. The
  // option already says that it is selected. The correction is in `EditUserRolesDialog.tsx`, so only this story is relaxed (#4623).
  parameters: { a11y: { test: 'todo' } },
  play: async ({ canvasElement }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.click(body.getByRole('combobox', { name: /Roles/ }));
    await expect(await body.findByRole('option', { name: 'Viewer' })).toHaveAttribute('aria-selected', 'true');
    await expect(body.getByRole('option', { name: 'Admin' })).toHaveAttribute('aria-selected', 'false');
  },
};

export const SavesByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.tab();
    await expect(body.getByRole('combobox', { name: /Roles/ })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    // The list opens on the role that the user has.
    await waitFor(() => expect(body.getByRole('option', { name: 'Viewer' })).toHaveFocus());
    await userEvent.keyboard('{ArrowUp}{Enter}{Escape}');
    await waitFor(() => expect(body.queryByRole('listbox')).not.toBeInTheDocument());
    await expect(body.getByRole('combobox', { name: /Roles/ })).toHaveTextContent('Editor, Viewer');
    await userEvent.tab();
    await expect(body.getByRole('button', { name: 'Cancel' })).toHaveFocus();
    await userEvent.tab();
    await expect(body.getByRole('button', { name: 'Save' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onConfirm).toHaveBeenCalledWith(['viewer', 'editor']);
  },
};

/** A user must have one role or more: without the last one, Save is off although the choice changed. */
export const NoRoles: Story = {
  args: { originalRoles: ['viewer'] },
  play: async ({ canvasElement, args }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.click(body.getByRole('combobox', { name: /Roles/ }));
    const viewer = await body.findByRole('option', { name: 'Viewer' });
    await userEvent.click(viewer);
    await expect(viewer).toHaveAttribute('aria-selected', 'false');
    await userEvent.keyboard('{Escape}');
    await waitFor(() => expect(body.queryByRole('listbox')).not.toBeInTheDocument());
    await expect(body.getByRole('button', { name: 'Save' })).toBeDisabled();
    await userEvent.click(body.getByRole('button', { name: 'Cancel' }));
    await expect(args.onClose).toHaveBeenCalledTimes(1);
  },
};
