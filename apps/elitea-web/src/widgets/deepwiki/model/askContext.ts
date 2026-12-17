/**
 * The reader's way into the chat (issue 3990): "Ask about this page" under
 * the table of contents and the "Ask" action on a heading both open the
 * docked chat with their scope and a question to start from.
 *
 * A CONTEXT, NOT A PROP CHAIN. The reader is five components deep under the
 * workspace (column, frame, anchored reader, page reader, layout), and none of
 * the ones between has a use for it. Outside a workspace (a reader rendered
 * alone, a test) there is no chat, and the entry points are not drawn.
 */
import { createContext, useContext } from 'react';

import type { WikiChatScope } from './chatScope';

export interface WikiAskRequest {
  readonly scope: WikiChatScope;
  /** The question to put in the composer. */
  readonly question?: string | undefined;
}

export interface WikiAskContextValue {
  readonly ask: (request: WikiAskRequest) => void;
  /** The docked chat is open beside the reader: it takes the rail's place. */
  readonly chatDocked: boolean;
}

export const WikiAskContext = createContext<WikiAskContextValue | null>(null);

export function useWikiAsk(): WikiAskContextValue | null {
  return useContext(WikiAskContext);
}
