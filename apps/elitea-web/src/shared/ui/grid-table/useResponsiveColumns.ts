import { useMemo } from 'react';

import type { GridTableColumn } from './model';

/** The checkbox column's track, as in the legacy `GridTable`. */
const CHECKBOX_TRACK = '3rem';

/** Room one character of a header takes, in rem, and the padding and sort arrow around it. */
const HEADER_CHAR_REM = 0.6;
const HEADER_PADDING_REM = 2.25;
const HEADER_SORT_REM = 1.5;

/**
 * A column is at least as wide as the longest word of its header, so a header
 * never breaks inside a word. Only tracks in rem or `fr` can take the floor.
 */
export function trackWithHeaderFloor(track: string, label: string, sortable: boolean): string {
  const longest = label.split(/\s+/u).reduce((most, word) => Math.max(most, word.length), 0);
  if (longest === 0) return track;
  const floor = `${(longest * HEADER_CHAR_REM + HEADER_PADDING_REM + (sortable ? HEADER_SORT_REM : 0)).toFixed(2)}rem`;
  const fixed = /^(\d+(?:\.\d+)?)rem$/u.exec(track);
  if (fixed !== null) return `max(${track}, ${floor})`;
  const flexible = /^(?:(\d+(?:\.\d+)?)fr|auto)$/u.exec(track);
  if (flexible !== null) return `minmax(${floor}, ${track === 'auto' ? '1fr' : track})`;
  const ranged = /^minmax\((\d+(?:\.\d+)?rem), (.+)\)$/u.exec(track);
  if (ranged !== null) return `minmax(max(${ranged[1]}, ${floor}), ${ranged[2]})`;
  return track;
}

/**
 * The columns that fit the container and the grid template the header and the
 * rows share. Pure, for a caller outside React and for the test.
 */
export function responsiveColumns<Row>(
  columns: readonly GridTableColumn<Row>[],
  containerWidth: number,
  showCheckbox: boolean,
): { visibleColumns: GridTableColumn<Row>[]; detailColumns: GridTableColumn<Row>[]; gridTemplateColumns: string } {
  const kept = columns.filter((column) => column.dropBelow === undefined || containerWidth >= column.dropBelow);
  const visibleColumns = kept.filter((column) => column.hideBelow === undefined || containerWidth >= column.hideBelow);
  const detailColumns = kept.filter((column) => !visibleColumns.includes(column));
  const tracks = visibleColumns.map((column) =>
    trackWithHeaderFloor(column.width ?? '1fr', column.label, column.sortable === true),
  );
  return {
    visibleColumns,
    detailColumns,
    gridTemplateColumns: (showCheckbox ? [CHECKBOX_TRACK, ...tracks] : tracks).join(' '),
  };
}

export interface UseResponsiveColumnsOptions<Row> {
  readonly columns: readonly GridTableColumn<Row>[];
  /** The width the table has, in px; without it every column shows. */
  readonly containerWidth?: number;
  readonly showCheckbox?: boolean;
}

/**
 * Ported from
 * `apps/elitea-ui/src/[fsd]/entities/grid-table/lib/hooks/useResponsiveColumns.hooks.js`.
 * The legacy hook gave the `actions` field its own width option; here every
 * column, actions included, states its `width`.
 */
export function useResponsiveColumns<Row>({
  columns,
  containerWidth = Number.POSITIVE_INFINITY,
  showCheckbox = false,
}: UseResponsiveColumnsOptions<Row>) {
  return useMemo(
    () => responsiveColumns(columns, containerWidth, showCheckbox),
    [columns, containerWidth, showCheckbox],
  );
}
