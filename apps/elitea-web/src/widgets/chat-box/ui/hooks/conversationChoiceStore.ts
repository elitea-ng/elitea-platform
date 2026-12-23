/**
 * Where a composer choice of one conversation is kept (issue 4089): in this
 * browser's storage, so it holds across a reload, with a copy in memory that
 * still serves the visit when storage is blocked or full.
 *
 * A conversation's key is its uuid, unique across projects, and the sign-out
 * sweep removes every `el.` key, so the next person starts with the defaults. A key that is not a loaded conversation yet
 * (`pending:<id>`, `useScreenConversationKey`) stays in memory.
 */
import { createStorage, onNamespaceCleared } from '@/shared/lib/storage';

/** The conversations with the newest choices are kept. */
const MAX_KEPT_CHOICES = 200;

export interface ConversationChoiceStore<T> {
  readonly get: (key: string) => T | undefined;
  readonly has: (key: string) => boolean;
  readonly set: (key: string, choice: T) => void;
}

export interface ConversationChoiceStoreParams<T> {
  readonly storageKey: string;
  /** Checks one stored value; null when it is not a valid choice. */
  readonly parse: (raw: unknown) => T | null;
  /** What of the choice may outlive the page; all of it when absent. */
  readonly toStored?: ((choice: T) => T) | undefined;
}

type Entry<T> = readonly [key: string, choice: T];

export function createConversationChoiceStore<T>({ storageKey, parse, toStored = (choice) => choice }: ConversationChoiceStoreParams<T>): ConversationChoiceStore<T> {
  const memory = new Map<string, T>();
  onNamespaceCleared(() => memory.clear());

  const parseEntries = (raw: unknown): Entry<T>[] => {
    if (!Array.isArray(raw)) return [];
    return raw.flatMap((entry: unknown): Entry<T>[] => {
      if (!Array.isArray(entry) || typeof entry[0] !== 'string') return [];
      const choice = parse(entry[1]);
      return choice === null ? [] : [[entry[0], choice]];
    });
  };
  const readStored = (): Entry<T>[] => {
    try {
      return createStorage('local').getJSON(storageKey, parseEntries) ?? [];
    } catch {
      return []; // Storage is blocked: the choices last for this visit.
    }
  };
  const get = (key: string): T | undefined => memory.get(key) ?? readStored().find(([stored]) => stored === key)?.[1];

  return {
    get,
    has: (key) => get(key) !== undefined,
    set: (key, choice) => {
      memory.set(key, choice);
      if (key.startsWith('pending:')) return;
      // Read again first: another tab may have kept a choice since. The newest goes last, so the oldest drop out.
      const others = readStored().filter(([stored]) => stored !== key);
      try {
        createStorage('local').setJSON(storageKey, [...others, [key, toStored(choice)]].slice(-MAX_KEPT_CHOICES));
      } catch {
        // Storage is blocked or full: the choice lasts for this visit.
      }
    },
  };
}
