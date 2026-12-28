/**
 * ROUTE-013 `/skills` -> index redirect to the first Skills tab
 * (`SkillsTabs = ['all']`, `common/constants.js:484`). Access is governed by
 * backend RBAC rather than a public-project route guard.
 */
import { createFileRoute, redirect } from '@tanstack/react-router';

export const Route = createFileRoute('/_shell/skills/')({
  beforeLoad: () => {
    // oxlint-disable-next-line typescript/only-throw-error -- TanStack Router's beforeLoad redirect contract: throw the Response redirect() returns, not an Error (verified against the installed @tanstack/router-core's own redirect() implementation).
    throw redirect({ to: '/skills/$tab', params: { tab: 'all' } });
  },
});
