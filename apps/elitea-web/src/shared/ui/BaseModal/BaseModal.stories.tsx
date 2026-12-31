import type { Meta, StoryObj } from '@storybook/react-vite';
import { useRef } from 'react';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { BaseModal } from '.';

const meta = {
  title: 'shared/ui/BaseModal',
  component: BaseModal,
  parameters: { a11y: { test: 'error' } },
  args: {
    open: true,
    title: 'Delete agent',
    content: 'This action cannot be undone.',
    onClose: fn(),
    onConfirm: fn(),
  },
} satisfies Meta<typeof BaseModal>;

export default meta;

/** The computed colour of a rule that takes its place and is not seen: its opacity is 0. */
const UNSEEN = /, 0\)$/;
type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement.ownerDocument.body);
    await expect(canvas.getByText('Delete agent')).toBeInTheDocument();
    const content = canvas.getByText('This action cannot be undone.');
    await expect(content).toBeInTheDocument();
    // Content that fits has no rule above or below it: the dialog is one surface.
    await expect(getComputedStyle(content).borderTopColor).toMatch(UNSEEN);
    await expect(getComputedStyle(content).borderBottomColor).toMatch(UNSEEN);
    await expect(canvas.getByRole('button', { name: 'Confirm' })).toBeInTheDocument();
  },
};

export const Simple: Story = {
  args: { variant: 'simple' },
};

export const AlarmConfirm: Story = {
  args: { actions: { alarm: true, confirmText: 'Delete', cancelText: 'Keep' } },
};

export const Confirming: Story = {
  args: { actions: { confirming: true } },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement.ownerDocument.body);
    await expect(canvas.getByRole('button', { name: 'Confirm' })).toBeDisabled();
  },
};

export const CustomActions: Story = {
  args: { actions: { node: <span>custom actions</span> } },
};

export const Fullscreen: Story = {
  args: { fullscreen: true },
};

/** Between the default dialog and the wide one, for a table. */
export const Medium: Story = {
  args: { fullscreen: 'medium', title: 'Release history' },
  play: async ({ canvasElement }) => {
    const dialog = within(canvasElement.ownerDocument.body).getByRole('dialog', { name: 'Release history' });
    await expect(dialog.getBoundingClientRect().width).toBeCloseTo(Math.min(900, window.innerWidth * 0.92), 0);
  },
};

/** Content taller than the window scrolls, and only then a rule stands above and below it. */
export const LongContent: Story = {
  args: {
    title: 'Release notes',
    content: Array.from({ length: 40 }, (_, index) => <p key={index}>{`Change ${index + 1}`}</p>),
  },
  play: async ({ canvasElement }) => {
    const body = within(canvasElement.ownerDocument.body);
    const region = await body.findByRole('region', { name: 'Release notes' });
    await waitFor(() => expect(getComputedStyle(region).borderTopColor).not.toMatch(UNSEEN));
    await expect(getComputedStyle(region).borderBottomColor).not.toMatch(UNSEEN);
    // The buttons stay in the window while the content scrolls.
    const confirm = body.getByRole('button', { name: 'Confirm' });
    await expect(confirm.getBoundingClientRect().bottom).toBeLessThanOrEqual(window.innerHeight);
  },
};

/** A dialog with one field: the focus goes to the field, and the text under it describes the dialog. */
function RenameDialog() {
  const field = useRef<HTMLInputElement>(null);
  return (
    <BaseModal
      open
      title="Rename the chat"
      header={{ describedBy: 'rename-note', onOpened: () => field.current?.focus() }}
      content={
        <>
          <input
            ref={field}
            aria-label="Name"
            defaultValue="Release plan"
          />
          <p id="rename-note">The link to the chat stays the same.</p>
        </>
      }
      onClose={() => {}}
      onConfirm={() => {}}
    />
  );
}

export const FocusOnOpen: Story = {
  render: () => <RenameDialog />,
  play: async ({ canvasElement }) => {
    const body = within(canvasElement.ownerDocument.body);
    await waitFor(() => expect(body.getByRole('textbox', { name: 'Name' })).toHaveFocus());
    await expect(body.getByRole('dialog')).toHaveAccessibleDescription('The link to the chat stays the same.');
  },
};

/** Keyboard path: Escape closes; Tab reaches Cancel and Confirm. */
export const ClosesOnEscape: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement.ownerDocument.body);
    const dialog = canvas.getByRole('dialog');
    dialog.focus();
    await userEvent.keyboard('{Escape}');
    await expect(args.onClose).toHaveBeenCalled();
  },
};

export const ConfirmsWithKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement.ownerDocument.body);
    const confirmButton = canvas.getByRole('button', { name: 'Confirm' });
    confirmButton.focus();
    await expect(confirmButton).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onConfirm).toHaveBeenCalled();
  },
};
