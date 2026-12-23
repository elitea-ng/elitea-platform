/**
 * Settings › Monitoring (ADR-0040 Amendment 1, issue 4129): the selected
 * project's watched agents. The feature owns the body; this file is the
 * drawer page's frame.
 */
import { memo } from 'react';

import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { MonitoringPanel } from '@/features/agent-monitoring';
import { t } from '@/shared/i18n';
import { DrawerPageHeader } from '@/shared/ui/settings/DrawerPageHeader';
import { useSelectedProjectStore } from '@/widgets/app-shell';

export const MonitoringContent = memo(function MonitoringContent() {
  const projectId = String(useSelectedProjectStore((s) => s.project?.id ?? ''));
  return (
    <Paper elevation={0} sx={styles.root}>
      <DrawerPageHeader title={t('pages.settings.monitoring.title', 'Monitoring')} />
      <Box sx={styles.content} data-testid="settings-monitoring">
        <Typography variant="bodySmall" color="role.textMuted">
          {t(
            'pages.settings.monitoring.description',
            'Choose the agents this project watches and see how each one stands. Scoring from real chats needs the project\'s agreement in Settings > General and is off until a project admin gives it.',
          )}
        </Typography>
        {projectId === '' ? null : <MonitoringPanel projectId={projectId} />}
      </Box>
    </Paper>
  );
});

const styles: Record<string, SxProps<Theme>> = {
  root: {
    display: 'flex',
    flexDirection: 'column',
    height: '100%',
    overflow: 'hidden',
    borderRadius: 'var(--el-shape-radiusSm, 0px)',
  },
  content: {
    display: 'flex',
    flexDirection: 'column',
    gap: 2,
    flex: 1,
    minHeight: 0,
    px: 3, pb: 3,
    overflow: 'auto',
  },
};
