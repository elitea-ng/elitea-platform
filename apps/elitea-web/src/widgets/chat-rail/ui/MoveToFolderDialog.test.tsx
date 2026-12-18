/**
 * "Move to folder…": the folders and "No folder" as shared list rows, the
 * current one marked, a choice made by pointer or keyboard.
 */
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { MoveToFolderDialog } from './MoveToFolderDialog';

/**
 * The winning value of a property on an element across the document's style rules, by specificity (classes,
 * attributes and pseudo-classes counted) and then source order. jsdom's computed style ignores specificity, and the
 * dialog's top padding is decided by it: MUI zeroes it with a two-class sibling rule, the dialog outranks that.
 */
function winning(element: Element, ...properties: string[]): string {
  let best = { weight: -1, value: '' };
  for (const sheet of Array.from(document.styleSheets)) {
    for (const rule of Array.from(sheet.cssRules)) {
      if (!(rule instanceof CSSStyleRule)) continue;
      // A shorthand holding var() stays unexpanded in jsdom, so a longhand is also read from its shorthand.
      const value = properties.map((property) => rule.style.getPropertyValue(property)).find((v) => v !== '') ?? '';
      if (value === '') continue;
      for (const part of rule.selectorText.split(/,\s*/)) {
        if (!element.matches(part)) continue;
        const weight = (part.match(/[.:[]/g) ?? []).length;
        if (weight >= best.weight) best = { weight, value };
      }
    }
  }
  return best.value;
}

const FOLDERS = [
  { id: 'f1', name: 'Specs' },
  { id: 'f2', name: 'Research' },
];

function mount(currentFolderId: string | null) {
  const onClose = vi.fn();
  const onMove = vi.fn();
  renderWithTheme(
    <MoveToFolderDialog open name="Release notes" folders={FOLDERS} currentFolderId={currentFolderId} onClose={onClose} onMove={onMove} />,
  );
  return { onClose, onMove, list: screen.getByTestId('shell-move-to-folder') };
}

describe('MoveToFolderDialog', () => {
  it('lists every folder and "No folder" as buttons in a plain list, named once by the title', () => {
    const { list } = mount(null);
    expect(list.tagName).toBe('UL');
    expect(list).not.toHaveClass('MuiList-root');
    expect(list).not.toHaveAttribute('aria-label');
    expect(list).not.toHaveAttribute('aria-labelledby');
    expect(within(list).getAllByRole('button').map((row) => row.textContent)).toEqual(['Specs', 'Research', 'No folder']);
    expect(screen.getByRole('dialog', { name: 'Move “Release notes” to' })).toBeInTheDocument();
  });

  it('separates the list from the title with one line and keeps a spacing-1 inset on every side', () => {
    const { list } = mount(null);
    const content = list.parentElement as HTMLElement;
    expect(content).toHaveClass('MuiDialogContent-root');
    for (const side of ['top', 'right', 'bottom', 'left']) {
      expect(winning(content, `padding-${side}`, 'padding')).toBe('var(--el-spacing)');
    }
    expect(winning(content, 'border-top')).toBe('0.0625rem solid var(--el-palette-role-border)');
  });

  it('marks the folder that holds the conversation as current', () => {
    const { list } = mount('f2');
    expect(within(list).getByRole('button', { name: 'Research' })).toHaveAttribute('aria-current', 'true');
    expect(within(list).getByRole('button', { name: 'Specs' })).not.toHaveAttribute('aria-current');
    expect(within(list).getByRole('button', { name: 'No folder' })).not.toHaveAttribute('aria-current');
  });

  it('marks "No folder" as current when no folder holds the conversation', () => {
    const { list } = mount(null);
    expect(within(list).getByRole('button', { name: 'No folder' })).toHaveAttribute('aria-current', 'true');
  });

  it('closes and moves the conversation to the chosen folder', async () => {
    const user = userEvent.setup();
    const { list, onClose, onMove } = mount(null);
    await user.click(within(list).getByRole('button', { name: 'Specs' }));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onMove).toHaveBeenCalledWith('f1');
  });

  it('takes the conversation out of its folder with "No folder"', async () => {
    const user = userEvent.setup();
    const { list, onMove } = mount('f1');
    await user.click(within(list).getByRole('button', { name: 'No folder' }));
    expect(onMove).toHaveBeenCalledWith(null);
  });

  it('closes without a move when the current folder is chosen', async () => {
    const user = userEvent.setup();
    const { list, onClose, onMove } = mount('f2');
    await user.click(within(list).getByRole('button', { name: 'Research' }));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onMove).not.toHaveBeenCalled();
  });

  it('reaches the rows with Tab and chooses one with Enter or Space', async () => {
    const user = userEvent.setup();
    const { list, onMove } = mount(null);
    const specs = within(list).getByRole('button', { name: 'Specs' });
    // The dialog takes focus when it opens; the first Tab enters the list at its first row.
    await user.tab();
    expect(specs).toHaveFocus();
    await user.keyboard('{Enter}');
    expect(onMove).toHaveBeenLastCalledWith('f1');
    // The next Tab reaches the next row.
    await user.tab();
    expect(within(list).getByRole('button', { name: 'Research' })).toHaveFocus();
    await user.keyboard(' ');
    expect(onMove).toHaveBeenLastCalledWith('f2');
  });
});
