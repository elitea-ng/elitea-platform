/**
 * Console › Configuration › Authentication — the group-binding table.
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
import { useMemo } from 'react';

import Chip from '@mui/material/Chip';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';
import { DataTable, RowActions, type GridTableColumn } from '@/shared/ui/grid-table';

import { useAdminWriteControl, viewOnlyReason } from './adminWriteAccess';
import type { AdminScimGroupBinding } from './api/adminScimGroupBindingsApi';

/** The members cell. It names who the group granted and who it merely found. */
function MemberSummary({ binding }: { readonly binding: AdminScimGroupBinding }) {
  const granted = binding.members.filter((member) => member.granted).length;
  const found = binding.members.length - granted;
  if (binding.members.length === 0) {
    return (
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {t('pages.admin.scimGroups.table.noMembers', 'No push has arrived yet')}
      </Typography>
    );
  }
  return (
    <Stack direction="row" spacing={1}>
      <Chip
        size="small"
        label={t('pages.admin.scimGroups.table.granted', '{{count}} granted', {
          count: granted,
        })}
      />
      {found > 0 ? (
        <Chip
          size="small"
          variant="outlined"
          label={t('pages.admin.scimGroups.table.alreadyMembers', '{{count}} already members', {
            count: found,
          })}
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
  if (binding.mode === 'administration') {
    return t('pages.admin.scimGroups.table.administration', 'No project: an administration role');
  }
  if (binding.project_name === undefined || binding.project_name === '') {
    return `#${binding.project_id ?? ''}`;
  }
  return `${binding.project_name} (#${binding.project_id ?? ''})`;
}

export interface AdminScimGroupBindingTableProps {
  readonly bindings: readonly AdminScimGroupBinding[];
  readonly onEdit: (binding: AdminScimGroupBinding) => void;
  readonly onRemove: (binding: AdminScimGroupBinding) => void;
}

const bindingId = (binding: AdminScimGroupBinding): string => binding.id;

export function AdminScimGroupBindingTable({ bindings, onEdit, onRemove }: AdminScimGroupBindingTableProps) {
  const viewOnly = useAdminWriteControl().disabled;
  const columns = useMemo<GridTableColumn<AdminScimGroupBinding>[]>(
    () => [
      {
        field: 'group',
        label: t('pages.admin.scimGroups.table.group', 'Group'),
        width: 'minmax(8rem, 1fr)',
        render: (binding) => binding.display_name,
      },
      {
        field: 'project',
        label: t('pages.admin.scimGroups.table.project', 'Project'),
        width: 'minmax(10rem, 1.4fr)',
        hideBelow: 700,
        render: (binding) => <ShortIds text={projectLabel(binding)} />,
      },
      {
        field: 'role',
        label: t('pages.admin.scimGroups.table.role', 'Role'),
        width: 'minmax(7rem, 1fr)',
        render: (binding) => binding.role_name,
      },
      {
        field: 'members',
        label: t('pages.admin.scimGroups.table.members', 'Members'),
        width: 'minmax(10rem, 1.4fr)',
        hideBelow: 900,
        render: (binding) => <MemberSummary binding={binding} />,
      },
      {
        field: 'actions',
        label: t('pages.admin.scimGroups.table.actions', 'Actions'),
        width: '6rem',
        align: 'right',
        render: (binding) => (
          <RowActions
            rowName={binding.display_name}
            actions={[
              {
                kind: 'edit',
                disabled: viewOnly,
                disabledReason: viewOnlyReason(viewOnly),
                onClick: () => onEdit(binding),
              },
              {
                kind: 'remove',
                disabled: viewOnly,
                disabledReason: viewOnlyReason(viewOnly),
                onClick: () => onRemove(binding),
              },
            ]}
          />
        ),
      },
    ],
    [viewOnly, onEdit, onRemove],
  );
  if (bindings.length === 0) return null;
  return (
    <DataTable
      label={t('pages.admin.scimGroups.table.label', 'Group bindings')}
      columns={columns}
      rows={bindings}
      getRowKey={bindingId}
      getRowTestId={(binding) => `admin-scim-group-binding-${binding.id}`}
      data-testid="admin-scim-group-bindings-table"
    />
  );
}
