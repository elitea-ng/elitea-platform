/**
 * Administration roles a SCIM group gives (ADR-0059 R4.4b, issue 2622), on
 * the Administrators tab of Access.
 *
 * `GET /console/access/roles` names, for each role, the SCIM group bindings
 * that give it (`managed_by`) and whether it also has a direct grant
 * (`also_direct`). A role a group gives is removed by nobody on this page:
 * the server refuses it (409 `role_managed_by_group`), so the assignment
 * control shows it disabled with the group's name. This module only turns
 * the server's answer into the control's refusals and the row's lines.
 */
import type { AdministrationRoleHolder, AdministrationRoleHolderRole } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { shortId } from '@/shared/ui/IdText';

/** The roles of a holder that a SCIM group gives. */
export function managedRolesOf(holder: AdministrationRoleHolder): AdministrationRoleHolderRole[] {
  return holder.roles.filter((role) => role.managed_by.length > 0);
}

/** The groups of a managed role, each with its binding, joined. */
export function bindingNames(role: AdministrationRoleHolderRole): string {
  return role.managed_by
    .map((binding) =>
      t('pages.admin.access.managed.binding', '“{{name}}” (binding {{id}})', {
        name: binding.display_name,
        id: shortId(binding.id),
      }),
    )
    .join(', ');
}

/** Why a managed role cannot be removed here. */
function managedRefusal(role: AdministrationRoleHolderRole): string {
  return t(
    'pages.admin.access.managed.refusal',
    'Given by the identity provider group {{groups}}. Remove the person from the group at the identity provider, or delete the binding.',
    { groups: bindingNames(role) },
  );
}

/**
 * The control's refusals with the managed roles added: a managed role is
 * disabled with the group's reason, whatever the role rules answer.
 */
export function withManagedRefusals(
  refusals: ReadonlyMap<string, string>,
  holder: AdministrationRoleHolder,
): ReadonlyMap<string, string> {
  const managed = managedRolesOf(holder);
  if (managed.length === 0) return refusals;
  const merged = new Map(refusals);
  for (const role of managed) merged.set(role.name, managedRefusal(role));
  return merged;
}
