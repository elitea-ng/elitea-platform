/**
 * Settings › Privacy (ADR-0058 §12, E9.6): whether this app sends error
 * reports, on the web and in the desktop build (`features/client-telemetry`).
 */
import Paper from '@mui/material/Paper';

import { PrivacySection } from '@/features/client-telemetry';
import { t } from '@/shared/i18n';
import { DrawerPageHeader } from '@/shared/ui/settings/DrawerPageHeader';

export function PrivacyContent(): React.JSX.Element {
  return (
    <Paper elevation={0} sx={{ height: '100%', overflow: 'auto' }}>
      <DrawerPageHeader title={t('pages.settings.privacy.title', 'Privacy')} />
      <PrivacySection />
    </Paper>
  );
}
