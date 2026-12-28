/**
 * The assignment control of the Access page (R3.9b, issue 2615), from the
 * server's role definitions (`GET /console/access/role-definitions`).
 *
 * The page re-implements no role rule. Each definition carries the server's
 * answer for a write that gives the role to another person
 * (`assignable_by_caller`, `refusal_code`) and for one that changes the
 * caller's own holding (`self_refusal_code`); this module only turns those
 * answers into the shape `AdminUserRolesSelect` takes.
 */
import type { AccessRoleDefinition } from '@/shared/api/generated/model';

import { refusalLabel } from './accessCopy';
import type { AdministrationRole } from './api/adminRoleOptionsApi';

/** The seed marker a definition's status stands for (`null` for a custom role). */
function markerOf(status: string): string | null {
  switch (status) {
    case 'built_in':
      return 'declared';
    case 'as_found':
    case 'unassignable':
      return status;
    default:
      return null;
  }
}

/** The definitions as the assignment control's roles. */
export function assignmentRoles(definitions: readonly AccessRoleDefinition[]): AdministrationRole[] {
  return definitions.map((role) => ({
    name: role.name,
    builtIn: role.built_in,
    marker: markerOf(role.status),
    displayName: role.display_name === '' ? undefined : role.display_name,
    holdsPermissions: role.permission_count > 0,
  }));
}

/**
 * Which roles the Access control lists: every role but a built-in one that
 * holds nothing (the empty `editor` and `viewer`), which reappears as soon as
 * it holds a permission. A custom role is listed even while empty, and a role
 * that is never assigned is listed so that its reason shows.
 */
export function offeredOnAccess(role: AdministrationRole): boolean {
  return !role.builtIn || role.holdsPermissions || role.marker === 'unassignable';
}

/**
 * Role name → the reason the caller may not give or take it from this
 * person, by the server's answer: the self answer when the person is the
 * caller, the answer for another person otherwise.
 */
export function assignmentRefusals(
  definitions: readonly AccessRoleDefinition[],
  targetIsCaller: boolean,
): ReadonlyMap<string, string> {
  const refusals = new Map<string, string>();
  for (const role of definitions) {
    if (targetIsCaller) {
      if (role.self_refusal_code !== undefined && role.self_refusal_code !== '') {
        refusals.set(role.name, refusalLabel(role.self_refusal_code));
      }
    } else if (!role.assignable_by_caller) {
      refusals.set(role.name, refusalLabel(role.refusal_code));
    }
  }
  return refusals;
}
