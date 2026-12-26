/**
 * What the console shows after "End now" in a break-glass (sealed) session
 * (ADR-0059 decision 5, "Path 2"): the session ended with its elevation and
 * the server cleared its cookie, so the console is signed out. The pages of
 * the elevation are not drawn any more; every read from here on would be
 * refused. The only way on is a new sign-in.
 *
 * The link is a plain address, not a router link: `/auth/break-glass` is a
 * page of the server, outside this single-page app.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

const SEALED_SIGN_IN = '/auth/break-glass';

export function SealedSessionEnded(): ReactNode {
  return (
    <Box
      component="main"
      data-testid="break-glass-signed-out"
      sx={{ display: 'flex', flexDirection: 'column', gap: 2, maxWidth: 560, margin: 'auto', padding: 3 }}>
      <Typography variant="headingLarge" component="h1" sx={{ margin: 0 }}>
        {t('pages.admin.breakGlass.signedOut.title', 'The break-glass session ended')}
      </Typography>
      <Typography variant="bodyMedium">
        {t(
          'pages.admin.breakGlass.signedOut.body',
          'You are signed out, and the pages of the session are closed. To work in the console again, sign in again.',
        )}
      </Typography>
      <Link href={SEALED_SIGN_IN} data-testid="break-glass-signed-out-link">
        {t('pages.admin.breakGlass.signedOut.link', 'Break-glass sign-in')}
      </Link>
    </Box>
  );
}
