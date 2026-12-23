import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { IconPickerDialog } from '.';

/** A drawn icon, so the story needs no file and no server. */
function picture(shape: string): string {
  return `data:image/svg+xml,${encodeURIComponent(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 36 36"><rect width="36" height="36" fill="slateblue"/>${shape}</svg>`)}`;
}

const defaultIcons = [
  { name: 'circle', url: picture('<circle cx="18" cy="18" r="9" fill="white"/>') },
  { name: 'square', url: picture('<rect x="10" y="10" width="16" height="16" fill="white"/>') },
];
const uploadedIcons = [{ name: 'team.png', url: picture('<path d="M18 8l10 18H8z" fill="white"/>') }];

const meta = {
  title: 'shared/ui/IconPickerDialog',
  component: IconPickerDialog,
  parameters: { a11y: { test: 'error' } },
  args: {
    open: true,
    onClose: fn(),
    placeholderName: 'Release notes',
    defaultIcons,
    uploadedIcons,
    onSelectIcon: fn(),
    onUpload: fn(() => Promise.resolve()),
    onDeleteIcon: fn(() => Promise.resolve()),
    uploadLimits: { extensions: ['.png'], maxBytes: 1024 },
  },
} satisfies Meta<typeof IconPickerDialog>;

export default meta;
type Story = StoryObj<typeof meta>;

async function openDialog(canvasElement: HTMLElement) {
  const dialog = await within(canvasElement.ownerDocument.body).findByRole('dialog', { name: 'Choose an icon' });
  // The dialog fades in.
  await waitFor(() => expect(within(dialog).getByText('Default')).toBeVisible());
  return within(dialog);
}

const QUESTION = 'Are you sure to delete this icon?';

/** The question is a second dialog, found by its own title. */
async function openQuestion(canvasElement: HTMLElement) {
  const question = await within(canvasElement.ownerDocument.body).findByRole('dialog', { name: 'Warning' });
  await waitFor(() => expect(within(question).getByText(QUESTION)).toBeVisible());
  return within(question);
}

/** Without an icon of its own the skill has the first letter of its name. A click chooses an icon and closes the dialog. */
export const Default: Story = {
  play: async ({ canvasElement, args }) => {
    const dialog = await openDialog(canvasElement);
    await expect(dialog.getByText('R')).toBeVisible();
    await userEvent.click(dialog.getByRole('img', { name: 'square' }));
    await expect(args.onSelectIcon).toHaveBeenCalledWith('square');
    await expect(args.onClose).toHaveBeenCalledOnce();
  },
};

/** The icon is chosen with the keyboard. With an icon chosen, the letter is still a tile to go back to. */
export const KeyboardAndBackToLetter: Story = {
  args: { selectedIcon: { name: 'square' } },
  play: async ({ canvasElement, args }) => {
    const dialog = await openDialog(canvasElement);
    await expect(dialog.getByRole('button', { name: 'square' })).toHaveAttribute('aria-pressed', 'true');
    const letter = dialog.getByRole('button', { name: 'R' });
    letter.focus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onSelectIcon).toHaveBeenCalledWith(null);
  },
};

/** A picture that does not load is replaced with the first letter of its name. */
export const BrokenPicture: Story = {
  args: { defaultIcons: [{ name: 'gone', url: 'data:image/png;base64,AAAA' }] },
  play: async ({ canvasElement }) => {
    const dialog = await openDialog(canvasElement);
    await expect(await dialog.findByText('G')).toBeVisible();
    await expect(dialog.queryByRole('img', { name: 'gone' })).not.toBeInTheDocument();
  },
};

/** The delete button is on the icon when it has the focus, and asks first. The deleted icon was in use, so the choice goes back to the default. */
export const DeletesByKeyboard: Story = {
  args: { selectedIcon: { name: 'team.png' } },
  play: async ({ canvasElement, args }) => {
    const dialog = await openDialog(canvasElement);
    const remove = dialog.getByRole('button', { name: 'Delete the icon' });
    await userEvent.tab();
    await expect(dialog.getByRole('button', { name: 'Close' })).toHaveFocus();
    // The letter and the icons before it are buttons too.
    for (let step = 0; step < 10 && remove !== canvasElement.ownerDocument.activeElement; step += 1) await userEvent.tab();
    await expect(remove).toHaveFocus();
    await waitFor(() => expect(getComputedStyle(remove).opacity).toBe('1'));
    await userEvent.keyboard('{Enter}');
    const question = await openQuestion(canvasElement);
    await expect(args.onDeleteIcon).not.toHaveBeenCalled();
    await userEvent.click(question.getByRole('button', { name: 'Delete' }));
    await expect(args.onDeleteIcon).toHaveBeenCalledWith('team.png');
    await waitFor(() => expect(args.onSelectIcon).toHaveBeenCalledWith(null));
    await expect(args.onClose).not.toHaveBeenCalled();
    await waitFor(() => expect(within(canvasElement.ownerDocument.body).queryByText(QUESTION)).not.toBeInTheDocument());
  },
};

/** The question is open, and the icon is still there. */
export const AsksBeforeDelete: Story = {
  play: async ({ canvasElement, args }) => {
    const dialog = await openDialog(canvasElement);
    await userEvent.click(dialog.getByRole('button', { name: 'Delete the icon' }));
    const question = await openQuestion(canvasElement);
    await expect(question.getByRole('heading', { name: 'Warning' })).toBeVisible();
    await expect(question.getByRole('button', { name: 'Cancel' })).toBeEnabled();
    await expect(args.onDeleteIcon).not.toHaveBeenCalled();
  },
};

export const NoUploadedIcons: Story = {
  args: { uploadedIcons: [] },
  play: async ({ canvasElement }) => {
    const dialog = await openDialog(canvasElement);
    await expect(dialog.getByText('No uploaded icons yet')).toBeVisible();
  },
};

export const Loading: Story = {
  args: { defaultIcons: [], uploadedIcons: [], loadingDefaultIcons: true, loadingUploadedIcons: true },
  play: async ({ canvasElement }) => {
    const dialog = await openDialog(canvasElement);
    await expect(dialog.getByRole('progressbar', { name: 'Loading icons' })).toBeVisible();
    await expect(dialog.queryByText('No uploaded icons yet')).not.toBeInTheDocument();
  },
};

/** The file is refused before it is sent. */
export const FileTooLarge: Story = {
  play: async ({ canvasElement, args }) => {
    const dialog = await openDialog(canvasElement);
    const file = new File([new Uint8Array(2048)], 'large.png', { type: 'image/png' });
    await userEvent.upload(dialog.getByTestId('icon-picker-file-input'), file);
    await expect(await dialog.findByRole('alert')).toHaveTextContent('File size exceeds 1 KB.');
    await expect(args.onUpload).not.toHaveBeenCalled();
  },
};

/** The upload is in progress: a second one is not possible. */
export const Uploading: Story = {
  args: { onUpload: fn(() => new Promise<void>(() => undefined)), uploadLimits: { extensions: ['.tiff'] } },
  play: async ({ canvasElement, args }) => {
    const dialog = await openDialog(canvasElement);
    // The browser cannot read a TIFF, so the dialog sends the largest size of an icon.
    const file = new File(['x'], 'icon.tiff', { type: 'image/tiff' });
    await userEvent.upload(dialog.getByTestId('icon-picker-file-input'), file);
    await waitFor(() => expect(args.onUpload).toHaveBeenCalledWith(file, { width: 64, height: 64 }));
    await expect(dialog.getByRole('button', { name: 'Upload an icon' })).toBeDisabled();
    await expect(dialog.getByRole('progressbar', { name: 'Uploading the icon' })).toBeVisible();
  },
};
