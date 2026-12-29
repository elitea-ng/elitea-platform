/**
 * Settings: Profile and preferences route (slug `preferences`, which kept its
 * name when Profile was merged in; `/settings/profile` redirects here).
 * The page component is `pages/settings/ProfileAndPreferences.tsx`.
 */
import { createFileRoute } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import type { SxProps, Theme } from '@mui/material/styles';

import { DrawerPageHeader } from '@/shared/ui/settings/DrawerPageHeader';
import { t } from '@/shared/i18n';
import { useSelectedProjectStore } from '@/widgets/app-shell';
import { ProfileAndPreferences } from '@/pages/settings/ProfileAndPreferences';

export const Route = createFileRoute('/_shell/settings/preferences')({
  component: SettingsPreferencesPage,
});

function SettingsPreferencesPage() {
  const projectId = useSelectedProjectStore((s) => s.project?.id ?? '');

  return (
    <Paper elevation={0} sx={styles.root}>
      <DrawerPageHeader
        title={t('routes.settings.profileAndPreferences.title', 'Profile and preferences')}
        showBorder
      />
      <Box sx={styles.content}>
        <ProfileAndPreferences projectId={projectId} />
      </Box>
    </Paper>
  );
}

const styles: Record<string, SxProps<Theme>> = {
  root: {
    display: 'flex',
    flexDirection: 'column',
    height: '100%',
    overflow: 'hidden',
    borderRadius: 'var(--el-shape-radiusSm, 0px)',
  },
  content: {
    flex: 1,
    minHeight: 0,
  },
};
