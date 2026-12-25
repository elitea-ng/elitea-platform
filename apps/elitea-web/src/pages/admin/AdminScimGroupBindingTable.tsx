/**
 * Admin › Configuration › Authentication — the group-binding table.
 *
 * ## Why `granted` is a column of its own
 *
 * A member the group GRANTED loses the role when they leave the group. A member
 * who already held it keeps it: the identity provider is authoritative over
 * what it gave, not over what it found. Without that distinction on screen an
 * operator removes somebody from a group and expects them out of the project.
 *
 * The editor draws the pager under this table.
 */
import Button from "@mui/material/Button";
import Chip from "@mui/material/Chip";
import Stack from "@mui/material/Stack";
import Table from "@mui/material/Table";
import TableBody from "@mui/material/TableBody";
import TableCell from "@mui/material/TableCell";
import TableHead from "@mui/material/TableHead";
import TableRow from "@mui/material/TableRow";
import Typography from "@mui/material/Typography";

import { t } from "@/shared/i18n";
import { ShortIds } from "@/shared/ui/IdText";

import { useAdminWriteControl } from "./adminWriteAccess";
import type { AdminScimGroupBinding } from "./api/adminScimGroupBindingsApi";

/** The members cell. It names who the group granted and who it merely found. */
function MemberSummary({
  binding,
}: {
  readonly binding: AdminScimGroupBinding;
}) {
  const granted = binding.members.filter((member) => member.granted).length;
  const found = binding.members.length - granted;
  if (binding.members.length === 0) {
    return (
      <Typography variant="bodySmall" color="text.secondary">
        {t("pages.admin.scimGroups.table.noMembers", "No push has arrived yet")}
      </Typography>
    );
  }
  return (
    <Stack direction="row" spacing={1}>
      <Chip
        size="small"
        label={t("pages.admin.scimGroups.table.granted", "{{count}} granted", {
          count: granted,
        })}
      />
      {found > 0 ? (
        <Chip
          size="small"
          variant="outlined"
          label={t(
            "pages.admin.scimGroups.table.alreadyMembers",
            "{{count}} already members",
            {
              count: found,
            },
          )}
        />
      ) : null}
    </Stack>
  );
}

/**
 * The project cell: the name when there is one, and always the id (shortened, whole in the tooltip). An
 * administration binding names no project.
 */
function projectLabel(binding: AdminScimGroupBinding): string {
  if (binding.mode === "administration") {
    return t(
      "pages.admin.scimGroups.table.administration",
      "No project: an administration role",
    );
  }
  if (binding.project_name === undefined || binding.project_name === "") {
    return `#${binding.project_id ?? ""}`;
  }
  return `${binding.project_name} (#${binding.project_id ?? ""})`;
}

export interface AdminScimGroupBindingTableProps {
  readonly bindings: readonly AdminScimGroupBinding[];
  readonly onEdit: (binding: AdminScimGroupBinding) => void;
  readonly onRemove: (binding: AdminScimGroupBinding) => void;
}

export function AdminScimGroupBindingTable({
  bindings,
  onEdit,
  onRemove,
}: AdminScimGroupBindingTableProps) {
  const viewOnly = useAdminWriteControl().disabled;
  if (bindings.length === 0) return null;
  return (
    <Table
      size="small"
      aria-label={t("pages.admin.scimGroups.table.label", "Group bindings")}
    >
      <TableHead>
        <TableRow>
          <TableCell>
            {t("pages.admin.scimGroups.table.group", "Group")}
          </TableCell>
          <TableCell>
            {t("pages.admin.scimGroups.table.project", "Project")}
          </TableCell>
          <TableCell>
            {t("pages.admin.scimGroups.table.role", "Role")}
          </TableCell>
          <TableCell>
            {t("pages.admin.scimGroups.table.members", "Members")}
          </TableCell>
          <TableCell align="right">
            {t("pages.admin.scimGroups.table.actions", "Actions")}
          </TableCell>
        </TableRow>
      </TableHead>
      <TableBody>
        {bindings.map((binding) => (
          <TableRow
            key={binding.id}
            data-testid={`admin-scim-group-binding-${binding.id}`}
          >
            <TableCell>{binding.display_name}</TableCell>
            <TableCell><ShortIds text={projectLabel(binding)} /></TableCell>
            <TableCell>{binding.role_name}</TableCell>
            <TableCell>
              <MemberSummary binding={binding} />
            </TableCell>
            <TableCell align="right">
              <Button
          variant="elitea" color="tertiary"
                size="small"
                disabled={viewOnly}
                onClick={() => {
                  onEdit(binding);
                }}
                sx={{ textTransform: "none" }}
              >
                {t("pages.admin.scimGroups.table.edit", "Edit")}
              </Button>
              <Button
          variant="elitea" color="alarm"
                size="small"
                disabled={viewOnly}
                onClick={() => {
                  onRemove(binding);
                }}
                sx={{ textTransform: "none" }}
              >
                {t("pages.admin.scimGroups.table.remove", "Remove")}
              </Button>
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}
