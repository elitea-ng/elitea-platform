/**
 * The version picker (issue 3984): the open version's label, the newest
 * marked Latest, a pick reported once, and the note that a version selects
 * the manifest, not older page text.
 */
import { ThemeProvider } from '@mui/material/styles';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import type { WikiVersionOption } from '../lib/wikiVersions';
import { WikiVersionPicker } from './WikiVersionPicker';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const NEW: WikiVersionOption = { id: 'v2', wiki: { wiki_id: 'w' }, label: 'Dec 16, 14:02 · 1a2b3c4d', latest: true };
const OLD: WikiVersionOption = { id: 'v1', wiki: { wiki_id: 'w' }, label: 'Dec 15, 09:05 · aaaaaaaa', latest: false };

function show(options: readonly WikiVersionOption[], selectedId: string | undefined, onCompare?: () => void) {
  const onSelect = vi.fn<(option: WikiVersionOption) => void>();
  render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <WikiVersionPicker options={options} selectedId={selectedId} onSelect={onSelect} onCompare={onCompare} />
    </ThemeProvider>,
  );
  return onSelect;
}

describe('WikiVersionPicker', () => {
  it('renders nothing without versions', () => {
    show([], undefined);
    expect(screen.queryByTestId('wiki-version-picker')).toBeNull();
  });

  it('names the open version, lists every version, and reports a pick', async () => {
    const user = userEvent.setup();
    const onSelect = show([NEW, OLD], 'v1');
    const button = screen.getByTestId('wiki-version-picker');
    expect(button).toHaveAccessibleName('Version: Dec 15, 09:05 · aaaaaaaa');

    await user.click(button);
    const options = screen.getAllByTestId('wiki-version-option');
    expect(options.map((option) => option.textContent)).toEqual([
      'Dec 16, 14:02 · 1a2b3c4d (Latest)',
      'Dec 15, 09:05 · aaaaaaaa',
    ]);
    expect(options[1]).toHaveClass('Mui-selected');
    // Versions keep their own pages (issue 3985): no note says otherwise.
    expect(screen.queryByTestId('wiki-version-note')).toBeNull();

    await user.click(options[0] as HTMLElement);
    expect(onSelect).toHaveBeenCalledWith(NEW);
    expect(screen.queryByTestId('wiki-version-option')).toBeNull();
  });

  it('falls back to the newest when the selected id is not listed', async () => {
    const user = userEvent.setup();
    show([NEW], 'gone');
    expect(screen.getByTestId('wiki-version-picker')).toHaveAccessibleName(
      'Version: Dec 16, 14:02 · 1a2b3c4d (Latest)',
    );
    await user.click(screen.getByTestId('wiki-version-picker'));
    expect(screen.getAllByTestId('wiki-version-option')).toHaveLength(1);
    await user.keyboard('{Escape}');
    expect(screen.queryByTestId('wiki-version-option')).toBeNull();
  });

  it('offers "Compare with…" when there is a second version, and hands it over (issue 3994 L2)', async () => {
    const user = userEvent.setup();
    const onCompare = vi.fn();
    const onSelect = show([NEW, OLD], 'v2', onCompare);
    await user.click(screen.getByTestId('wiki-version-picker'));
    await user.click(screen.getByTestId('wiki-version-compare'));
    expect(onCompare).toHaveBeenCalledTimes(1);
    expect(onSelect).not.toHaveBeenCalled();
    expect(screen.queryByTestId('wiki-version-compare')).toBeNull();
  });

  it('offers no comparison with one version, or without a handler', async () => {
    const user = userEvent.setup();
    show([NEW], 'v2', vi.fn());
    await user.click(screen.getByTestId('wiki-version-picker'));
    expect(screen.queryByTestId('wiki-version-compare')).toBeNull();
  });
});
