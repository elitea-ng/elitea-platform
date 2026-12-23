/**
 * Admin › Configuration › Authentication — the group-binding dialog.
 *
 * It collects the three values a SCIM group cannot carry: which group, which
 * project, and which role its members receive.
 *
 * ## The project and the role are RESOLVED, not typed
 *
 * The project comes from the admin project listing and the role from that
 * project's own roles, so a binding cannot name a project that does not exist
 * or a role the project does not have. The server refuses both anyway; asking
 * an operator to guess an id and then telling them they guessed wrong is the
 * worse half of that pair.
 *
 * When the project listing cannot be read — it is gated on
 * `projects.projects.projects.view`, which the binding permission does not
 * imply — the dialog falls back to a numeric project id and a typed role name,
 * and SAYS that it did. Rendering an empty picker would read as "this
 * deployment has no projects".
 *
 * ## The administration target (ADR-0059 R4.4b, issue 2622)
 *
 * A caller the server says may write it (a standing global administrator)
 * also chooses "An administration role": the binding then gives a built-in
 * administration role and names no project (`./AdminScimBindingAdministrationField`).
 * Every other caller sees no such target, and an existing administration
 * binding opens read-only for them.
 */
import { useEffect, useMemo, useState } from "react";

import Alert from "@mui/material/Alert";
import Button from "@mui/material/Button";
import Dialog from "@mui/material/Dialog";
import DialogActions from "@mui/material/DialogActions";
import DialogContent from "@mui/material/DialogContent";
import DialogTitle from "@mui/material/DialogTitle";
import Stack from "@mui/material/Stack";
import TextField from "@mui/material/TextField";

import { t } from "@/shared/i18n";

import { AdministrationRoleField, ModeField } from "./AdminScimBindingAdministrationField";
import { ProjectField, RoleField } from "./AdminScimBindingProjectFields";
import { useAdminProjects } from "./api/adminProjectsApi";
import {
  useAdminScimAdministrationRoles,
  useAdminScimGroupProjectRoles,
  type AdminScimAdministrationRoles,
  type AdminScimGroupBinding,
  type AdminScimGroupBindingDraft,
  type AdminScimGroupBindingMode,
} from "./api/adminScimGroupBindingsApi";
import { wireId } from '@elitea/client-core/ids';

/**
 * The project picker reads ONE page and filters it in the browser.
 *
 * A server-side search driven by the input would re-query on every keystroke,
 * and the re-render it causes feeds the control's own input event — MUI's
 * Autocomplete then loops. A page of this size covers every deployment this
 * screen has, and an operator on a larger one still has the id field the
 * fallback below renders.
 */
const PROJECT_PAGE_SIZE = 200;

export interface AdminScimGroupBindingDialogProps {
  readonly open: boolean;
  readonly editing: AdminScimGroupBinding | undefined;
  readonly isSaving: boolean;
  readonly serverError: string | undefined;
  readonly onClose: () => void;
  readonly onSubmit: (draft: AdminScimGroupBindingDraft) => void;
}

interface ProjectTargetProps {
  readonly projectId: string;
  readonly roleName: string;
  readonly onProject: (projectId: string) => void;
  readonly onRole: (role: string) => void;
}

/** The project and its role, read from the server. */
function ProjectTarget({ projectId, roleName, onProject, onRole }: ProjectTargetProps) {
  const projectsQuery = useAdminProjects({
    limit: PROJECT_PAGE_SIZE,
    offset: 0,
  });
  const projects = useMemo(
    () => projectsQuery.data?.rows ?? [],
    [projectsQuery.data],
  );
  const projectsUnavailable = projectsQuery.error != null;
  // The project's OWN roles, and only once a project is chosen. NOT the general
  // role listing: it answers a hardcoded admin/editor/viewer for a project that
  // carries no role rows, and a control fed by that offers a role its own save
  // then refuses. See useAdminScimGroupProjectRoles.
  const rolesQuery = useAdminScimGroupProjectRoles(wireId(projectId));
  const roles = useMemo(() => rolesQuery.data ?? [], [rolesQuery.data]);
  return (
    <>
      <ProjectField
        unavailable={projectsUnavailable}
        loading={projectsQuery.isLoading}
        projects={projects}
        selected={projects.find((project) => String(project.id) === projectId)}
        projectId={projectId}
        onSelect={(id) => {
          onProject(id);
          // The role belongs to the project, so it cannot outlive a change
          // of project.
          onRole("");
        }}
      />
      <RoleField
        typed={rolesQuery.error != null || projectsUnavailable}
        loading={rolesQuery.isLoading}
        roles={roles}
        projectChosen={projectId !== ""}
        value={roleName}
        onChange={onRole}
      />
    </>
  );
}

interface DraftFields {
  readonly displayName: string;
  readonly mode: AdminScimGroupBindingMode;
  readonly projectId: string;
  readonly roleName: string;
}

/** Whether the draft can be saved, by its target. */
function draftComplete(draft: DraftFields, administration: AdminScimAdministrationRoles | undefined): boolean {
  if (draft.displayName.trim() === "" || draft.roleName.trim() === "") return false;
  if (draft.mode === "administration") {
    return (
      administration?.callerMayBind === true &&
      administration.roles.some((role) => role.name === draft.roleName && role.bindable)
    );
  }
  const projectId = wireId(draft.projectId);
  return Number.isInteger(projectId) && projectId > 0;
}

interface TargetProps {
  readonly draft: DraftFields;
  readonly administration: AdminScimAdministrationRoles | undefined;
  readonly administrationLoading: boolean;
  /** The administration roles could not be read. */
  readonly administrationFailed: boolean;
  readonly onMode: (mode: AdminScimGroupBindingMode) => void;
  readonly onProject: (projectId: string) => void;
  readonly onRole: (role: string) => void;
}

/** The target: a project role, or (for a caller who may) an administration role. */
function BindingTarget({
  draft,
  administration,
  administrationLoading,
  administrationFailed,
  onMode,
  onProject,
  onRole,
}: TargetProps) {
  const mayBind = administration?.callerMayBind === true;
  // An administration binding waits for the server's answer: a lock shown
  // while it loads, or after it failed, would claim the caller may not.
  if (draft.mode === "administration" && administration === undefined) {
    return administrationFailed ? (
      <Alert severity="error" data-testid="admin-scim-binding-admin-failed">
        {t(
          "pages.admin.scimGroups.dialog.adminFailed",
          "The administration roles could not be read. Close the dialog and try again.",
        )}
      </Alert>
    ) : null;
  }
  if (draft.mode === "administration" && !mayBind) {
    return (
      <Alert severity="info" data-testid="admin-scim-binding-admin-locked">
        {t(
          "pages.admin.scimGroups.dialog.adminLocked",
          "This binding gives the administration role {{role}}. Only a global administrator, without an elevation, changes it.",
          { role: draft.roleName },
        )}
      </Alert>
    );
  }
  return (
    <>
      {mayBind ? <ModeField value={draft.mode} onChange={onMode} /> : null}
      {draft.mode === "administration" ? (
        <AdministrationRoleField
          roles={administration?.roles ?? []}
          loading={administrationLoading}
          value={draft.roleName}
          onChange={onRole}
        />
      ) : (
        <ProjectTarget projectId={draft.projectId} roleName={draft.roleName} onProject={onProject} onRole={onRole} />
      )}
    </>
  );
}

export function AdminScimGroupBindingDialog({
  open,
  editing,
  isSaving,
  serverError,
  onClose,
  onSubmit,
}: AdminScimGroupBindingDialogProps) {
  const [displayName, setDisplayName] = useState("");
  const [mode, setMode] = useState<AdminScimGroupBindingMode>("project");
  const [projectId, setProjectId] = useState("");
  const [roleName, setRoleName] = useState("");

  // The form is re-seeded when the dialog OPENS, not on every render: an
  // operator's typing must survive a parent re-render, and a re-open of the
  // same row must not show the previous row's values.
  useEffect(() => {
    if (!open) return;
    const administration = editing?.mode === "administration";
    setDisplayName(editing?.display_name ?? "");
    setMode(administration ? "administration" : "project");
    setProjectId(editing === undefined || administration ? "" : String(editing.project_id));
    setRoleName(editing?.role_name ?? "");
  }, [open, editing]);

  const administrationQuery = useAdminScimAdministrationRoles(open);
  const draft = { displayName, mode, projectId, roleName };
  const complete = draftComplete(draft, administrationQuery.data);

  const submit = (): void => {
    if (!complete) return;
    const next: AdminScimGroupBindingDraft = {
      displayName: displayName.trim(),
      mode,
      projectId: mode === "project" ? wireId(projectId) : 0,
      roleName: roleName.trim(),
    };
    // `id` is SPREAD IN only when there is one. `exactOptionalPropertyTypes`
    // distinguishes an absent property from one set to `undefined`, and the
    // absent one is what "this is a new binding" means to the client — it
    // chooses POST over PUT.
    onSubmit(editing === undefined ? next : { ...next, id: editing.id });
  };

  return (
    <Dialog
      open={open}
      onClose={onClose}
      maxWidth="sm"
      fullWidth
      data-testid="admin-scim-binding-dialog"
    >
      <DialogTitle>
        {editing === undefined
          ? t(
              "pages.admin.scimGroups.dialog.addTitle",
              "Bind a directory group",
            )
          : t("pages.admin.scimGroups.dialog.editTitle", "Edit group binding")}
      </DialogTitle>
      <DialogContent>
        <Stack spacing={2} sx={{ mt: "0.5rem" }}>
          {serverError !== undefined ? (
            <Alert
              severity="error"
              data-testid="admin-scim-binding-dialog-error"
            >
              {serverError}
            </Alert>
          ) : null}

          {/* Stated BEFORE the save, because the save applies it. */}
          {editing !== undefined ? (
            <Alert severity="info" data-testid="admin-scim-binding-move-note">
              {t(
                "pages.admin.scimGroups.dialog.moveNote",
                "Changing the project or the role moves the access this group granted: its members lose the old role and receive the new one. Members added by hand are not affected.",
              )}
            </Alert>
          ) : null}

          <TextField
            label={t(
              "pages.admin.scimGroups.dialog.groupName",
              "Group name at the identity provider",
            )}
            helperText={t(
              "pages.admin.scimGroups.dialog.groupNameHelp",
              "The displayName the identity provider pushes. The first push is matched on it; afterwards the group is matched on its own identifier, so a rename keeps working.",
            )}
            value={displayName}
            onChange={(event) => {
              setDisplayName(event.target.value);
            }}
            fullWidth
            slotProps={{
              htmlInput: { "data-testid": "admin-scim-binding-name" },
            }}
          />

          <BindingTarget
            draft={draft}
            administration={administrationQuery.data}
            administrationLoading={administrationQuery.isLoading}
            administrationFailed={administrationQuery.isError}
            onMode={(next) => {
              setMode(next);
              // A role of one target is no role of the other.
              setRoleName("");
            }}
            onProject={setProjectId}
            onRole={setRoleName}
          />
        </Stack>
      </DialogContent>
      <DialogActions>
        <Button
          onClick={onClose}
          disabled={isSaving}
          sx={{ textTransform: "none" }}
        >
          {t("pages.admin.scimGroups.dialog.cancel", "Cancel")}
        </Button>
        <Button
          variant="contained"
          onClick={submit}
          disabled={!complete || isSaving}
          sx={{ textTransform: "none" }}
          data-testid="admin-scim-binding-save"
        >
          {t("pages.admin.scimGroups.dialog.save", "Save")}
        </Button>
      </DialogActions>
    </Dialog>
  );
}
