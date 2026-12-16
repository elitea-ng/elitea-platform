/**
 * The wiki deep link in the URL (issue 3984): `?page=<page id>#<heading slug>`.
 *
 * Called by the two DeepWiki routes and handed down as props, so the page and
 * the workspace work without a router too (their tests render none). Opening
 * a page PUSHES a history entry, so Back walks back through the pages read.
 */
import { useCallback, useMemo } from 'react';

import { useNavigate, useRouterState, useSearch } from '@tanstack/react-router';

import { parseWikiLink, type WikiLink } from '@/features/wiki-browser';
import type { WikiLinkChange } from '@/widgets/deepwiki';

export function useWikiRouteLink(): { readonly link: WikiLink; readonly onLinkChange: WikiLinkChange } {
  const search = useSearch({ strict: false }) as { readonly page?: unknown };
  const hash = useRouterState({ select: (state) => state.location.hash });
  const navigate = useNavigate();
  const link = useMemo(() => parseWikiLink(search.page, hash), [search.page, hash]);
  const onLinkChange = useCallback<WikiLinkChange>(
    (next) => {
      void navigate({
        to: '.',
        search: (previous: Record<string, unknown>) => ({ ...previous, page: next.page ?? '' }),
        hash: next.slug ?? '',
      });
    },
    [navigate],
  );
  return { link, onLinkChange };
}
