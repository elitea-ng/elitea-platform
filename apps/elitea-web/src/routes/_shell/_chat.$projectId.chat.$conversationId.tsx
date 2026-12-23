/**
 * `/$projectId/chat/$conversationId`: the address of a chat (issue 4458). It
 * is the `/$projectId/…` form every shared link of the app has. The splat
 * route (`$projectId.$.tsx`) strips the project and reloads the page; here it
 * stays in the address and `ChatAddressGate` selects it in place.
 *
 * Both ids are a whole number or a whole GUID. Anything else falls through to
 * the splat route, which answers "not found".
 *
 * The permission list belongs to the selected project, so the guard does not
 * judge an address of another project with it. `App` runs the guards again
 * once that project is selected and its permissions are read.
 */
import { createFileRoute } from '@tanstack/react-router';

import { isAddressId } from '@/shared/lib/chatAddress';

import { requireChatPermission } from '../-guards/requirePermission';
import { RouteError, RoutePending } from '../-ui/RouteStatus';

export const Route = createFileRoute('/_shell/_chat/$projectId/chat/$conversationId')({
  params: { parse: (raw) => (isAddressId(raw.projectId) && isAddressId(raw.conversationId) ? raw : false) },
  beforeLoad: ({ context, params }) => {
    const user = context.auth.getUser();
    const current = context.auth.getSelectedProjectId() ?? user?.personal_project_id;
    if (current === params.projectId) requireChatPermission({ context });
  },
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: () => null,
});
