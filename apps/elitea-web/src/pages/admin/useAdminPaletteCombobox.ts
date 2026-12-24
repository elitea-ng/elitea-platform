/**
 * The palette's search field and result list as one combobox (issue 4615),
 * from MUI's `useAutocomplete`, which brings the roles, the ARIA state and the
 * keys: the field is the combobox, the list is its listbox, the arrows move the
 * highlight (announced through the active descendant), Enter opens the
 * highlighted row, and Cmd or Ctrl with Enter or a click opens it in a new tab.
 *
 * The list is always shown while the palette is open, so `open` is the
 * palette's own. Typing is the palette's (`value` stays empty, the query is
 * given), and rows are filtered by the palette's own matching, not here.
 */
import { useId } from 'react';

import useAutocomplete from '@mui/material/useAutocomplete';

import { paletteRowTitle, type PaletteRow, type PaletteSection } from './adminPaletteRows';
import { paletteRowKey } from './useAdminPalette';

export interface PaletteComboboxArgs {
  readonly open: boolean;
  /** Called when Escape is pressed in the field. */
  readonly onClose: () => void;
  readonly query: string;
  readonly rows: readonly PaletteRow[];
  readonly sections: readonly PaletteSection[];
  readonly choose: (row: PaletteRow, newTab: boolean) => void;
}

/** Whether the key or click that chose a row carried Cmd or Ctrl. */
function wantsNewTab(event: object): boolean {
  const modified = event as { readonly metaKey?: boolean; readonly ctrlKey?: boolean };
  return modified.metaKey === true || modified.ctrlKey === true;
}

export function useAdminPaletteCombobox({ open, onClose, query, rows, sections, choose }: PaletteComboboxArgs) {
  const groupOf = new Map(sections.flatMap((section) => section.rows.map((row) => [paletteRowKey(row), section.id] as const)));
  return useAutocomplete<PaletteRow, false, false, false>({
    id: useId(),
    options: [...rows],
    open,
    value: null,
    inputValue: query,
    autoHighlight: true,
    filterOptions: (options) => options,
    getOptionLabel: paletteRowTitle,
    getOptionKey: paletteRowKey,
    isOptionEqualToValue: (a, b) => paletteRowKey(a) === paletteRowKey(b),
    groupBy: (row) => groupOf.get(paletteRowKey(row)) ?? '',
    // Escape would otherwise stop at the field and never reach the dialog.
    onClose: (_event, reason) => {
      if (reason === 'escape') onClose();
    },
    onChange: (event, row) => {
      if (row !== null) choose(row, wantsNewTab(event));
    },
  });
}

export type PaletteCombobox = ReturnType<typeof useAdminPaletteCombobox>;
