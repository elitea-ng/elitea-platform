/**
 * A composer choice that belongs to one conversation (issue 4089): kept per
 * conversation in this browser (`conversationChoiceStore`), with the default
 * in every other one.
 *
 * A new chat has no key. Its first send creates the conversation, and the
 * choice made before that send goes with it. Opening another conversation
 * from a new chat is a switch, so the choice stays behind. So is a return to
 * the conversation this chat created before: it has its own choice by then.
 */
import { useCallback, useState } from 'react';

import type { ConversationChoiceStore } from './conversationChoiceStore';

export interface ConversationKey {
  /** The conversation on screen (`useScreenConversationKey`); undefined in a new chat. */
  readonly key: string | undefined;
  /** The conversation that this chat itself created, if it did. */
  readonly createdKey?: string | undefined;
}

export function useConversationChoice<T>(kept: ConversationChoiceStore<T>, { key, createdKey }: ConversationKey, initial: () => T): readonly [T, (next: T) => void] {
  const read = (): T => (key === undefined ? undefined : kept.get(key)) ?? initial();
  const [choice, setChoiceState] = useState<T>(read);
  const [shownKey, setShownKey] = useState(key);
  // Whether the person made the choice on screen: only such a choice is worth one of the kept places.
  const [isMade, setIsMade] = useState(false);
  if (key !== shownKey) {
    setShownKey(key);
    setIsMade(false);
    if (shownKey === undefined && key !== undefined && key === createdKey && !kept.has(key)) {
      if (isMade) kept.set(key, choice);
    } else setChoiceState(read());
  }
  const setChoice = useCallback(
    (next: T) => {
      setChoiceState(next);
      setIsMade(true);
      if (key !== undefined) kept.set(key, next);
    },
    [kept, key],
  );
  return [choice, setChoice];
}
