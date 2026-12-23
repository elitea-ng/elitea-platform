/**
 * `/chat`: a new chat (requires `models.chat.folders.get`, else `/onboarding`).
 *
 * An older link names its conversation in the query
 * (`/chat?conversation=<id>&message_id=<id>`): it is sent to the
 * conversation's own address before the page renders, with the rest of the
 * query and the hash. The router replaces the history entry on a redirect.
 */
import { createFileRoute, redirect } from '@tanstack/react-router';

import { requireChatPermission } from '../-guards/requirePermission';
import { RouteError, RoutePending } from '../-ui/RouteStatus';

export const Route = createFileRoute('/_shell/_chat/chat/')({
  beforeLoad: ({ context, search, location }) => {
    if (search.conversation) {
      redirect({
        to: '/chat/$conversationId',
        params: { conversationId: search.conversation },
        search: { ...search, conversation: undefined },
        hash: location.hash,
        replace: true,
        throw: true,
      });
    }
    requireChatPermission({ context });
  },
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: () => null,
});
