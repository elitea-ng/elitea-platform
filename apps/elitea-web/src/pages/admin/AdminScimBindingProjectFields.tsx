/**
 * The project target of a group binding (`mode: project`): the project and
 * one of its own roles. Split out of the binding dialog
 * (`./AdminScimGroupBindingDialog`), which also offers the administration
 * target (ADR-0059 R4.4b, issue 2622).
 */
import Alert from "@mui/material/Alert";
import Autocomplete from "@mui/material/Autocomplete";
import MenuItem from "@mui/material/MenuItem";
import TextField from "@mui/material/TextField";

import { t } from "@/shared/i18n";
import { shortId } from "@/shared/ui/IdText";

import type { AdminProjectRow } from "./api/adminProjectsApi";

/**
 * The project field.
 *
 * A picker when the project listing can be read, and a numeric id when it
 * cannot — the listing is gated on `projects.projects.projects.view`, which the
 * binding permission does not imply. The fallback SAYS why it is there: an
 * empty picker would read as "this deployment has no projects".
 */
export function ProjectField({
  unavailable,
  loading,
  projects,
  selected,
  projectId,
  onSelect,
}: {
  readonly unavailable: boolean;
  readonly loading: boolean;
  readonly projects: readonly AdminProjectRow[];
  readonly selected: AdminProjectRow | undefined;
  readonly projectId: string;
  readonly onSelect: (projectId: string) => void;
}) {
  if (unavailable) {
    return (
      <>
        <Alert
          severity="warning"
          data-testid="admin-scim-binding-projects-error"
        >
          {t(
            "pages.admin.scimGroups.dialog.projectsUnavailable",
            "The project list could not be read, so the project must be entered by its id. It needs the project view permission.",
          )}
        </Alert>
        <TextField
          label={t("pages.admin.scimGroups.dialog.projectId", "Project id")}
          value={projectId}
          onChange={(event) => {
            onSelect(event.target.value.replace(/\D/gu, ""));
          }}
          fullWidth
          slotProps={{
            htmlInput: { "data-testid": "admin-scim-binding-project-id" },
          }}
        />
      </>
    );
  }
  return (
    <Autocomplete
      options={projects}
      value={selected ?? null}
      loading={loading}
      getOptionLabel={(project) => `${project.name} (#${shortId(project.id)})`}
      isOptionEqualToValue={(option, value) => option.id === value.id}
      onChange={(_event, project) => {
        onSelect(project === null ? "" : String(project.id));
      }}
      renderInput={(params) => (
        <TextField
          {...params}
          label={t("pages.admin.scimGroups.dialog.project", "Project")}
          helperText={t(
            "pages.admin.scimGroups.dialog.projectHelp",
            "The project this group grants access to. A group push never creates one.",
          )}
          // The whole of the Autocomplete's own slotProps is carried through and
          // only `htmlInput` is extended: replacing the object would drop the
          // input adornments the control renders its buttons into.
          slotProps={{
            ...params.slotProps,
            htmlInput: {
              ...params.slotProps?.htmlInput,
              "data-testid": "admin-scim-binding-project",
            },
          }}
        />
      )}
    />
  );
}

/**
 * The role field. A select over the CHOSEN PROJECT's own roles, so a binding
 * cannot name a role the project does not have; typed when those roles cannot
 * be read.
 */
export function RoleField({
  typed,
  loading,
  roles,
  projectChosen,
  value,
  onChange,
}: {
  readonly typed: boolean;
  readonly loading: boolean;
  readonly roles: readonly string[];
  readonly projectChosen: boolean;
  readonly value: string;
  readonly onChange: (role: string) => void;
}) {
  if (!typed && projectChosen && !loading && roles.length === 0) {
    // An EMPTY answer is a true one: this project carries no roles, so no
    // binding on it can grant anything. Offering the platform defaults here is
    // how a control comes to suggest a value its own save refuses.
    return (
      <Alert severity="warning" data-testid="admin-scim-binding-no-roles">
        {t(
          "pages.admin.scimGroups.dialog.noRoles",
          "This project has no roles, so a group cannot grant anything on it. Provision the project, or choose another.",
        )}
      </Alert>
    );
  }
  if (typed) {
    return (
      <TextField
        label={t("pages.admin.scimGroups.dialog.role", "Role")}
        helperText={t(
          "pages.admin.scimGroups.dialog.roleHelpTyped",
          "The project role every member of this group receives. A project is provisioned with admin, editor, viewer and system.",
        )}
        value={value}
        onChange={(event) => {
          onChange(event.target.value);
        }}
        fullWidth
        slotProps={{ htmlInput: { "data-testid": "admin-scim-binding-role" } }}
      />
    );
  }
  return (
    <TextField
      select
      label={t("pages.admin.scimGroups.dialog.role", "Role")}
      helperText={t(
        "pages.admin.scimGroups.dialog.roleHelp",
        "The project role every member of this group receives. Membership on this platform is always a role on a project.",
      )}
      value={value}
      disabled={!projectChosen || loading}
      onChange={(event) => {
        onChange(event.target.value);
      }}
      fullWidth
      slotProps={{ htmlInput: { "data-testid": "admin-scim-binding-role" } }}
    >
      {roles.map((role) => (
        <MenuItem key={role} value={role}>
          {role}
        </MenuItem>
      ))}
    </TextField>
  );
}
