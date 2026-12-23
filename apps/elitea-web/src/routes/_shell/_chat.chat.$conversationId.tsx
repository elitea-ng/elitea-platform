/**
 * `/chat/$conversationId`: a conversation of the selected project, by its
 * GUID or its number. The older form of a chat's address: once the
 * conversation is loaded, `ChatAddressGate` replaces it with
 * `/$projectId/chat/$conversationId`.
 *
 * An id that is neither a whole number nor a whole GUID does not match this
 * route, so the address is "not found" and never another chat.
 */
import { createFileRoute } from '@tanstack/react-router';

import { isAddressId } from '@/shared/lib/chatAddress';

import { requireChatPermission } from '../-guards/requirePermission';
import { RouteError, RoutePending } from '../-ui/RouteStatus';

export const Route = createFileRoute('/_shell/_chat/chat/$conversationId')({
  params: { parse: (raw) => (isAddressId(raw.conversationId) ? raw : false) },
  beforeLoad: requireChatPermission,
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: () => null,
});
