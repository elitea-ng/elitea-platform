/**
 * The Resume action of a source whose last run failed or was interrupted
 * (issue 3926).
 *
 * IT STARTS AN ORDINARY RUN through the same path as "Run ingestion": the
 * estimate first, then the run, never a full rebuild. The engine kept the
 * extraction of every file the stopped run finished (issue 3907), and the new
 * run reuses them instead of asking the model again. The hint says so, because
 * the estimate on screen still counts every file the run reads.
 */
import Box from '@mui/material/Box';
import Tooltip from '@mui/material/Tooltip';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

export interface ResumeIngestionButtonProps {
  readonly disabled: boolean;
  readonly onResume: () => void;
}

export function ResumeIngestionButton({ disabled, onResume }: ResumeIngestionButtonProps): React.JSX.Element {
  return (
    <Tooltip
      describeChild
      title={t(
        'inventory.sources.resumeHint',
        'Runs the ingestion again. Any files the last run finished are reused, so only the others are sent to the model. A run that failed before reading files reuses nothing.',
      )}
    >
      {/* A disabled button fires no events, so the hint is anchored on a wrapper. */}
      <Box component="span">
        <BaseBtn
          variant="secondary"
          size="small"
          data-testid="inventory-resume-ingestion"
          disabled={disabled}
          onClick={onResume}
        >
          {t('inventory.sources.resume', 'Resume')}
        </BaseBtn>
      </Box>
    </Tooltip>
  );
}
