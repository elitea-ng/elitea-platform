/**
 * ROUTE-014 `/skills/create` -> `CreateSkill`.
 * Access is governed by backend RBAC on the skills create routes.
 * `return_url` and `source_application_id` carry the agent the picker's
 * "Create new" came from (issue 3480): Save returns there with `newSkillId`.
 */
import { createFileRoute } from '@tanstack/react-router';

import { CreateSkill } from '@/pages/skills/CreateSkill';

import { RouteError, RoutePending } from '../../-ui/RouteStatus';
import { pickParams } from '../../-search/params';

export const Route = createFileRoute('/_shell/skills/create')({
  validateSearch: pickParams('return_url', 'source_application_id'),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: CreateSkillRoute,
});

function CreateSkillRoute() {
  return <CreateSkill />;
}
