/**
 * What a paste of a legacy pipeline changed, shown above the YAML editor
 * before anything is saved (issue 2930). See `./useLegacyYamlPaste.ts`.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import AlertTitle from '@mui/material/AlertTitle';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { legacyPipelineChangeText, legacyPipelineRefusalText, legacyPipelineWarningText } from '@/shared/lib/legacyPipelineYamlText';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { ReportedConversion } from './useLegacyYamlPaste';

export interface LegacyYamlConversionNoticeProps {
  readonly conversion: ReportedConversion | undefined;
  readonly onUndo: () => void;
  readonly onDismiss: () => void;
}

function lines(conversion: ReportedConversion): readonly string[] {
  const warnings = conversion.warnings.map(legacyPipelineWarningText);
  if (conversion.status === 'refused') return [legacyPipelineRefusalText(conversion.refusal), ...warnings];
  if (conversion.status === 'converted') return [...conversion.changes.map(legacyPipelineChangeText), ...warnings];
  return warnings;
}

function title(conversion: ReportedConversion): string {
  if (conversion.status === 'converted') return t('features.pipelines.legacyYaml.convertedTitle', 'Converted from the legacy format');
  if (conversion.status === 'refused') return t('features.pipelines.legacyYaml.refusedTitle', 'This legacy pipeline was not converted');
  return t('features.pipelines.legacyYaml.warningTitle', 'Before you save');
}

function severity(conversion: ReportedConversion): 'info' | 'warning' | 'error' {
  if (conversion.status === 'refused') return 'error';
  return conversion.status === 'converted' ? 'info' : 'warning';
}

export function LegacyYamlConversionNotice({ conversion, onUndo, onDismiss }: LegacyYamlConversionNoticeProps): ReactNode {
  if (conversion === undefined) return null;
  return (
    <Alert component="output" severity={severity(conversion)} data-testid="pipeline-yaml-legacy-notice" sx={rootSx}>
      <AlertTitle>{title(conversion)}</AlertTitle>
      <Box component="ul" sx={listSx}>
        {lines(conversion).map((line) => (
          <Typography key={line} component="li" variant="bodySmall">
            {line}
          </Typography>
        ))}
      </Box>
      {conversion.status === 'converted' && (
        <Typography variant="bodySmall" component="p">
          {t('features.pipelines.legacyYaml.reviewHint', 'Review the YAML, then save. Undo conversion puts back the YAML exactly as pasted.')}
        </Typography>
      )}
      <Box sx={actionsSx}>
        {conversion.status === 'converted' && (
          <BaseBtn variant="secondary" onClick={onUndo} data-testid="pipeline-yaml-legacy-undo">
            {t('features.pipelines.legacyYaml.undo', 'Undo conversion')}
          </BaseBtn>
        )}
        <BaseBtn variant="secondary" onClick={onDismiss} data-testid="pipeline-yaml-legacy-dismiss">
          {t('features.pipelines.legacyYaml.dismiss', 'Dismiss')}
        </BaseBtn>
      </Box>
    </Alert>
  );
}

const rootSx: SxProps<Theme> = (theme: Theme) => ({ margin: theme.spacing(0.5), flexShrink: 0 });
const listSx: SxProps<Theme> = (theme: Theme) => ({ margin: 0, paddingLeft: theme.spacing(2.5), display: 'flex', flexDirection: 'column', gap: theme.spacing(0.5) });
const actionsSx: SxProps<Theme> = (theme: Theme) => ({ display: 'flex', gap: theme.spacing(1), marginTop: theme.spacing(1) });
