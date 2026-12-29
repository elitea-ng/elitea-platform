/**
 * `/settings/notifications` — the old address of the notification centre,
 * now `/notifications`. It stays for good: the server stores this address in
 * the links of security signal pushes and rows, and people bookmarked it.
 * The redirect keeps the query (`?notification=<id>` opens the pushed row).
 */
import { createFileRoute, redirect } from '@tanstack/react-router';

import { pickParams } from '@/routes/-search/params';

export const Route = createFileRoute('/_shell/settings/notifications')({
  validateSearch: pickParams('notification'),
  beforeLoad: ({ search }) => {
    // oxlint-disable-next-line typescript/only-throw-error -- TanStack Router's beforeLoad redirect contract: throw the Response redirect() returns, not an Error.
    throw redirect({ to: '/notifications', search: { notification: search.notification }, replace: true });
  },
});
