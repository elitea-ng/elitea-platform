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

type Outcome = 'blocked' | 'needsFix' | 'converted';

/**
 * Blocked when a pipeline cannot be converted. A reserved state key is the
 * author's to rename (templates read it by name), so it does not block, but
 * the title says the pipeline will not run until it is fixed.
 */
function outcomeOf(reports: readonly LegacyPipelineReport[]): Outcome {
  if (reports.some((report) => report.conversion.status === 'refused')) return 'blocked';
  return reports.some((report) => report.conversion.warnings.length > 0) ? 'needsFix' : 'converted';
}

const SEVERITY = { blocked: 'error', needsFix: 'warning', converted: 'info' } as const;

function outcomeTitle(outcome: Outcome): string {
  if (outcome === 'blocked') return t('features.agentLifecycle.import.legacyBlockedTitle', 'A legacy pipeline in this file cannot be converted, so nothing is imported');
  if (outcome === 'needsFix') return t('features.agentLifecycle.import.legacyNeedsFixTitle', 'Legacy pipelines are converted on import, but some will not run until you fix them');
  return t('features.agentLifecycle.import.legacyTitle', 'Legacy pipelines are converted on import');
}

export function ImportLegacyPipelinesNotice({ reports, testIdPrefix }: ImportLegacyPipelinesNoticeProps): ReactNode {
  if (reports.length === 0) return null;
  const outcome = outcomeOf(reports);
  return (
    <Alert severity={SEVERITY[outcome]} role="note" data-testid={`${testIdPrefix}-import-legacy`}>
      <AlertTitle>{outcomeTitle(outcome)}</AlertTitle>
      <Box sx={reportsSx}>
        {reports.map((report, index) => (
          <PipelineReport key={`${report.name}-${String(index)}`} report={report} testIdPrefix={testIdPrefix} />
        ))}
      </Box>
    </Alert>
  );
}

const reportsSx: SxProps<Theme> = (theme: Theme) => ({ display: 'flex', flexDirection: 'column', gap: theme.spacing(1) });
const listSx: SxProps<Theme> = (theme: Theme) => ({ margin: 0, paddingLeft: theme.spacing(3), display: 'flex', flexDirection: 'column', gap: theme.spacing(0.5) });
