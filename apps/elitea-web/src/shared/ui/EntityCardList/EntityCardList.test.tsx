import { readFileSync } from 'node:fs';
import { basename, resolve } from 'node:path';

import { act, fireEvent } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { EntityCard } from './EntityCard';
import { EntityCardList } from './EntityCardList';
import { EntityEmptyState } from './EntityEmptyState';
import type { EmptyStateArt } from '../empty-state';
import { EntityListPagination } from './EntityListPagination';
import type { EntityListItem } from './model';

const ITEMS: readonly EntityListItem[] = [
  { id: '1', name: 'Meeting Prep Assistant', description: 'Prepares a call', createdAt: '2026-03-14T10:00:00Z' },
  { id: '2', name: 'Test Case Generator', description: 'Writes test cases', createdAt: '2026-03-15T10:00:00Z' },
];

describe('EntityCard', () => {
  it('renders the icon tile, the title, the author avatars and the tag chips', () => {
    const { getByTestId, getAllByTestId } = renderWithTheme(
      <EntityCard
        item={{
          id: '1',
          name: 'super-pipe',
          icon: <svg data-testid="glyph" />,
          authors: [{ id: 'a', name: 'Alexander Kharkevich' }],
          tags: [{ name: 'tag' }, { name: 'no1tag' }],
        }}
      />,
    );
    expect(getByTestId('entity-card-icon')).toBeInTheDocument();
    expect(getByTestId('entity-card-name')).toHaveTextContent('super-pipe');
    expect(getAllByTestId('entity-card-author-avatar')).toHaveLength(1);
    expect(getAllByTestId('entity-card-tag-chip').map((chip) => chip.textContent)).toEqual(['tag', 'no1tag']);
  });

  it('draws a placeholder avatar, not initials, for a deleted author (#6702)', () => {
    const { getAllByTestId, queryAllByTestId } = renderWithTheme(
      <EntityCard
        item={{
          id: '1',
          name: 'orphaned agent',
          authors: [{ id: 'gone', name: 'Deleted user', deleted: true }, { id: 'blank', name: '' }, { id: 'a', name: 'Ann Lee' }],
        }}
      />,
    );
    const avatars = getAllByTestId('entity-card-author-avatar');
    expect(avatars).toHaveLength(3);
    // The deleted author and a blank name both get the placeholder; no initials from "Deleted user".
    expect(queryAllByTestId('entity-card-deleted-author-avatar')).toHaveLength(2);
    expect(avatars[0]).not.toHaveTextContent('DU');
    expect(avatars[2]).toHaveTextContent('AL');
  });

  /* elitea_issues: #6062 — a long unbroken name wraps within the card instead of overflowing its boundary */
  it('wraps a long unbroken name instead of letting it overflow the card', () => {
    const { getByTestId } = renderWithTheme(
      <EntityCard item={{ id: '1', name: 'a'.repeat(80), authors: [], tags: [] }} />,
    );
    expect(getByTestId('entity-card-name')).toHaveStyle({ wordBreak: 'break-word' });
  });

  it('separates the author cluster from the tag strip with a divider, and drops it when there are no tags', () => {
    const withTags = renderWithTheme(
      <EntityCard item={{ id: '1', name: 'a', authors: [{ name: 'A' }], tags: [{ name: 't' }] }} />,
    );
    expect(withTags.getAllByTestId('entity-card-section-divider')).toHaveLength(1);
    withTags.unmount();

    const withoutTags = renderWithTheme(<EntityCard item={{ id: '2', name: 'b', authors: [{ name: 'A' }], tags: [] }} />);
    expect(withoutTags.queryAllByTestId('entity-card-section-divider')).toHaveLength(0);
  });

  it('caps the tag strip at two chips and counts the rest', () => {
    const { getAllByTestId, getByTestId } = renderWithTheme(
      <EntityCard item={{ id: '1', name: 'a', tags: [{ name: 'one' }, { name: 'two' }, { name: 'three' }] }} />,
    );
    expect(getAllByTestId('entity-card-tag-chip')).toHaveLength(2);
    expect(getByTestId('entity-card-tag-overflow')).toHaveTextContent('+1');
  });

  it('activates on a click anywhere on the card and through its title button', () => {
    const onClick = vi.fn();
    const { getByTestId, getByRole } = renderWithTheme(
      <EntityCard item={{ id: '1', name: 'Alpha', onClick, tags: [{ id: 't', name: 'python' }] }} />,
    );
    fireEvent.click(getByTestId('entity-card'));
    // The title is the card's one button, named by its visible text only
    // (WCAG 2.5.3); the tags stay outside it. A native button turns Enter and
    // Space into this same click, which bubbles to the card once.
    const open = getByRole('button', { name: 'Alpha' });
    expect(open).toBe(getByTestId('entity-card-name'));
    expect(getByTestId('entity-card')).not.toHaveAttribute('role');
    fireEvent.click(open);
    expect(onClick).toHaveBeenCalledTimes(2);
  });

  /*
   * #915, corrected: on a CARD the indicator is a marker, not a control.
   *
   * The card's title is a button, and a focusable widget beside it on the
   * card adds a tab stop with no purpose (and inside a widget role it is axe's
   * `nested-interactive`, impact "serious") — it failed
   * `agents.lifecycle.spec.ts`'s a11y check on every dashboard showing a
   * forked row. So the card states the fact and the TABLE row (asserted
   * separately below) carries the clickable link to the original.
   */
  it('renders a NON-interactive "Forked from" marker on the card', () => {
    const onClick = vi.fn();
    const onForkedFromClick = vi.fn();
    const { getByTestId, queryByRole } = renderWithTheme(
      <EntityCard item={{ id: '1', name: 'a', onClick, forkedFrom: { onClick: onForkedFromClick } }} />,
    );
    const marker = getByTestId('entity-card-forked-from');
    expect(marker).toHaveTextContent('Forked from');
    // Neither a widget role nor a tab stop — the two things `nested-interactive` fails on.
    expect(queryByRole('link')).not.toBeInTheDocument();
    expect(marker).not.toHaveAttribute('tabindex');
    // And a click on it does not silently do nothing DIFFERENT from the card:
    // it falls through to the card's own activation, like any other card text.
    fireEvent.click(marker);
    expect(onForkedFromClick).not.toHaveBeenCalled();
  });

  it('renders no "Forked from" marker for an un-forked item', () => {
    const { queryByTestId } = renderWithTheme(<EntityCard item={{ id: '1', name: 'a' }} />);
    expect(queryByTestId('entity-card-forked-from')).not.toBeInTheDocument();
  });
});

describe('row action (#2091)', () => {
  it('shows the action in the table without opening the row, and not at all on a card', () => {
    const onClick = vi.fn();
    const onAction = vi.fn();
    const items: readonly EntityListItem[] = [{ id: '1', name: 'Hired', onClick, action: { label: 'Undo hire', onClick: onAction } }];
    const table = renderWithTheme(<EntityCardList items={items} view="table" />);
    fireEvent.click(table.getByTestId('entity-row-action'));
    expect(onAction).toHaveBeenCalledTimes(1);
    expect(onClick).not.toHaveBeenCalled();
    table.unmount();
    const cards = renderWithTheme(<EntityCardList items={items} view="cards" />);
    expect(cards.queryByTestId('entity-row-action')).not.toBeInTheDocument();
  });
});

describe('a row of the table', () => {
  it('shows a fork whose source cannot be opened as plain words, with the reason and no link (#4972)', () => {
    const onClick = vi.fn();
    const table = renderWithTheme(
      <EntityCardList
        items={[{ id: '1', name: 'Fork', forkedFrom: { onClick, unavailableReason: 'The original was deleted, so the link is off.' } }]}
        view="table"
      />,
    );
    expect(table.queryByTestId('entity-row-forked-from')).not.toBeInTheDocument();
    const words = table.getByTestId('entity-row-forked-from-unavailable');
    expect(words).toHaveTextContent('Forked from');
    expect(words).not.toHaveAttribute('role', 'link');
    fireEvent.click(words);
    expect(onClick).not.toHaveBeenCalled();
  });

  it('opens from the keyboard through the name, which is a button', async () => {
    const onClick = vi.fn();
    const table = renderWithTheme(<EntityCardList items={[{ id: '1', name: 'Hired', onClick }]} view="table" />);
    table.getByRole('button', { name: 'Hired' }).focus();
    await userEvent.keyboard('{Enter}');
    expect(onClick).toHaveBeenCalledOnce();
  });

  it('has no button for a row that opens nothing', () => {
    const table = renderWithTheme(<EntityCardList items={[{ id: '1', name: 'Hired' }]} view="table" />);
    expect(table.queryByRole('button', { name: 'Hired' })).not.toBeInTheDocument();
  });
});

describe('EntityCardList', () => {
  it('renders one card per item in the grid view', () => {
    const { getAllByTestId } = renderWithTheme(
      <EntityCardList
        items={ITEMS}
        view="cards"
      />,
    );
    expect(getAllByTestId('entity-card')).toHaveLength(2);
  });

  it('renders a real table (not a role-annotated div soup) in the table view', () => {
    const { getAllByTestId, container } = renderWithTheme(
      <EntityCardList
        items={ITEMS}
        view="table"
      />,
    );
    expect(container.querySelector('table')).toBeInTheDocument();
    expect(getAllByTestId('entity-list-row')).toHaveLength(2);
  });

  // Issue 2050: sortable columns carry a sort icon, and the active one says which way.
  it('draws a sort icon on each sortable column header and flips it on click (issue 2050)', () => {
    const { getAllByTestId, getAllByRole } = renderWithTheme(
      <EntityCardList
        items={ITEMS}
        view="table"
      />,
    );
    expect(getAllByTestId('entity-list-sort-icon')).toHaveLength(2);
    const [nameHeader] = getAllByRole('columnheader');
    expect(nameHeader).toHaveAttribute('aria-sort', 'none');
    const button = (nameHeader as HTMLElement).querySelector('button') as HTMLButtonElement;
    expect(button.tagName).toBe('BUTTON');
    act(() => {
      fireEvent.click(button);
    });
    expect(nameHeader).toHaveAttribute('aria-sort', 'descending');
    act(() => {
      fireEvent.click(button);
    });
    expect(nameHeader).toHaveAttribute('aria-sort', 'ascending');
  });

  it('sorts from the keyboard: the header holds a focusable button that Enter activates (issue 2050)', async () => {
    const user = userEvent.setup();
    const { getAllByRole } = renderWithTheme(<EntityCardList items={ITEMS} view="table" />);
    const [nameHeader] = getAllByRole('columnheader');
    const button = (nameHeader as HTMLElement).querySelector('button') as HTMLButtonElement;
    button.focus();
    expect(button).toHaveFocus();
    await user.keyboard('{Enter}');
    expect(nameHeader).toHaveAttribute('aria-sort', 'descending');
  });

  /**
   * DEFECT this closes. With no `view` prop the grid reads `?view=` off the
   * URL, and it used to read it at RENDER TIME only — so the value moved and
   * nothing re-read it. The toggle lives in the page header and subscribes to
   * the router; the list body does not, so on the agents and pipelines list
   * pages the button took `aria-pressed="true"`, the address bar carried
   * `view=table`, and the panel below kept drawing cards for as long as E2E
   * waited (J14e, J16d).
   *
   * Nothing else changes here: no prop, no parent state, no router. A history
   * change alone has to reach the rendering, because a history change alone is
   * what the product does.
   */
  it('follows `?view=` when the URL moves under it, with no other change', async () => {
    const initial = window.location.href;
    try {
      const { getAllByTestId, queryAllByTestId, findAllByTestId } = renderWithTheme(<EntityCardList items={ITEMS} />);
      expect(getAllByTestId('entity-card')).toHaveLength(2);

      act(() => {
        window.history.pushState(null, '', '?view=table');
      });

      expect(await findAllByTestId('entity-list-row')).toHaveLength(2);
      expect(queryAllByTestId('entity-card')).toHaveLength(0);

      act(() => {
        window.history.pushState(null, '', '?view=cards');
      });

      expect(await findAllByTestId('entity-card')).toHaveLength(2);
      expect(queryAllByTestId('entity-list-row')).toHaveLength(0);
    } finally {
      window.history.replaceState(null, '', initial);
    }
  });

  it('shows the empty state only when the list is genuinely empty — never while loading or erroring', () => {
    const empty = (
      <EntityEmptyState
        title="No agents yet"
        description="Create your first agent."
      />
    );
    const loading = renderWithTheme(
      <EntityCardList
        items={[]}
        isLoading
        emptyState={empty}
      />,
    );
    expect(loading.container.querySelector('[data-testid="entity-empty-state"]')).toBeNull();
    expect(loading.getAllByTestId('entity-card-skeleton').length).toBeGreaterThan(0);
    loading.unmount();

    const failed = renderWithTheme(
      <EntityCardList
        items={[]}
        isError
        errorMessage="Boom"
        emptyState={empty}
      />,
    );
    expect(failed.container.querySelector('[data-testid="entity-empty-state"]')).toBeNull();
    expect(failed.getByRole('alert')).toHaveTextContent('Boom');
    failed.unmount();

    const blank = renderWithTheme(
      <EntityCardList
        items={[]}
        emptyState={empty}
      />,
    );
    expect(blank.getByTestId('entity-empty-state')).toBeInTheDocument();
  });

  it('renders the pagination footer only once there are rows', () => {
    const pagination = { page: 0, pageSize: 20, total: 40, onPageChange: vi.fn(), onPageSizeChange: vi.fn() };
    const withRows = renderWithTheme(
      <EntityCardList
        items={ITEMS}
        pagination={pagination}
      />,
    );
    expect(withRows.getByTestId('entity-list-page-info')).toHaveTextContent('1 - 20 of 40');
    withRows.unmount();

    const withoutRows = renderWithTheme(
      <EntityCardList
        items={[]}
        pagination={pagination}
      />,
    );
    expect(withoutRows.container.querySelector('[data-testid="entity-list-pagination"]')).toBeNull();
  });
});

describe('EntityListPagination', () => {
  it('renders nothing at all when there is nothing to page through', () => {
    const { queryByTestId } = renderWithTheme(
      <EntityListPagination
        page={0}
        pageSize={20}
        total={0}
        onPageChange={vi.fn()}
        onPageSizeChange={vi.fn()}
      />,
    );
    expect(queryByTestId('entity-list-pagination')).not.toBeInTheDocument();
  });

  it('disables the arrow that would leave the range, and steps the page otherwise', () => {
    const onPageChange = vi.fn();
    const { getByRole } = renderWithTheme(
      <EntityListPagination
        page={0}
        pageSize={20}
        total={40}
        onPageChange={onPageChange}
        onPageSizeChange={vi.fn()}
      />,
    );
    expect(getByRole('button', { name: 'Previous page' })).toBeDisabled();
    fireEvent.click(getByRole('button', { name: 'Next page' }));
    expect(onPageChange).toHaveBeenCalledWith(1);
  });
});

describe('EntityEmptyState', () => {
  it('paints both illustration variants so the theme, not JavaScript, picks one', () => {
    const { container } = renderWithTheme(
      <EntityEmptyState
        art="skills"
        title="No skills yet"
        description="Create your first skill."
      />,
    );
    expect(container.querySelectorAll('img')).toHaveLength(2);
  });

  it('shows the Create CTA only when the caller can act on it', () => {
    const onCreateClick = vi.fn();
    const withCta = renderWithTheme(
      <EntityEmptyState
        title="No skills yet"
        description="…"
        onCreateClick={onCreateClick}
      />,
    );
    fireEvent.click(withCta.getByRole('button', { name: 'Create' }));
    expect(onCreateClick).toHaveBeenCalledTimes(1);
    withCta.unmount();

    const withoutCta = renderWithTheme(
      <EntityEmptyState
        title="No skills yet"
        description="…"
      />,
    );
    expect(withoutCta.container.querySelector('button')).toBeNull();
  });
});

const EMPTY_STATE_ARTS: readonly EmptyStateArt[] = ['applications', 'skills', 'credentials'];

/** The `<img>` pair (light first, dark second) an empty state paints for one art. */
function renderArt(art: EmptyStateArt): readonly HTMLImageElement[] {
  const { container } = renderWithTheme(
    <EntityEmptyState
      art={art}
      title="Nothing yet"
      description="Create the first one."
    />,
  );
  return [...container.querySelectorAll('img')];
}

/** Width and height out of a WebP header — VP8X, VP8 (lossy) and VP8L (lossless). */
function readWebpSize(file: string): { width: number; height: number } {
  const bytes = readFileSync(file);
  const chunk = bytes.toString('ascii', 12, 16);
  if (chunk === 'VP8X') return { width: bytes.readUIntLE(24, 3) + 1, height: bytes.readUIntLE(27, 3) + 1 };
  if (chunk === 'VP8 ') return { width: bytes.readUInt16LE(26) & 0x3fff, height: bytes.readUInt16LE(28) & 0x3fff };
  const bits = bytes.readUInt32LE(21);
  return { width: (bits & 0x3fff) + 1, height: ((bits >> 14) & 0x3fff) + 1 };
}

/**
 * Issue #819 — the empty-state illustration paints on the DEVICE grid.
 *
 * The illustrations were painted `width: 15rem; height: auto`, so the box took
 * its height from the source bitmap's ratio: 240 * 512 / 720 = 170.65625px.
 * Every box under it inherited that fraction — measured in the pinned visual
 * container, the heading reported `getBoundingClientRect().top = 361.40625`
 * and the description 401.40625, which at the suite's `deviceScaleFactor: 2`
 * are device rows 722.8125 and 802.8125. Layout was reproducible; how a
 * renderer rounds a 14px/400 glyph run onto a device row eight tenths away is
 * not, and `pipelines-list-empty` flipped between two captures that differ
 * ONLY over that text.
 *
 * jsdom runs no layout, so these assert the DECLARATION rather than the paint:
 * a whole-pixel box in both axes, stated as HTML attributes (which reserve it
 * before the WebP decodes) and matched to the source within half a pixel (a
 * re-encode that moved a source would otherwise letterbox silently).
 */
describe('EntityEmptyState — device grid', () => {
  it.each(EMPTY_STATE_ARTS)('declares an integer painted size for both %s variants', (art) => {
    const images = renderArt(art);
    expect(images).toHaveLength(2);
    for (const image of images) {
      const width = Number(image.getAttribute('width'));
      const height = Number(image.getAttribute('height'));
      expect(Number.isInteger(width)).toBe(true);
      expect(Number.isInteger(height)).toBe(true);
      // A whole CSS pixel is a whole device row at any integer scale factor.
      expect(width).toBe(240);
      expect(height).toBeGreaterThan(0);
    }
  });

  it.each(EMPTY_STATE_ARTS)('keeps the declared %s height within half a pixel of its source ratio', (art) => {
    for (const image of renderArt(art)) {
      const file = basename(new URL(image.src, 'http://localhost').pathname);
      const source = readWebpSize(resolve('src/assets/empty-states', file));
      const natural = (Number(image.getAttribute('width')) * source.height) / source.width;
      expect(Math.abs(Number(image.getAttribute('height')) - natural)).toBeLessThanOrEqual(0.5);
    }
  });
});

describe('EntityCard — corner actions guard', () => {
  it('omits the corner actions overlay when renderCardActions returns null or false', () => {
    const { container, rerender } = renderWithTheme(
      <EntityCardList
        items={[{ id: 'p-1', name: 'Long Pipeline Name That Should Not Reserve Dead Padding' }]}
        isLoading={false}
        isError={false}
        errorMessage=""
        emptyState={null}
        renderCardActions={() => null}
      />,
    );
    expect(container.querySelector('[data-entity-card-corner-actions]')).toBeNull();

    rerender(
      <EntityCardList
        items={[{ id: 'p-1', name: 'Long Pipeline Name That Should Not Reserve Dead Padding' }]}
        isLoading={false}
        isError={false}
        errorMessage=""
        emptyState={null}
        renderCardActions={() => false}
      />,
    );
    expect(container.querySelector('[data-entity-card-corner-actions]')).toBeNull();

    rerender(
      <EntityCardList
        items={[{ id: 'p-1', name: 'Long Pipeline Name With Action' }]}
        isLoading={false}
        isError={false}
        errorMessage=""
        emptyState={null}
        renderCardActions={() => <button type="button">Pin</button>}
      />,
    );
    const cornerActions = container.querySelector('[data-entity-card-corner-actions]');
    const cardName = container.querySelector('[data-testid="entity-card-name"]');
    expect(cornerActions).not.toBeNull();
    expect(cornerActions?.parentElement).toBe(cardName?.parentElement);
  });
});
