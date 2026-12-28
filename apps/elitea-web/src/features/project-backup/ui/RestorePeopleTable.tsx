/**
 * The people of a members backup, before a restore (issue 3920): each person's
 * e-mail address, roles, and what a restore does with them (added, or why not).
 * Nothing is applied before the person starts the restore.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { RestoreCategoryPlanOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, type GridTableColumn } from '@/shared/ui/grid-table';

import { personActionText } from '../model/categories';

type Person = NonNullable<RestoreCategoryPlanOutput['people']>[number];

function columnsOf(): GridTableColumn<Person>[] {
  return [
    { field: 'email', label: t('projectBackup.people.column.email', 'E-mail address'), width: 'minmax(12rem, 2fr)', render: (person) => person.email },
    { field: 'roles', label: t('projectBackup.people.column.roles', 'Roles'), width: 'minmax(8rem, 1.5fr)', render: (person) => person.roles.join(', ') },
    { field: 'action', label: t('projectBackup.people.column.action', 'What the restore does'), width: 'minmax(12rem, 2fr)', render: (person) => personActionText(person.action) },
  ];
}

export function RestorePeopleTable({ plan }: { readonly plan: RestoreCategoryPlanOutput | undefined }): ReactNode {
  const people = plan?.people ?? [];
  if (plan === undefined || people.length === 0) return null;
  return (
    <Box component="section" sx={sectionSx} data-testid="restore-people">
      <Typography variant="labelMedium" component="h3">
        {t('projectBackup.people.title', 'People in the file')}
      </Typography>
      <Typography variant="bodySmall" sx={mutedSx}>
        {t('projectBackup.people.hint', 'A restore only adds people who already have an account here. It never makes an account and never sends an invitation.')}
      </Typography>
      <DataTable
        label={t('projectBackup.people.table', 'People in the file and what a restore does with each')}
        columns={columnsOf()}
        rows={people}
        getRowKey={(person) => person.email}
        getRowData={(person) => ({ 'data-action': person.action })}
        emptyMessage={null}
        data-testid="restore-people-table"
      />
      {plan.count > people.length ? (
        <Typography variant="bodySmall" sx={mutedSx}>
          {t('projectBackup.people.limit', 'The first {{shown}} of {{total}} people are shown.', { shown: people.length, total: plan.count })}
        </Typography>
      ) : null}
    </Box>
  );
}

const sectionSx = { display: 'flex', flexDirection: 'column', gap: 1 } as const;
const mutedSx = { color: 'role.textMuted' } as const;
