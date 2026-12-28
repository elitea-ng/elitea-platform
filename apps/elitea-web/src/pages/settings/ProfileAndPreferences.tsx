/**
 * Settings › Profile and preferences: who you are signed in as (with Log out),
 * then the preferences (theme, voice, sound). Profile was a read-only page of
 * its own; it is the "Account" block at the top of this one, anchor `account`
 * (`/settings/profile` redirects to `/settings/preferences#account`).
 *
 * Log out stays one click from the top of the page, and in the account menu.
 */
import { memo, useEffect, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import Preferences from './Preferences';
import Profile from './Profile';

export interface ProfileAndPreferencesProps {
  readonly projectId: string;
}

export interface ProfileAndPreferencesViewProps {
  readonly account: ReactNode;
  readonly preferences: ReactNode;
}

export const ProfileAndPreferences = memo(function ProfileAndPreferences({ projectId }: ProfileAndPreferencesProps) {
  return <ProfileAndPreferencesView account={<Profile />} preferences={<Preferences projectId={projectId} />} />;
});

/** The two blocks and the `#account` anchor; what goes in each block comes in as an argument. */
export function ProfileAndPreferencesView({ account, preferences }: ProfileAndPreferencesViewProps) {
  // `#account` scrolls to the block once the page has drawn it.
  useEffect(() => {
    if (window.location.hash.replace(/^#/, '') === 'account') {
      document.getElementById('account')?.scrollIntoView?.({ block: 'start' });
    }
  }, []);

  return (
    <Box sx={rootSx}>
      <Box component="section" id="account" aria-labelledby="account-heading" sx={sectionSx}>
        <Typography id="account-heading" component="h2" variant="headingSmall" sx={headingSx}>
          {t('pages.settings.profileAndPreferences.account', 'Account')}
        </Typography>
        {account}
      </Box>
      <Box component="section" aria-labelledby="preferences-heading" sx={sectionSx}>
        <Typography id="preferences-heading" component="h2" variant="headingSmall" sx={headingSx}>
          {t('pages.settings.profileAndPreferences.preferences', 'Preferences')}
        </Typography>
        {preferences}
      </Box>
    </Box>
  );
}

const rootSx: SxProps<Theme> = { height: '100%', minHeight: 0, overflowY: 'auto' };

const sectionSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', alignItems: 'center' };

const headingSx: SxProps<Theme> = (theme) => ({
  alignSelf: 'stretch',
  boxSizing: 'border-box',
  width: '100%',
  maxWidth: '50rem',
  margin: '1.5rem auto 0',
  padding: '0 1.5rem',
  color: theme.vars.palette.text.secondary,
});
