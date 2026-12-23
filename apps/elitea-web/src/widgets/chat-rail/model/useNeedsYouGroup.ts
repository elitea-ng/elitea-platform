import { useState } from 'react';

import type { Conversation } from '@/entities/conversation';
import { useNeedsYouCount, useNeedsYouRows } from '@/shared/lib/conversationActivity';

interface NeedsYouGroupInput {
  /** The group's (or folder's) rows the list holds, and the listing's `needs_you` for the whole group (client contract 1.12). */
  readonly rows: readonly Conversation[];
  readonly serverNeedsYou: number | undefined;
  /** The rows the group shows (Local work threads left out). */
  readonly shown: readonly Conversation[];
  readonly open: boolean;
  /** Opens the group or folder when it is closed. */
  readonly onOpen: () => void;
  /** Opens one chat. */
  readonly onOpenChat: (conversation: Conversation) => void;
  /** Loads the next page of the group, when the listing has more. */
  readonly onMore: (() => void) | undefined;
}

export interface NeedsYouGroup {
  readonly needsYou: number;
  /** The group shows only the chats that need the person. */
  readonly filtered: boolean;
  readonly matches: readonly Conversation[];
  /** The "N needs you" control: one match opens it, several filter the group, again ends the filter. */
  readonly press: () => void;
  readonly showAll: () => void;
}

/**
 * What "N needs you" does in a date group, Pinned and a folder alike (issues 3915, 3965). When the one chat that needs the person is
 * among the rows, it opens it. Otherwise it shows only the shown rows that need the person, until pressed again or "Show all chats";
 * with none of them paged in yet it opens the group and loads the next page. It filters the rows the list already holds.
 */
export function useNeedsYouGroup({ rows, serverNeedsYou, shown, open, onOpen, onOpenChat, onMore }: NeedsYouGroupInput): NeedsYouGroup {
  const [onlyNeedsYou, setOnlyNeedsYou] = useState(false);
  const needsYou = useNeedsYouCount(rows, serverNeedsYou);
  const matches = useNeedsYouRows(shown);
  // The last match answered: the filter ends, so a later one does not bring it back.
  if (onlyNeedsYou && matches.length === 0) setOnlyNeedsYou(false);
  const filtered = onlyNeedsYou && matches.length > 0;
  const press = (): void => {
    const [only] = matches;
    if (filtered) setOnlyNeedsYou(false);
    else if (needsYou === 1 && only !== undefined) onOpenChat(only);
    else {
      if (!open) onOpen();
      if (only === undefined) onMore?.();
      else setOnlyNeedsYou(true);
    }
  };
  return { needsYou, filtered, matches, press, showAll: () => setOnlyNeedsYou(false) };
}
