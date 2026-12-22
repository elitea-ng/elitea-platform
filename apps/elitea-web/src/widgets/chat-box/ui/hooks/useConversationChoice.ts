/**
 * A composer choice that belongs to one conversation (issue 4089): kept per
 * conversation for this page load, with the default in every other one.
 *
 * A new chat has no key. Its first send creates the conversation, and the
 * choice made before that send goes with it. Opening another conversation
 * from a new chat is a switch, so the choice stays behind. So is a return to
 * the conversation this chat created before: it has its own choice by then.
 */
import { useCallback, useState } from 'react';

export interface ConversationKey {
  /** The conversation on screen (`useScreenConversationKey`); undefined in a new chat. */
  readonly key: string | undefined;
  /** The conversation that this chat itself created, if it did. */
  readonly createdKey?: string | undefined;
}

export function useConversationChoice<T>(kept: Map<string, T>, { key, createdKey }: ConversationKey, initial: () => T): readonly [T, (next: T) => void] {
  const read = (): T => (key === undefined ? undefined : kept.get(key)) ?? initial();
  const [choice, setChoiceState] = useState<T>(read);
  const [shownKey, setShownKey] = useState(key);
  if (key !== shownKey) {
    setShownKey(key);
    if (shownKey === undefined && key !== undefined && key === createdKey && !kept.has(key)) kept.set(key, choice);
    else setChoiceState(read());
  }
  const setChoice = useCallback(
    (next: T) => {
      setChoiceState(next);
      if (key !== undefined) kept.set(key, next);
    },
    [kept, key],
  );
  return [choice, setChoice];
}
