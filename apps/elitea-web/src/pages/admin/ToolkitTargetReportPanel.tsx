/**
 * The report to read before the platform setting `toolkit_target_scope` is
 * turned on (ADR-0044 amendment 2): the toolkits of a family that can write
 * which have no list of allowed targets, what they did in the last 30 days, and
 * the scope in force now. It reads only; the setting itself is
 * under Agent rules, in the Connector Catalogue section.
 *
 * A call's own target is not in the step record, so the table says how many
 * calls the records cannot place; it never shows an empty column as "no
 * target". A list of the toolkits is never empty by accident: an unreadable
 * report says so, and an empty list says that no toolkit would be refused.
 *
 * The report reads big tables on the server, so the page does not ask for it
 * when it opens: a person asks with the button.
 */
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import { useGetToolkitTargetReport } from '@/shared/api/generated/admin/admin';
import type { ToolkitTargetReport } from '@/shared/api/generated/model/toolkitTargetReport.zod';
import type { ToolkitTargetReportRow } from '@/shared/api/generated/model/toolkitTargetReportRow.zod';
import { unwrapBody } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';
import { GridTable, GridTableBody, GridTableHeader, GridTableRow, type GridTableColumn } from '@/shared/ui/grid-table';
import { shortId } from '@/shared/ui/IdText';
import { StatusChip } from '@/shared/ui/status-chip';

function columns(): readonly GridTableColumn<ToolkitTargetReportRow>[] {
  return [
    { field: 'name', label: t('pages.admin.toolkitTargets.column.toolkit', 'Toolkit'), width: 'minmax(10rem, 2fr)' },
    { field: 'type', label: t('pages.admin.toolkitTargets.column.type', 'Type'), width: 'minmax(6rem, 1fr)' },
    {
      field: 'project_id',
      label: t('pages.admin.toolkitTargets.column.project', 'Project'),
      width: 'minmax(6rem, 1fr)',
      render: (row) => shortId(row.project_id),
    },
    {
      field: 'calls',
      label: t('pages.admin.toolkitTargets.column.calls', 'Calls in {{days}} days', { days: 30 }),
      width: 'minmax(7rem, 1fr)',
      align: 'right',
    },
    {
      field: 'targets',
      label: t('pages.admin.toolkitTargets.column.targets', 'Targets seen'),
      width: 'minmax(10rem, 2fr)',
      render: (row) =>
        row.targets.length === 0
          ? t('pages.admin.toolkitTargets.noneSeen', 'None recorded')
          : row.targets.map((target) => target.value).join(', '),
    },
  ];
}

function ScopeLine({ report }: { readonly report: ToolkitTargetReport }) {
  const required = report.effective_scope === 'required';
  return (
    <Stack direction="row" spacing={1} sx={{ alignItems: 'center' }} data-testid="toolkit-targets-scope">
      <StatusChip
        tone={required ? 'success' : 'neutral'}
        label={
          required
            ? t('pages.admin.toolkitTargets.scope.required', 'A list is required')
            : t('pages.admin.toolkitTargets.scope.open', 'A list is optional')
        }
      />
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {report.governed_profile
          ? t('pages.admin.toolkitTargets.scope.governed', 'The governed profile requires a list for every toolkit that can write.')
          : t('pages.admin.toolkitTargets.scope.setting', 'Set under Agent rules › Connector Catalogue › Toolkit Target Scope.')}
      </Typography>
    </Stack>
  );
}

function ReportBody({ report }: { readonly report: ToolkitTargetReport }) {
  const template = columns()
    .map((column) => column.width ?? '1fr')
    .join(' ');
  return (
    <Stack spacing={1}>
      <ScopeLine report={report} />
      {report.toolkits.length === 0 ? (
        <Alert severity="success" data-testid="toolkit-targets-empty">
          {t('pages.admin.toolkitTargets.empty', 'Every toolkit that can write has a list of allowed targets. Turning the setting on refuses none of them.')}
        </Alert>
      ) : (
        <Box component="section" tabIndex={0} aria-label={t('pages.admin.toolkitTargets.tableLabel', 'Toolkits with no list of allowed targets')} sx={{ overflowX: 'auto' }}>
          <GridTable data-testid="toolkit-targets-table">
            <GridTableHeader columns={columns()} gridTemplateColumns={template} />
            <GridTableBody>
              {report.toolkits.map((row) => (
                <GridTableRow
                  key={`${row.project_id}:${row.toolkit_id}`}
                  row={row}
                  columns={columns()}
                  gridTemplateColumns={template}
                  data-testid={`toolkit-targets-row-${row.toolkit_id}`}
                />
              ))}
            </GridTableBody>
          </GridTable>
        </Box>
      )}
      {report.notes.map((note) => (
        <Typography key={note} variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {note}
        </Typography>
      ))}
    </Stack>
  );
}

export function ToolkitTargetReportPanel() {
  const [requested, setRequested] = useState(false);
  const query = useGetToolkitTargetReport({ query: { enabled: requested } });
  const report = unwrapBody(query.data) as ToolkitTargetReport | undefined;
  return (
    <Stack spacing={1} component="section" aria-label={t('pages.admin.toolkitTargets.title', 'Allowed targets')} data-testid="toolkit-targets-panel">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.toolkitTargets.title', 'Allowed targets')}
      </Typography>
      <Typography variant="bodyMedium" component="p" sx={{ color: 'role.textMuted' }}>
        {t('pages.admin.toolkitTargets.intro', 'Toolkits that can write and have no list of allowed targets. Read this before you require a list: each of them is refused at the next save.')}
      </Typography>
      {requested ? null : (
        <Box>
          <Button variant="outlined" onClick={() => setRequested(true)} data-testid="toolkit-targets-show">
            {t('pages.admin.toolkitTargets.show', 'Show report')}
          </Button>
        </Box>
      )}
      {requested && query.isPending ? <LinearProgress /> : null}
      {query.isError ? (
        <Alert severity="warning" data-testid="toolkit-targets-error">
          {t('pages.admin.toolkitTargets.error', 'The report could not be read.')}
        </Alert>
      ) : null}
      {report === undefined ? null : <ReportBody report={report} />}
    </Stack>
  );
}
