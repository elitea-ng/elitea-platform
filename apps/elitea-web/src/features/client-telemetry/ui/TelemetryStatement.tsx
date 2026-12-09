/**
 * What error reporting sends, where, and what it never sends (ADR-0058 §12,
 * E9.6): the statement Settings › Privacy and the first-run notice share.
 */
import Box from '@mui/material/Box';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { deviceSignalsNote, neverSentItems, reportDestination, sentItems } from '../model/privacyCopy';

function List({ items, testId }: { readonly items: readonly string[]; readonly testId: string }): React.JSX.Element {
  return (
    <Box component="ul" data-testid={testId} sx={{ m: 0, pl: 3 }}>
      {items.map((item) => (
        <li key={item}>
          <Typography variant="bodySmall">{item}</Typography>
        </li>
      ))}
    </Box>
  );
}

export function TelemetryStatement(): React.JSX.Element {
  return (
    <Stack spacing={1.5} data-testid="telemetry-statement">
      <Typography variant="bodyMedium" data-testid="telemetry-destination">
        {reportDestination()}
      </Typography>
      <Box>
        <Typography variant="labelMedium">{t('features.clientTelemetry.sentTitle', 'A report holds:')}</Typography>
        <List items={sentItems()} testId="telemetry-sent" />
      </Box>
      <Box>
        <Typography variant="labelMedium">{t('features.clientTelemetry.neverTitle', 'A report never holds:')}</Typography>
        <List items={neverSentItems()} testId="telemetry-never-sent" />
      </Box>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="telemetry-device-signals">
        {deviceSignalsNote()}
      </Typography>
    </Stack>
  );
}
