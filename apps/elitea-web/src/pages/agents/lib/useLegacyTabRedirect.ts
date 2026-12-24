import { useEffect } from 'react';

import { useNavigate } from '@tanstack/react-router';

/** The two modes of the page: the project's agents, and its saved teams (ADR-0050 decision 8). */
export const AGENTS_MODE = 'all';
export const TEAMS_MODE = 'teams';

/** Old status tabs (`/agents/drafts`) land on the list with their status filter on. */
const LEGACY_STATUS_TABS: Readonly<Record<string, string>> = { drafts: 'draft', published: 'published' };

/** An old status tab or an unknown one lands on the list; a status tab keeps its filter. */
export function useLegacyTabRedirect(tab: string | undefined): void {
  const navigate = useNavigate();
  useEffect(() => {
    if (tab === undefined || tab === AGENTS_MODE || tab === TEAMS_MODE) return;
    const legacy = LEGACY_STATUS_TABS[tab];
    void navigate({
      to: '/agents/$tab',
      params: { tab: AGENTS_MODE },
      replace: true,
      search: (prev: Record<string, unknown>) => ({ ...prev, ...(legacy === undefined ? {} : { statuses: [legacy] }) }),
    });
  }, [tab, navigate]);
}
