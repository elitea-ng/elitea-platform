/**
 * The workspace's view in the URL (#3971, #3972): read the route's validated
 * keys, and write a change back.
 *
 * Called by the two Inventory routes and handed down as props, so the page
 * and the workspace work without a router too (their tests render none). A
 * change PUSHES a history entry, so Back walks back through the filters; a
 * selection REPLACES it, so Back does not walk through every row clicked.
 */
import { useCallback, useMemo } from 'react';

import { useNavigate, useSearch } from '@tanstack/react-router';

import type { InventoryWorkspaceProps } from '@/widgets/inventory';

type Search = InventoryWorkspaceProps['search'];
type SearchChange = InventoryWorkspaceProps['onSearchChange'];

const KEYS = ['tab', 'q', 'type', 'layer', 'source', 'sort', 'page', 'size', 'entity', 'seed', 'depth', 'limit'] as const;

/** The URL after `patch`: a key patched to '' is removed, so a default stays out of the link. */
export function applySearchPatch(
  previous: Readonly<Record<string, unknown>>,
  patch: Readonly<Record<string, string | undefined>>,
): Record<string, unknown> {
  const next: Record<string, unknown> = { ...previous };
  for (const [key, value] of Object.entries(patch)) {
    if (value === undefined) continue;
    if (value === '') Reflect.deleteProperty(next, key);
    else next[key] = value;
  }
  return next;
}

export function useInventoryRouteView(): { readonly search: Search; readonly onSearchChange: SearchChange } {
  const raw = useSearch({ strict: false }) as Readonly<Record<string, unknown>>;
  const navigate = useNavigate();
  const signature = KEYS.map((key) => (typeof raw[key] === 'string' ? raw[key] : '')).join('\u0000');
  const search = useMemo<Search>(() => {
    const view: Record<string, string> = {};
    for (const [index, value] of signature.split('\u0000').entries()) {
      const key = KEYS[index];
      if (key !== undefined && value !== '') view[key] = value;
    }
    return view;
  }, [signature]);
  const onSearchChange = useCallback<SearchChange>(
    (patch, options) => {
      void navigate({
        to: '.',
        search: (previous: Record<string, unknown>) => applySearchPatch(previous, patch),
        replace: options.replace,
      });
    },
    [navigate],
  );
  return { search, onSearchChange };
}
