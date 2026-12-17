/**
 * The wiki chat's two routes, joined (issue 3990): the docked panel's expand
 * button opens `/deepwiki/$toolkitId/ask`, carrying the conversation when it
 * has an id, and the full-height page's "Dock beside the wiki" opens the
 * reader with `?tab=ask`, which opens the docked panel there. Both layouts
 * read the same conversation key, so the session follows either way.
 *
 * Every move PUSHES a history entry, so Back returns to the other layout.
 * The full-height page's conversation follows the chat by REPLACING the
 * entry (`replace`), so a reload resumes it and Back skips the bookkeeping.
 */
import { useCallback } from 'react';

import { useNavigate, useSearch } from '@tanstack/react-router';

export function useExpandWikiChat(): (toolkitId: string, conversationId: string | undefined) => void {
  const navigate = useNavigate();
  return useCallback(
    (toolkitId: string, conversationId: string | undefined) => {
      void navigate({
        to: '/deepwiki/$toolkitId/ask',
        params: { toolkitId },
        search: { conversation: conversationId ?? '' },
      });
    },
    [navigate],
  );
}

/** Whether the reader was opened with the chat docked (`?tab=ask`). */
export function useChatOpenOnLoad(): boolean {
  const search = useSearch({ strict: false }) as { readonly tab?: unknown };
  return search.tab === 'ask';
}

export function useWikiChatPageRoute(toolkitId: string) {
  const navigate = useNavigate();
  const search = useSearch({ strict: false }) as { readonly conversation?: unknown };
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
    void navigate({ to: '/deepwiki/$toolkitId', params: { toolkitId }, search: { tab: 'ask' } });
  }, [navigate, toolkitId]);
  return { conversationId, onConversationChange, onDock };
}
