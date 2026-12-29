import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { DeleteUserButton, EditUsersButton } from '.';

interface DemoProps {
  readonly userIds: string[];
  readonly disabled?: boolean;
  readonly isLoading?: boolean;
  readonly onDelete: () => void;
  readonly onRoles: (roles: string[]) => void;
}

const rolesOptions = [
  { value: 'editor', label: 'Editor' },
  { value: 'viewer', label: 'Viewer' },
];

/** The two buttons of a row in the table of users. Each opens its own dialog. */
function Demo({ onDelete, onRoles, ...row }: DemoProps) {
  return (
    <Box sx={{ display: 'flex', gap: 1 }}>
      <EditUsersButton {...row} userRoles={['viewer']} rolesOptions={rolesOptions} onConfirm={onRoles} />
      <DeleteUserButton {...row} onConfirm={onDelete} />
    </Box>
  );
}

const meta = {
  title: 'shared/ui/UserButtons',
  component: Demo,
  parameters: { a11y: { test: 'error' } },
  args: { userIds: ['1'], onDelete: fn(), onRoles: fn() },
} satisfies Meta<typeof Demo>;

export default meta;
type Story = StoryObj<typeof meta>;

/** Escape closes the question and deletes nothing. The second time, Delete confirms. */
export const DeletesByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const body = within(canvasElement.ownerDocument.body);
    const button = canvas.getByRole('button', { name: 'Delete member' });
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Edit role' })).toHaveFocus();
    await userEvent.tab();
    await expect(button).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await body.findByRole('dialog', { name: 'Delete member' });
    await userEvent.keyboard('{Escape}');
    await waitFor(() => expect(body.queryByRole('dialog')).not.toBeInTheDocument());
    await expect(args.onDelete).not.toHaveBeenCalled();
    await expect(button).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    const dialog = await body.findByRole('dialog', { name: 'Delete member' });
    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete' }));
    await expect(args.onDelete).toHaveBeenCalledTimes(1);
  },
};

/** Two or more members: the question speaks of members. */
export const SeveralUsers: Story = {
  args: { userIds: ['1', '2'] },
  play: async ({ canvasElement }) => {
    await userEvent.click(within(canvasElement).getByRole('button', { name: 'Delete member' }));
    const dialog = await within(canvasElement.ownerDocument.body).findByRole('dialog', { name: 'Delete member' });
    await expect(dialog).toHaveTextContent('Are you sure you want to delete members?');
  },
};

export const EditsRoles: Story = {
  play: async ({ canvasElement }) => {
    await userEvent.click(within(canvasElement).getByRole('button', { name: 'Edit role' }));
    const dialog = await within(canvasElement.ownerDocument.body).findByRole('dialog', { name: 'Edit roles' });
    await expect(within(dialog).getByRole('combobox', { name: /Roles/ })).toHaveTextContent('Viewer');
  },
};

export const Disabled: Story = {
  args: { disabled: true },
  play: async ({ canvasElement }) => {
    for (const button of within(canvasElement).getAllByRole('button')) await expect(button).toBeDisabled();
  },
};

/** The server deletes the member or changes the roles: the two buttons wait. */
export const Loading: Story = {
  args: { isLoading: true },
  play: async ({ canvasElement }) => {
    for (const button of within(canvasElement).getAllByRole('button')) await expect(button).toBeDisabled();
  },
};
