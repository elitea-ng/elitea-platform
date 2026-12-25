/**
 * The status of a run that the upgrade of the platform ended (code
 * `PLATFORM_UPGRADED`, ADR-0068). It says why the run ended and that it can be
 * started again. The text is the app's own, so it follows the language; the
 * server's sentence is English.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import AlertTitle from '@mui/material/AlertTitle';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

/** The failure code of a run that the switch to GUIDs ended (`UpgradeRunCode` in elitea-main). */
export const PLATFORM_UPGRADED_CODE = 'PLATFORM_UPGRADED';

/** The notice of a run that an upgrade ended. */
export function UpgradeEndedNotice(): ReactNode {
  return (
    <Alert
      severity="info"
      data-testid="error-trace"
      data-outcome="upgraded"
      sx={{ mt: 1, mb: 1, alignSelf: 'stretch', width: '100%' }}
    >
      <AlertTitle>{t('runtimeFailure.upgradedTitle', 'Run ended by an upgrade')}</AlertTitle>
      <Typography variant="bodySmall" component="p">
        {t(
          'runtimeFailure.upgradedBody',
          'The platform was upgraded while this run was open, so it ended. Your messages are kept. Send your message again to start it again.',
        )}
      </Typography>
    </Alert>
  );
}
