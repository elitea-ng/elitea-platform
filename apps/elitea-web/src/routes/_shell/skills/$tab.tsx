/**
 * ROUTE-015 `/skills/:tab` -> `Skills`, wrapped in `SkillsPublicProjectGuard` (PERM-058).
 * The guard wraps the outlet, so it also covers `$tab/$skillId` (and its
 * `:version` child): a deep link straight to `/skills/all/some-id` still hits it.
 * Query params PARAM-088/090/092 (`newSkillId`, `return_url`,
 * `source_application_id`) — inherited by `$tab/$skillId` (PARAM-089/091/093
 * declare the identical set, no additions, so the child needs no extra
 * `validateSearch` of its own).
 * A numeric tab is an old skill link (`/skills/58`, #3695) and redirects to
 * that skill's editor, `/skills/all/58`.
 */
import { createFileRoute } from '@tanstack/react-router';

import { Skills } from '@/pages/skills/Skills';

import { skillsLegacyIdRedirect } from '../../-guards/skillsGuard';
import { ExclusiveOutlet } from '../../-ui/ExclusiveOutlet';
import { SkillsPublicProjectGuard } from '../../-ui/PublicProjectGuards';
import { RouteError, RoutePending } from '../../-ui/RouteStatus';
import { pickParams } from '../../-search/params';

export const Route = createFileRoute('/_shell/skills/$tab')({
  validateSearch: pickParams('newSkillId', 'return_url', 'source_application_id', 'view'),
  beforeLoad: (ctx) => {
    skillsLegacyIdRedirect(ctx.params.tab);
  },
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: SkillsRoute,
});

function SkillsRoute() {
  return (
    <SkillsPublicProjectGuard>
      <ExclusiveOutlet>
        <Skills />
      </ExclusiveOutlet>
    </SkillsPublicProjectGuard>
  );
}
