/**
 * The first-run notice about error reports (ADR-0058 §12, E9.6), shown once
 * after the first sign-in, before any report could be sent:
 *
 * - desktop: the level is `off` (the desktop default) and stays `off` until
 *   the person changes it in Settings › Privacy; the notice says so;
 * - web: reports are on at `errors` by default; the notice says so, and how
 *   to turn them off.
 *
 * Same statement as Settings › Privacy (destination, what is sent and never
 * sent, device signals are not reports) and a way to open it. A panel in the
 * corner, not a modal: it blocks nothing else on the page. Not shown when the
 * organization forbids reporting (nothing is ever sent then). Stored as shown
 * the moment it is on screen, so a reload does not show it again, while a
 * policy that later allows reporting still gets its notice.
 */
import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';
import { useEffect, useState } from 'react';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { markNoticeShown, wasNoticeShown } from '../model/firstRunNotice';
import { currentLevelText } from '../model/privacyCopy';
import { usePrivacySettings } from '../model/usePrivacySettings';
import { TelemetryStatement } from './TelemetryStatement';

interface TelemetryFirstRunNoticeProps {
  /** Opens Settings › Privacy. */
  readonly onOpenSettings: () => void;
}

const PANEL_SX: SxProps<Theme> = {
  position: 'fixed',
  right: (theme) => theme.spacing(2),
  bottom: (theme) => theme.spacing(2),
  zIndex: (theme) => theme.zIndex.snackbar,
  width: '26rem',
  maxWidth: '90vw',
  maxHeight: '70vh',
  overflow: 'auto',
  p: 2,
};

export function TelemetryFirstRunNotice({ onOpenSettings }: TelemetryFirstRunNoticeProps): React.JSX.Element | null {
  const { state } = usePrivacySettings();
  const [dismissed, setDismissed] = useState(wasNoticeShown);
  const visible = !dismissed && state !== undefined && state.hidden !== 'forbidden';
  useEffect(() => {
    if (visible) markNoticeShown();
  }, [visible]);
  if (!visible || state === undefined) return null;
  return (
    <Paper elevation={8} sx={PANEL_SX} role="dialog" aria-modal="false" aria-labelledby="telemetry-first-run-title" data-testid="telemetry-first-run-notice">
      <Stack spacing={1.5}>
        <Typography id="telemetry-first-run-title" component="h2" variant="headingSmall">
          {t('features.clientTelemetry.notice.title', 'About error reports')}
        </Typography>
        <Typography variant="bodyMedium" data-testid="telemetry-first-run-state">
          {currentLevelText(state.level)}
        </Typography>
        <TelemetryStatement />
        <Box sx={{ display: 'flex', justifyContent: 'flex-end', gap: 1 }}>
          <BaseBtn variant="secondary" onClick={() => setDismissed(true)}>
            {t('features.clientTelemetry.notice.dismiss', 'Got it')}
          </BaseBtn>
          <BaseBtn
            variant="contained"
            onClick={() => {
              setDismissed(true);
              onOpenSettings();
            }}
          >
            {t('features.clientTelemetry.notice.openSettings', 'Open Settings › Privacy')}
          </BaseBtn>
        </Box>
      </Stack>
    </Paper>
  );
}
