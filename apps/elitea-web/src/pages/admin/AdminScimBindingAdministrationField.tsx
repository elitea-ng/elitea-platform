/**
 * The administration target of a group binding (ADR-0059 R4.4b, issue 2622):
 * the binding gives a built-in administration role, such as `llm_manager`,
 * to every member of the group, and names no project.
 *
 * The roles and the rules come from the server
 * (`GET /admin/scim_group_bindings/administration/administration_roles`): a
 * role no group may give (`super_admin`, `admin`, a custom role, a custom role
 * that uses a built-in name) is listed disabled with the server's reason. The
 * target is offered only to a caller the server says may write it (a
 * standing global administrator); the save applies both rules again.
 */
import Alert from "@mui/material/Alert";
import ListItemText from "@mui/material/ListItemText";
import MenuItem from "@mui/material/MenuItem";
import TextField from "@mui/material/TextField";

import { t } from "@/shared/i18n";

import { adminRoleLabel } from "./adminRoleCopy";
import type {
  AdminScimAdministrationRole,
  AdminScimGroupBindingMode,
} from "./api/adminScimGroupBindingsApi";

/** Why a group may not give the role, in the page's words; the server's sentence for a code it does not know. */
function notBindableLabel(role: AdminScimAdministrationRole): string {
  switch (role.code) {
    case "top_role":
      return t(
        "pages.admin.scimGroups.adminRole.topRole",
        "A group never gives this role: whoever fills the group would become a global administrator.",
      );
    case "custom_role":
      return t(
        "pages.admin.scimGroups.adminRole.custom",
        "Only a built-in role can be bound, and this role has no built-in record.",
      );
    case "not_declared":
      return t(
        "pages.admin.scimGroups.adminRole.notDeclared",
        "This built-in role is not assignable to a group.",
      );
    default:
      return role.reason;
  }
}

/** The target kind: a project role, or an administration role. */
export function ModeField({
  value,
  onChange,
}: {
  readonly value: AdminScimGroupBindingMode;
  readonly onChange: (mode: AdminScimGroupBindingMode) => void;
}) {
  return (
    <TextField
      select
      label={t("pages.admin.scimGroups.dialog.mode", "The group gives")}
      value={value}
      onChange={(event) => {
        onChange(event.target.value === "administration" ? "administration" : "project");
      }}
      fullWidth
      slotProps={{ htmlInput: { "data-testid": "admin-scim-binding-mode" } }}
    >
      <MenuItem value="project">
        {t("pages.admin.scimGroups.dialog.modeProject", "A role on one project")}
      </MenuItem>
      <MenuItem value="administration" data-testid="admin-scim-binding-mode-administration">
        {t("pages.admin.scimGroups.dialog.modeAdministration", "An administration role")}
      </MenuItem>
    </TextField>
  );
}

/** The administration role a group gives, with the roles no group may give disabled. */
export function AdministrationRoleField({
  roles,
  loading,
  value,
  onChange,
}: {
  readonly roles: readonly AdminScimAdministrationRole[];
  readonly loading: boolean;
  readonly value: string;
  readonly onChange: (role: string) => void;
}) {
  return (
    <>
      <Alert severity="warning" data-testid="admin-scim-binding-admin-note">
        {t(
          "pages.admin.scimGroups.dialog.adminNote",
          "Every member the identity provider puts into this group holds this administration role across the deployment. The group owner at the identity provider then decides who holds it.",
        )}
      </Alert>
      <TextField
        select
        label={t("pages.admin.scimGroups.dialog.adminRole", "Administration role")}
        value={value}
        disabled={loading}
        onChange={(event) => {
          onChange(event.target.value);
        }}
        fullWidth
        slotProps={{ htmlInput: { "data-testid": "admin-scim-binding-admin-role" } }}
      >
        {roles.map((role) => (
          <MenuItem
            key={role.name}
            value={role.name}
            disabled={!role.bindable}
            data-testid={`admin-scim-binding-admin-role-${role.name}`}
          >
            <ListItemText
              primary={role.display_name === "" ? role.name : adminRoleLabel(role.name)}
              secondary={role.bindable ? role.name : notBindableLabel(role)}
            />
          </MenuItem>
        ))}
      </TextField>
    </>
  );
}
