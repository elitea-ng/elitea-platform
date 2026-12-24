/**
 * The admin console's command palette (issue 4202): Mod+K, the header button
 * or `/` opens it over any page; one box finds a page, a tab, a setting, or a
 * user, project, model, toolkit type, role or token. The field and the list are
 * one combobox (`./useAdminPaletteCombobox`, issue 4615).
 *
 *   ┌ Search the console ───────────────────────────┐
 *   │ 🔍 audit                                       │
 *   │ Pages                                          │
 *   │   Audit                          Security      │
 *   │ Tabs                                           │
 *   │   Access history                 Audit         │
 *   │ ↑↓ to move · Enter to open · Esc to close      │
 *   └────────────────────────────────────────────────┘
 *
 * It lists only what the capability document opens, and queries a list only
 * for a caller whose document opens the page that owns it
 * (`./useAdminPaletteEntities`). Client only: no server search endpoint.
 */
import type { ReactNode } from 'react';
import { useEffect, useRef } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import { useForkRef } from '@mui/material/utils';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';

import { AdminPaletteResults } from './AdminPaletteResults';
import { useAdminPalette, type AdminPaletteArgs } from './useAdminPalette';
import { useAdminPaletteCombobox } from './useAdminPaletteCombobox';

/** ⌘ on Apple keyboards, Ctrl elsewhere. */
export function paletteModLabel(): string {
  const platform = typeof navigator === 'undefined' ? '' : navigator.userAgent;
  return /Mac|iPhone|iPad/.test(platform) ? '⌘' : 'Ctrl+';
}

function Hints(): ReactNode {
  return (
    <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="admin-palette-hints">
      {t('pages.admin.palette.hints', '↑↓ to move · Enter to open · {{mod}}Enter in a new tab · Esc to close', { mod: paletteModLabel() })}
    </Typography>
  );
}

function Status({ query, rowCount, pending }: { readonly query: string; readonly rowCount: number; readonly pending: boolean }): ReactNode {
  let text = '';
  if (pending) text = t('pages.admin.palette.searching', 'Searching…');
  // The count is announced as the list settles.
  else if (rowCount > 0) text = t('pages.admin.palette.count', '{{count}} results', { count: rowCount });
  else if (query === '' && rowCount === 0) text = t('pages.admin.palette.hint', 'Type to search pages, settings, users, projects and models.');
  else if (query !== '' && rowCount === 0) text = t('pages.admin.palette.empty', 'No results for “{{query}}”.', { query });
  // The live region is always mounted: one that appears with its text is not announced.
  return (
    <Typography component="output" variant="bodySmall" sx={{ color: 'role.textMuted', paddingX: 1 }} data-testid="admin-palette-status">
      {text}
    </Typography>
  );
}

/** The pages the query also matches, which the caller's roles do not open. */
function ClosedMatches({ count }: { readonly count: number }): ReactNode {
  if (count === 0) return null;
  return (
    <Typography variant="bodySmall" sx={{ color: 'role.textMuted', paddingX: 1 }} data-testid="admin-palette-closed">
      {t('pages.admin.palette.needRole', '{{count}} more pages need another role', { count })}
    </Typography>
  );
}

export function AdminPalette(props: AdminPaletteArgs): ReactNode {
  const { open, onClose } = props;
  const model = useAdminPalette(props);
  const combobox = useAdminPaletteCombobox({
    open,
    onClose,
    query: model.query,
    rows: model.rows,
    sections: model.sections,
    choose: model.choose,
  });
  // The field's own focus, and the combobox's hold on it.
  const { ref: comboboxRef, value: _value, onChange: _onChange, ...comboboxInput } = combobox.getInputProps();
  const ownRef = useRef<HTMLInputElement>(null);
  const inputRef = useForkRef(ownRef, comboboxRef);
  useEffect(() => {
    // After the dialog's own focus trap settles on it.
    if (open) queueMicrotask(() => ownRef.current?.focus());
  }, [open]);
  const title = t('pages.admin.palette.title', 'Search the console');
  const hasRows = model.rowCount > 0;
  return (
    <BaseModal
      open={open}
      onClose={onClose}
      title={title}
      data-testid="admin-palette"
      actions={{ node: <Hints /> }}
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1, minWidth: { sm: '32rem' } }} {...combobox.getRootProps()}>
          <SimpleSearchBar
            value={model.query}
            onChange={model.setQuery}
            debounceMs={0}
            inputRef={inputRef}
            placeholder={t('pages.admin.palette.placeholder', 'Search pages, settings, users, projects…')}
            aria-label={title}
            inputProps={comboboxInput}
            data-testid="admin-palette-input"
          />
          {hasRows ? (
            <AdminPaletteResults combobox={combobox} sections={model.sections} label={t('pages.admin.palette.results', 'Results')} />
          ) : null}
          <ClosedMatches count={model.closedMatches} />
          <Status query={model.query.trim()} rowCount={model.rowCount} pending={model.pending} />
        </Box>
      }
    />
  );
}
