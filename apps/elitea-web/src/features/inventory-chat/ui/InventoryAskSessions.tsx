/**
 * The Ask panel's session menu: the shared `ChatSessionsMenu` with the
 * Inventory labels and test ids (issue 3973). Renders nothing until the
 * toolkit has a saved conversation.
 */
import { t } from '@/shared/i18n';
import { ChatSessionsMenu } from '@/shared/ui/ChatSessionsMenu';

import type { AskConversationSummary } from '../api/askHistoryApi';
import type { AskSessionsController } from '../model/useAskSessions';

export function InventoryAskSessions({
  sessions,
}: {
  readonly sessions: AskSessionsController;
}): React.JSX.Element | null {
  return (
    <ChatSessionsMenu<AskConversationSummary>
      conversations={sessions.conversations}
      currentConversationId={sessions.currentId}
      onResume={sessions.resume}
      onDelete={sessions.remove}
      disabled={sessions.busy}
      testIdPrefix="inventory-ask"
      labels={{
        open: t('inventory.ask.sessions', 'Earlier conversations'),
        remove: t('inventory.ask.deleteSession', 'Delete this conversation'),
        removeTitle: t('inventory.ask.deleteSessionTitle', 'Delete conversation'),
      }}
    />
  );
}
