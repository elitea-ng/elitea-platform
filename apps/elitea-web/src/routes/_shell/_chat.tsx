/**
 * The chat page's layout. `/chat`, `/chat/$conversationId` and
 * `/$projectId/chat/$conversationId` (issue 4458) are its children and render
 * nothing themselves: the page reads the params. One layout for the three
 * keeps the page, its composer and a running answer mounted while the address
 * changes from one form to another.
 *
 * It declares the page's query parameters; the children inherit them.
 * `playback` has a meaning only with a conversation in the address.
 *
 * Renders `processes/chat`'s `ChatWithEditors`: `<ChatPage>` plus the
 * agent/pipeline/toolkit editors beside it. `src/routes/` may import a
 * `processes/` slice; `pages/` and `widgets/` may not.
 */
import { createFileRoute, Outlet } from '@tanstack/react-router';

import { ChatAddressGate } from '@/processes/chat/ui/ChatAddressGate';
import { ChatWithEditors } from '@/processes/chat/ui/ChatWithEditors';

import { RouteError, RoutePending } from '../-ui/RouteStatus';
import { pickParams } from '../-search/params';

export const Route = createFileRoute('/_shell/_chat')({
  validateSearch: pickParams('conversation', 'edited_participant_id', 'message_id', 'name', 'shared_chat', 'playback'),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: ChatWrapperShell,
});

function ChatWrapperShell() {
  return (
    <>
      <ChatAddressGate>
        <ChatWithEditors />
      </ChatAddressGate>
      <Outlet />
    </>
  );
}
