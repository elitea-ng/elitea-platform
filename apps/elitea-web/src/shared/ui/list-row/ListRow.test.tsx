import { fireEvent, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme, spacingStep as step } from '../lib/testTheme';
import { ListRow, ListRows } from '.';

/** Emitted rules of an element's classes, with the media query they sit in (jsdom applies neither hover nor media). */
function rulesFor(element: Element) {
  const rules: { selector: string; style: CSSStyleDeclaration; media: string }[] = [];
  const visit = (list: CSSRuleList, media = '') => {
    for (const rule of Array.from(list)) {
      if (
        rule instanceof CSSStyleRule &&
        Array.from(element.classList).some((name) => rule.selectorText.startsWith(`.${name}`))
      ) {
        rules.push({ selector: rule.selectorText, style: rule.style, media });
      } else if (rule instanceof CSSMediaRule) {
        visit(rule.cssRules, rule.conditionText);
      }
    }
  };
  for (const sheet of Array.from(document.styleSheets)) visit(sheet.cssRules);
  return rules;
}

/** The value a property ends with across the element's rules for one selector shape (later rules win). */
function lastValue(element: Element, match: (selector: string) => boolean, property: string, media = ''): string {
  const values = rulesFor(element)
    .filter((rule) => rule.media === media && match(rule.selector))
    .map((rule) => rule.style.getPropertyValue(property))
    .filter((value) => value !== '');
  return values.at(-1) ?? '';
}

/** Whether one part of a selector list is the element's class followed by exactly `suffix` (`''` is the class alone). */
const exactly = (suffix: string) => (selector: string) =>
  selector.split(/,\s*/).some((part) => part.replace(/^\.[\w-]+/, '') === suffix);
const base = exactly('');
/** The neutral fill of a chosen row (`lib/rowFill`). */
const CHOSEN = 'color-mix(in srgb, var(--el-palette-role-textMuted) 14%, transparent)';

describe('ListRows', () => {
  it('renders a plain list with no menu surface', () => {
    renderWithTheme(
      <ListRows aria-label="Folders" data-testid="rows">
        <ListRow primary="Inbox" />
      </ListRows>,
    );
    const list = screen.getByRole('list', { name: 'Folders' });
    expect(list.tagName).toBe('UL');
    expect(list).not.toHaveClass('MuiList-root');
    expect(lastValue(list, base, 'list-style')).toBe('none');
    expect(lastValue(list, base, 'padding')).toBe('0px');
    expect(lastValue(list, base, 'margin')).toBe('0px');
    for (const property of ['background', 'background-color', 'border', 'box-shadow', 'min-width']) {
      expect(lastValue(list, base, property)).toBe('');
    }
    expect(within(list).getAllByRole('listitem')).toHaveLength(1);
  });

  it('framed: puts the rows on one surface', () => {
    renderWithTheme(
      <ListRows framed aria-label="Folders">
        <ListRow primary="Inbox" />
      </ListRows>,
    );
    const list = screen.getByRole('list', { name: 'Folders' });
    expect(lastValue(list, base, 'border')).toBe('0.0625rem solid var(--el-palette-role-border)');
    expect(lastValue(list, base, 'background')).toBe('var(--el-palette-background-card-default)');
    expect(lastValue(list, base, 'border-radius')).toBe('var(--el-shape-radiusMd)');
  });

  it('states the list role outright, so Safari keeps it on an unstyled list', () => {
    renderWithTheme(
      <ListRows aria-label="Folders">
        <ListRow primary="Inbox" />
      </ListRows>,
    );
    expect(screen.getByRole('list', { name: 'Folders' })).toHaveAttribute('role', 'list');
  });
});

describe('ListRow', () => {
  it('renders a static row with no button, both lines, and the default height and padding', () => {
    renderWithTheme(
      <ListRows>
        <ListRow primary="Inbox" secondary="12 chats" data-testid="row" />
      </ListRows>,
    );
    const row = screen.getByTestId('row');
    expect(row.tagName).toBe('LI');
    expect(within(row).queryByRole('button')).toBeNull();
    expect(row).not.toHaveAttribute('tabindex');
    expect(lastValue(within(row).getByText('Inbox'), base, 'color')).toBe('var(--el-palette-role-text)');
    expect(within(row).getByText('12 chats').tagName).toBe('P');
    const box = row.firstElementChild as HTMLElement;
    expect(lastValue(box, base, 'min-height')).toBe('2.5rem');
    expect(lastValue(box, base, 'padding-top')).toBe(step(1));
    expect(lastValue(box, base, 'padding-left')).toBe(step(2));
    expect(lastValue(box, base, 'gap')).toBe(step(1.5));
  });

  it('takes the dense height and padding from the list', () => {
    renderWithTheme(
      <ListRows dense>
        <ListRow primary="Inbox" onClick={() => {}} />
      </ListRows>,
    );
    const button = screen.getByRole('button', { name: 'Inbox' });
    expect(lastValue(button, base, 'min-height')).toBe('2rem');
    expect(lastValue(button, base, 'padding-top')).toBe(step(0.5));
    expect(lastValue(button, base, 'padding-left')).toBe(step(1));
  });

  it('calls onClick with no arguments and marks the selected row as current', () => {
    const onClick = vi.fn();
    renderWithTheme(
      <ListRows>
        <ListRow primary="Inbox" selected onClick={onClick} />
        <ListRow primary="Archive" onClick={() => {}} />
      </ListRows>,
    );
    const inbox = screen.getByRole('button', { name: 'Inbox' });
    fireEvent.click(inbox);
    expect(onClick).toHaveBeenCalledTimes(1);
    expect(onClick).toHaveBeenCalledWith();
    expect(inbox).toHaveAttribute('aria-current', 'true');
    expect(inbox).toHaveClass('Mui-selected');
    expect(screen.getByRole('button', { name: 'Archive' })).not.toHaveAttribute('aria-current');
  });

  it('paints hover, selected and selected hover on the whole row, and the focus ring on the button', () => {
    renderWithTheme(
      <ListRows>
        <ListRow primary="Inbox" selected onClick={() => {}} data-testid="selected" />
        <ListRow primary="Archive" onClick={() => {}} data-testid="plain" />
      </ListRows>,
    );
    const selected = screen.getByTestId('selected');
    const plain = screen.getByTestId('plain');
    expect(lastValue(selected, base, 'background-color')).toBe(CHOSEN);
    expect(lastValue(selected, exactly(':hover'), 'background-color')).toBe(CHOSEN);
    expect(lastValue(selected, base, 'border-radius')).toBe('var(--el-shape-radiusSm)');
    expect(lastValue(plain, base, 'background-color')).toBe('');
    expect(lastValue(plain, exactly(':hover'), 'background-color')).toBe('var(--el-palette-role-hover)');
    const button = screen.getByRole('button', { name: 'Inbox' });
    expect(lastValue(button, exactly('.Mui-focusVisible'), 'outline')).toBe('0.125rem solid var(--el-palette-focus-ring)');
    expect(lastValue(button, exactly('.Mui-focusVisible'), 'outline-offset')).toBe('-0.125rem');
    expect(lastValue(button, base, 'border-radius')).toBe('var(--el-shape-radiusSm)');
    // The button paints no state of its own, so a focused row keeps its fill and MUI's tints never show.
    for (const suffix of ['', ':hover', '.Mui-selected', '.Mui-selected:hover', '.Mui-focusVisible', '.Mui-selected.Mui-focusVisible']) {
      expect(lastValue(button, exactly(suffix), 'background-color')).toBe('transparent');
    }
  });

  it('keeps no hover fill on touch screens', () => {
    renderWithTheme(
      <ListRows>
        <ListRow primary="Inbox" onClick={() => {}} data-testid="plain" />
        <ListRow primary="Archive" selected onClick={() => {}} data-testid="selected" />
      </ListRows>,
    );
    expect(lastValue(screen.getByTestId('plain'), exactly(':hover'), 'background-color', '(hover: none)')).toBe(
      'transparent',
    );
    expect(lastValue(screen.getByTestId('selected'), exactly(':hover'), 'background-color', '(hover: none)')).toBe(CHOSEN);
  });

  it('outlines the selected row in forced colours, where its fill is dropped', () => {
    renderWithTheme(
      <ListRows>
        <ListRow primary="Inbox" selected onClick={() => {}} data-testid="selected" />
        <ListRow primary="Archive" onClick={() => {}} data-testid="plain" />
      </ListRows>,
    );
    expect(lastValue(screen.getByTestId('selected'), base, 'outline', '(forced-colors: active)')).toBe('0.0625rem solid Highlight');
    expect(lastValue(screen.getByTestId('plain'), base, 'outline', '(forced-colors: active)')).toBe('');
  });

  it('dims a disabled row, ignores clicks and emits no hover rules', () => {
    const onClick = vi.fn();
    renderWithTheme(
      <ListRows>
        <ListRow primary="Inbox" disabled onClick={onClick} data-testid="row" />
      </ListRows>,
    );
    const button = screen.getByRole('button', { name: 'Inbox' });
    fireEvent.click(button);
    expect(onClick).not.toHaveBeenCalled();
    expect(button).toHaveAttribute('aria-disabled', 'true');
    expect(button).toHaveAttribute('tabindex', '-1');
    expect(lastValue(button, (selector) => selector.endsWith('.Mui-disabled'), 'opacity')).toBe('0.5');
    for (const element of [screen.getByTestId('row'), button]) {
      expect(
        rulesFor(element).some(
          ({ selector, style }) => selector.endsWith(':hover') && /role-hover|role-textMuted/.test(style.getPropertyValue('background-color')),
        ),
      ).toBe(false);
    }
  });

  it('dims the actions of a disabled row and makes them inert', () => {
    renderWithTheme(
      <ListRows>
        <ListRow
          primary="Inbox"
          disabled
          onClick={() => {}}
          actions={<button type="button">Delete</button>}
          data-testid="off"
        />
        <ListRow
          primary="Archive"
          onClick={() => {}}
          actions={<button type="button">Delete</button>}
          data-testid="on"
        />
      </ListRows>,
    );
    const off = screen.getByTestId('off').lastElementChild as HTMLElement;
    const on = screen.getByTestId('on').lastElementChild as HTMLElement;
    expect(off).toHaveAttribute('inert');
    expect(lastValue(off, base, 'opacity')).toBe('0.5');
    expect(on).not.toHaveAttribute('inert');
    expect(lastValue(on, base, 'opacity')).toBe('');
  });

  it('puts start and end inside the click area and actions outside it', () => {
    renderWithTheme(
      <ListRows>
        <ListRow
          primary="Inbox"
          start={<span data-testid="icon" />}
          end={<span data-testid="count">12</span>}
          actions={<button type="button">More</button>}
          onClick={() => {}}
          data-testid="row"
        />
      </ListRows>,
    );
    const row = screen.getByTestId('row');
    const button = within(row).getByRole('button', { name: 'Inbox 12' });
    expect(within(button).getByTestId('icon')).toBeInTheDocument();
    expect(within(button).getByTestId('count')).toBeInTheDocument();
    const more = within(row).getByRole('button', { name: 'More' });
    expect(button.contains(more)).toBe(false);
  });

  it('draws no empty element for an absent slot', () => {
    renderWithTheme(
      <ListRows>
        <ListRow primary="Inbox" start={false} end="" secondary={null} actions={undefined} data-testid="row" />
      </ListRows>,
    );
    const row = screen.getByTestId('row');
    expect(row.children).toHaveLength(1);
    const box = row.firstElementChild as HTMLElement;
    expect(box.children).toHaveLength(1);
    expect(row.querySelector('p')).toBeNull();
  });

  it('renders a static row when onClick is not a function at run time', () => {
    renderWithTheme(
      <ListRows>
        <ListRow primary="Inbox" {...({ onClick: 'nope' } as unknown as object)} data-testid="row" />
      </ListRows>,
    );
    expect(within(screen.getByTestId('row')).queryByRole('button')).toBeNull();
  });

  it('reports a row rendered outside ListRows, once', async () => {
    // The report is once per module: a fresh copy of it, so no other test's orphan row has used it up.
    vi.resetModules();
    const { ListRow: FreshListRow } = await import('.');
    const error = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    renderWithTheme(
      <div>
        <FreshListRow primary="Inbox" />
        <FreshListRow primary="Archive" />
      </div>,
    );
    const orphan = error.mock.calls.filter(([message]) => String(message).startsWith('ListRow: render it inside ListRows'));
    expect(orphan).toHaveLength(1);
    error.mockRestore();
  });

  it('is a link when it has an address, and lets its handler stop the page load', () => {
    const onClick = vi.fn((event: { preventDefault: () => void }) => event.preventDefault());
    renderWithTheme(
      <ListRows>
        <ListRow primary="Inbox" href="/chat/1" selected onClick={onClick} dataAttributes={{ 'data-chat-id': 'c1' }} data-testid="row" />
        <ListRow primary="Archive" href="/chat/2" />
      </ListRows>,
    );
    const link = screen.getByRole('link', { name: 'Inbox' });
    expect(link).toHaveAttribute('href', '/chat/1');
    expect(link).toHaveAttribute('aria-current', 'true');
    expect(screen.getByTestId('row')).toHaveAttribute('data-chat-id', 'c1');
    expect(fireEvent.click(link)).toBe(false);
    expect(onClick).toHaveBeenCalledTimes(1);
    expect(screen.getByRole('link', { name: 'Archive' })).toHaveAttribute('href', '/chat/2');
    expect(screen.queryAllByRole('button')).toHaveLength(0);
  });

  it('leaves a click that asks for a new tab to the browser', () => {
    const onClick = vi.fn((event: { preventDefault: () => void }) => event.preventDefault());
    renderWithTheme(
      <ListRows>
        <ListRow primary="Inbox" href="#inbox" onClick={onClick} />
      </ListRows>,
    );
    const link = screen.getByRole('link', { name: 'Inbox' });
    for (const key of ['metaKey', 'ctrlKey', 'shiftKey', 'altKey']) expect(fireEvent.click(link, { [key]: true }), key).toBe(true);
    expect(onClick).not.toHaveBeenCalled();
  });

  it('gives a status on a chosen row more of the text colour', () => {
    renderWithTheme(
      <ListRows>
        <ListRow primary="Inbox" selected onClick={() => {}} data-testid="selected" />
        <ListRow primary="Drafts" onClick={() => {}} data-testid="plain" />
      </ListRows>,
    );
    const onStatus = exactly(' [data-tone][data-variant="chip"]');
    expect(lastValue(screen.getByTestId('selected'), onStatus, 'color')).toBe('var(--status-ink-chosen)');
    expect(lastValue(screen.getByTestId('plain'), onStatus, 'color')).toBe('');
  });

  it('refuses selected and disabled on a static row by type', () => {
    renderWithTheme(
      <ListRows>
        {/* @ts-expect-error a static row has no selected state */}
        <ListRow primary="Inbox" selected />
        {/* @ts-expect-error a static row has no disabled state */}
        <ListRow primary="Archive" disabled />
      </ListRows>,
    );
    expect(screen.queryAllByRole('button')).toHaveLength(0);
  });
});
