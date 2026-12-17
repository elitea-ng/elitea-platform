/**
 * The wiki chat's two routes, joined (issue 3990): the docked panel's expand
 * button opens `/deepwiki/$toolkitId/ask`, carrying the conversation when it
 * has an id, and the full-height page's "Dock beside the wiki" opens the
 * reader with `?tab=ask`, which opens the docked panel there. Both layouts
 * read the same conversation key, so the session follows either way.
 *
 * Every move PUSHES a history entry, so Back returns to the other layout,
 * and carries the reader's `?page=`, so docking back lands on the page the
 * reader left. `?tab=ask` is read once on arrival and then dropped from the
 * address (replaced, not pushed), so closing the chat and reloading does not
 * open it again.
 * The full-height page's conversation follows the chat by REPLACING the
 * entry (`replace`), so a reload resumes it and Back skips the bookkeeping.
 */
import { useCallback, useEffect, useState } from 'react';

import { useNavigate, useSearch } from '@tanstack/react-router';

/** The reader's `?page=` where the route has one, '' otherwise. */
function pageOf(search: { readonly page?: unknown }): string {
  return typeof search.page === 'string' ? search.page : '';
}

export function useExpandWikiChat(): (toolkitId: string, conversationId: string | undefined) => void {
  const navigate = useNavigate();
  const page = pageOf(useSearch({ strict: false }));
  return useCallback(
    (toolkitId: string, conversationId: string | undefined) => {
      void navigate({
        to: '/deepwiki/$toolkitId/ask',
        params: { toolkitId },
        search: { conversation: conversationId ?? '', page },
      });
    },
    [navigate, page],
  );
}

/** Whether the reader was opened with the chat docked (`?tab=ask`). */
export function useChatOpenOnLoad(): boolean {
  const navigate = useNavigate();
  const asked = useSearch({ strict: false }).tab === 'ask';
  const [onLoad] = useState(asked);
  useEffect(() => {
    if (!asked) return;
    void navigate({
      to: '.',
      search: (previous: Record<string, unknown>) => ({ ...previous, tab: '' }),
      replace: true,
    });
  }, [asked, navigate]);
  return onLoad;
}

export function useWikiChatPageRoute(toolkitId: string) {
  const navigate = useNavigate();
  const search = useSearch({ strict: false }) as { readonly conversation?: unknown; readonly page?: unknown };
  const page = pageOf(search);
  const conversationId = typeof search.conversation === 'string' && search.conversation !== '' ? search.conversation : undefined;
  const onConversationChange = useCallback(
    (id: string | undefined, options: { readonly replace: boolean }) => {
      void navigate({
        to: '.',
        search: (previous: Record<string, unknown>) => ({ ...previous, conversation: id ?? '' }),
        replace: options.replace,
      });
    },
    [navigate],
  );
  const onDock = useCallback(() => {
    void navigate({ to: '/deepwiki/$toolkitId', params: { toolkitId }, search: { tab: 'ask', page } });
  }, [navigate, toolkitId, page]);
  return { conversationId, onConversationChange, onDock };
}
