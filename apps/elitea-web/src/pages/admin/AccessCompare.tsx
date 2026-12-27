/**
 * Access › Compare (ADR-0059 decision 6 and decision 8; R3.9c, issue 2616):
 * two administration roles side by side, from
 * `GET /console/access/role-definitions/compare`: each console item either
 * role opens with each role's level, then the permissions both hold and the
 * ones only one of them holds. The page computes none of it.
 */
import { useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControl from '@mui/material/FormControl';
import InputLabel from '@mui/material/InputLabel';
import MenuItem from '@mui/material/MenuItem';
import Select from '@mui/material/Select';
import Typography from '@mui/material/Typography';

import { useCompareAccessRoleDefinitions, useGetAccessRoleDefinitions } from '@/shared/api/generated/admin/admin';
import type { AccessRoleComparison, AccessRoleDefinition } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, type GridTableColumn } from '@/shared/ui/grid-table';

import { consoleItemLabel } from './accessCopy';
import { AccessReadState } from './accessRead';
import { definitionLabel } from './AccessRoles';

function levelLabel(level: string): string {
  if (level === 'write') return t('pages.admin.access.compare.write', 'Change');
  if (level === 'read') return t('pages.admin.access.compare.read', 'View');
  return t('pages.admin.access.compare.none', '—');
}

interface RolePickerProps {
  readonly side: 'a' | 'b';
  readonly label: string;
  readonly value: string;
  readonly roles: readonly AccessRoleDefinition[];
  readonly onChange: (name: string) => void;
}

function RolePicker({ side, label, value, roles, onChange }: RolePickerProps): ReactNode {
  const id = `admin-access-compare-${side}`;
  return (
    <FormControl size="small" sx={{ minWidth: '14rem' }}>
      <InputLabel id={`${id}-label`}>{label}</InputLabel>
      <Select
        labelId={`${id}-label`}
        label={label}
        value={value}
        onChange={(event) => onChange(event.target.value)}
        data-testid={id}
      >
        {roles.map((role) => (
          <MenuItem key={role.name} value={role.name}>
            {definitionLabel(role)}
          </MenuItem>
        ))}
      </Select>
    </FormControl>
  );
}

function PermissionList({
  title,
  names,
  testId,
}: {
  readonly title: string;
  readonly names: readonly string[];
  readonly testId: string;
}): ReactNode {
  return (
    <Box data-testid={testId} sx={{ flex: '1 1 14rem', minWidth: 0 }}>
      <Typography variant="labelMedium" component="h3">
        {t('pages.admin.access.compare.count', '{{title}} ({{count}})', { title, count: names.length })}
      </Typography>
      <Typography variant="bodySmall" component="div" color="role.text" sx={{ wordBreak: 'break-word' }}>
        {names.length === 0 ? t('pages.admin.access.compare.noPermissions', 'None') : names.join(', ')}
      </Typography>
    </Box>
  );
}

type ComparisonItem = AccessRoleComparison['items'][number];

const itemKey = (entry: ComparisonItem): string => entry.id;

function comparisonColumns(nameA: string, nameB: string): GridTableColumn<ComparisonItem>[] {
  return [
    {
      field: 'item',
      label: t('pages.admin.access.compare.item', 'Console page'),
      width: 'minmax(10rem, 2fr)',
      render: (entry) => consoleItemLabel(entry.id),
    },
    {
      field: 'a',
      label: nameA,
      width: 'minmax(6rem, 1fr)',
      render: (entry) => <span data-level={entry.level_a}>{levelLabel(entry.level_a)}</span>,
    },
    {
      field: 'b',
      label: nameB,
      width: 'minmax(6rem, 1fr)',
      render: (entry) => <span data-level={entry.level_b}>{levelLabel(entry.level_b)}</span>,
    },
  ];
}

function ComparisonTable({ comparison }: { readonly comparison: AccessRoleComparison }): ReactNode {
  const nameA = comparison.a.display_name ?? comparison.a.name;
  const nameB = comparison.b.display_name ?? comparison.b.name;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="admin-access-comparison">
      <DataTable
        label={t('pages.admin.access.compare.table', 'Roles compared by console page')}
        columns={comparisonColumns(nameA, nameB)}
        rows={comparison.items}
        getRowKey={itemKey}
        getRowTestId={(entry) => `admin-access-compare-item-${entry.id}`}
        data-testid="admin-access-compare-table"
      />
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 2 }}>
        <PermissionList
          title={t('pages.admin.access.compare.both', 'Both hold')}
          names={comparison.permissions.both}
          testId="admin-access-compare-both"
        />
        <PermissionList
          title={t('pages.admin.access.compare.onlyRole', 'Only {{role}}', { role: nameA })}
          names={comparison.permissions.only_a}
          testId="admin-access-compare-only-a"
        />
        <PermissionList
          title={t('pages.admin.access.compare.onlyRole', 'Only {{role}}', { role: nameB })}
          names={comparison.permissions.only_b}
          testId="admin-access-compare-only-b"
        />
      </Box>
    </Box>
  );
}

function Comparison({ a, b }: { readonly a: string; readonly b: string }): ReactNode {
  const query = useCompareAccessRoleDefinitions(
    { a, b },
    { query: { select: (response) => (response.status === 200 ? response.data : undefined) } },
  );
  if (query.data === undefined) {
    return <AccessReadState tab="compare" pending={query.isPending} error={query.error} />;
  }
  return <ComparisonTable comparison={query.data} />;
}

export function AccessCompare(): ReactNode {
  const query = useGetAccessRoleDefinitions({
    query: { select: (response) => (response.status === 200 ? response.data.roles : undefined) },
  });
  const [picked, setPicked] = useState<{ a: string; b: string }>({ a: '', b: '' });
  if (query.data === undefined) {
    return <AccessReadState tab="definitions" pending={query.isPending} error={query.error} />;
  }
  const roles = query.data;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 2 }}>
        <RolePicker
          side="a"
          label={t('pages.admin.access.compare.first', 'First role')}
          value={picked.a}
          roles={roles}
          onChange={(a) => setPicked((current) => ({ ...current, a }))}
        />
        <RolePicker
          side="b"
          label={t('pages.admin.access.compare.second', 'Second role')}
          value={picked.b}
          roles={roles}
          onChange={(b) => setPicked((current) => ({ ...current, b }))}
        />
      </Box>
      {picked.a === '' || picked.b === '' ? (
        <Typography variant="bodySmall" color="role.text" data-testid="admin-access-compare-pick">
          {t('pages.admin.access.compare.pick', 'Choose two roles to see them side by side.')}
        </Typography>
      ) : (
        <Comparison a={picked.a} b={picked.b} />
      )}
    </Box>
  );
}
