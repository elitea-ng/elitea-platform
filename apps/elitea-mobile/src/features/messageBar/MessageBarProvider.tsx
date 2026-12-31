import { createContext, useContext, useMemo, useState, type ReactNode } from 'react';

import { ActionMenu } from '@/features/chat/ActionMenu';
import { newChatThen, openNewChat } from '@/features/messageBar/newChat';
import type { MessageBarActions } from '@/features/messageBar/MessageBarView';
import { canDictateOnDevice } from '@/features/speech/dictation';

const NONE: MessageBarActions = { onMessage: openNewChat, onPlus: () => {}, onDictate: null };

const Context = createContext<MessageBarActions>(NONE);

/** The bar's actions. Outside a provider (a screen under test) a tap opens New chat and nothing else. */
export function useMessageBarActions(): MessageBarActions {
  return useContext(Context);
}

/**
 * Owns what the message bar does, ABOVE the tab navigator. The iOS 26 accessory is drawn twice
 * (regular and inline), and each copy has its own state, so the open menu cannot live inside the
 * bar: it lives here, with the Attach sheet (the same two choices as New chat's attach button).
 */
export function MessageBarProvider({ children, preview = false }: { children: ReactNode; /** The `__DEV__` design gallery: a tap opens nothing, only the Attach sheet. */ preview?: boolean }) {
  const [menuOpen, setMenuOpen] = useState(false);
  const [dictation] = useState(canDictateOnDevice);
  const actions = useMemo<MessageBarActions>(
    () => ({
      onMessage: preview ? () => {} : openNewChat,
      onPlus: () => setMenuOpen(true),
      onDictate: preview ? () => {} : dictation ? () => newChatThen('dictate') : null,
    }),
    [dictation, preview],
  );
  const pick = (source: 'photos' | 'files') => {
    setMenuOpen(false);
    if (!preview) newChatThen(source);
  };
  return (
    <Context value={actions}>
      {children}
      <ActionMenu
        visible={menuOpen}
        title="Attach"
        onClose={() => setMenuOpen(false)}
        items={[
          { key: 'photos', label: 'Photo library', icon: 'photoLibrary', onPress: () => pick('photos') },
          { key: 'files', label: 'Files', icon: 'document', onPress: () => pick('files') },
        ]}
      />
    </Context>
  );
}
