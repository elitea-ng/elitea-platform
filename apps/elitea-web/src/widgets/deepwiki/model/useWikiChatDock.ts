/**
 * The docked chat's state in the workspace (issue 3990): what the next
 * question is about, the question an entry point starts it with, and the
 * width the reader keeps clear beside it.
 *
 * Every entry point goes through `ask`: the header's Ask (the whole wiki),
 * "Ask about this page" (the page), a heading's Ask (its section), and the
 * search hand-off. Each sets the scope and opens the panel; a question, when
 * there is one, is put in the composer for the reader to send or edit.
 */
import { useCallback, useState } from 'react';

import type { WikiAskRequest } from './askContext';
import { WHOLE_WIKI, type WikiChatScope } from './chatScope';

/** The docked panel's opening width in px (`WikiChatDrawer`'s bounds). */
const INITIAL_DOCK_WIDTH = 480;

/**
 * `activePageKey` is the page the reader has open. A page or section scope
 * belongs to the page it was asked from: once the reader opens another page
 * or another version, the chip would still say "This page" about a page no
 * longer on screen, so the scope falls back to the whole wiki.
 */
export function useWikiChatDock(openChat: () => void, activePageKey: string | null) {
  const [scope, setScope] = useState<WikiChatScope>(WHOLE_WIKI);
  if (scope.kind !== 'wiki' && scope.pageKey !== activePageKey) setScope(WHOLE_WIKI);
  const [prefill, setPrefill] = useState<{ readonly text: string; readonly nonce: number } | undefined>(undefined);
  const [width, setWidth] = useState(INITIAL_DOCK_WIDTH);

  const ask = useCallback(
    (request: WikiAskRequest) => {
      setScope(request.scope);
      const { question } = request;
      if (question !== undefined) setPrefill((current) => ({ text: question, nonce: (current?.nonce ?? 0) + 1 }));
      openChat();
    },
    [openChat],
  );
  const clearScope = useCallback(() => {
    setScope(WHOLE_WIKI);
  }, []);

  return { scope, clearScope, prefill, ask, width, onWidth: setWidth };
}
