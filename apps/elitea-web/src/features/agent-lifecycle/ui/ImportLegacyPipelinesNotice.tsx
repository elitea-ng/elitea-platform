/**
 * The Import preview's report of the legacy pipelines it converted (issue
 * 2930): what each one's YAML will look like changed, what the author still
 * has to fix, and which pipeline blocks the import and why.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import AlertTitle from '@mui/material/AlertTitle';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { legacyPipelineChangeText, legacyPipelineRefusalText, legacyPipelineWarningText } from '@/shared/lib/legacyPipelineYamlText';

import type { LegacyPipelineReport } from '../lib/importLegacyPipelines';

function reportLines(report: LegacyPipelineReport): readonly string[] {
  const { conversion } = report;
  const warnings = conversion.warnings.map(legacyPipelineWarningText);
  if (conversion.status === 'refused') return [legacyPipelineRefusalText(conversion.refusal), ...warnings];
  if (conversion.status === 'converted') return [...conversion.changes.map(legacyPipelineChangeText), ...warnings];
  return warnings;
}

function PipelineReport({ report, testIdPrefix }: { readonly report: LegacyPipelineReport; readonly testIdPrefix: string }): ReactNode {
  return (
    <Box data-testid={`${testIdPrefix}-import-legacy-pipeline`}>
      <Typography variant="labelSmall" component="div">
        {report.name}
      </Typography>
      <Box component="ul" sx={listSx}>
        {reportLines(report).map((line) => (
          <Typography key={line} component="li" variant="bodySmall">
            {line}
          </Typography>
        ))}
      </Box>
    </Box>
  );
}

export interface ImportLegacyPipelinesNoticeProps {
  readonly reports: readonly LegacyPipelineReport[];
  readonly testIdPrefix: string;
}

export function ImportLegacyPipelinesNotice({ reports, testIdPrefix }: ImportLegacyPipelinesNoticeProps): ReactNode {
  if (reports.length === 0) return null;
  const blocked = reports.some((report) => report.conversion.status === 'refused');
  return (
    <Alert severity={blocked ? 'error' : 'info'} role="note" data-testid={`${testIdPrefix}-import-legacy`}>
      <AlertTitle>
        {blocked
          ? t('features.agentLifecycle.import.legacyBlockedTitle', 'A legacy pipeline in this file cannot be converted, so nothing is imported')
          : t('features.agentLifecycle.import.legacyTitle', 'Legacy pipelines are converted on import')}
      </AlertTitle>
      <Box sx={reportsSx}>
        {reports.map((report, index) => (
          <PipelineReport key={`${report.name}-${String(index)}`} report={report} testIdPrefix={testIdPrefix} />
        ))}
      </Box>
    </Alert>
  );
}

const reportsSx: SxProps<Theme> = (theme: Theme) => ({ display: 'flex', flexDirection: 'column', gap: theme.spacing(1) });
const listSx: SxProps<Theme> = (theme: Theme) => ({ margin: 0, paddingLeft: theme.spacing(2.5), display: 'flex', flexDirection: 'column', gap: theme.spacing(0.5) });
