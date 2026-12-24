import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { EliteaApiError } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { IconPickerDialog } from './IconPickerDialog';

function renderPicker(overrides: Partial<React.ComponentProps<typeof IconPickerDialog>> = {}) {
  const onUpload = vi.fn().mockResolvedValue(undefined);
  renderWithTheme(
    <IconPickerDialog
      open
      onClose={vi.fn()}
      placeholderName="Skill"
      defaultIcons={[]}
      uploadedIcons={[]}
      onSelectIcon={vi.fn()}
      onUpload={onUpload}
      onDeleteIcon={vi.fn()}
      uploadLimits={{ extensions: ['.png', '.jpg'], maxBytes: 1024 }}
      {...overrides}
    />,
  );
  return { onUpload };
}

// applyAccept: false, because the file input's `accept` would make user-event
// drop the wrong format before the component's own check ever runs.
const user = () => userEvent.setup({ applyAccept: false });

describe('IconPickerDialog upload validation (#2107)', () => {
  it('refuses an unsupported format with a message and does not upload', async () => {
    const { onUpload } = renderPicker();
    await user().upload(screen.getByTestId('icon-picker-file-input'), new File(['x'], 'icon.tiff', { type: 'image/tiff' }));
    expect(await screen.findByTestId('icon-picker-upload-error')).toHaveTextContent('Unsupported file format');
    expect(onUpload).not.toHaveBeenCalled();
  });

  it('refuses an oversized file with a message and does not upload', async () => {
    const { onUpload } = renderPicker();
    const big = new File([new Uint8Array(2048)], 'icon.png', { type: 'image/png' });
    await user().upload(screen.getByTestId('icon-picker-file-input'), big);
    expect(await screen.findByTestId('icon-picker-upload-error')).toHaveTextContent('File size exceeds 1 KB');
    expect(onUpload).not.toHaveBeenCalled();
  });

  it('shows the server refusal instead of swallowing it', async () => {
    const refusal = new EliteaApiError({
      kind: 'http',
      status: 400,
      url: '/upload',
      body: { error: 'Unsupported file format. Upload a PNG image.' },
    } as never);
    const onUpload = vi.fn().mockRejectedValue(refusal);
    renderPicker({ onUpload, uploadLimits: { extensions: ['.png'] } });
    // jsdom cannot decode an image; a TIFF-typed file skips the decode step.
    await user().upload(screen.getByTestId('icon-picker-file-input'), new File(['x'], 'icon.png', { type: 'image/tiff' }));
    await waitFor(() =>
      expect(screen.getByTestId('icon-picker-upload-error')).toHaveTextContent('Unsupported file format. Upload a PNG image.'),
    );
  });

  it('says a non-HTTP failure is a connection problem, not a refusal', async () => {
    const onUpload = vi.fn().mockRejectedValue(new TypeError('Failed to fetch'));
    renderPicker({ onUpload, uploadLimits: { extensions: ['.png'] } });
    await user().upload(screen.getByTestId('icon-picker-file-input'), new File(['x'], 'icon.png', { type: 'image/tiff' }));
    await waitFor(() => expect(screen.getByTestId('icon-picker-upload-error')).toHaveTextContent('Check your connection'));
  });
});

describe('IconPickerDialog choice', () => {
  const icons = [{ name: 'square', url: 'data:image/png;base64,AAAA' }];

  it('a keyboard user chooses an icon: the tile is a button', async () => {
    const onSelectIcon = vi.fn();
    renderPicker({ defaultIcons: icons, onSelectIcon });
    const tile = screen.getByRole('button', { name: 'square' });
    tile.focus();
    await userEvent.keyboard('{Enter}');
    expect(onSelectIcon).toHaveBeenCalledWith('square');
  });

  it('after an icon is chosen, the letter is still there to go back to', async () => {
    const onSelectIcon = vi.fn();
    renderPicker({ defaultIcons: icons, selectedIcon: icons[0], onSelectIcon });
    const letter = screen.getByRole('button', { name: 'S' });
    expect(letter).toHaveAttribute('aria-pressed', 'false');
    expect(screen.getByRole('button', { name: 'square' })).toHaveAttribute('aria-pressed', 'true');
    await userEvent.click(letter);
    expect(onSelectIcon).toHaveBeenCalledWith(null);
  });

  it('names the spinners', () => {
    renderPicker({ loadingDefaultIcons: true, loadingUploadedIcons: true });
    expect(screen.getByRole('progressbar', { name: 'Loading icons' })).toBeInTheDocument();
  });
});
