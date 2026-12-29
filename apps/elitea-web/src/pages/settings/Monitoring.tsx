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

import { useNavigate } from '@tanstack/react-router';

import { MonitoringPanel } from '@/features/agent-monitoring';
import { t } from '@/shared/i18n';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { DrawerPageHeader } from '@/shared/ui/settings/DrawerPageHeader';
import { useSelectedProjectStore } from '@/widgets/app-shell';
import { usePermissionSet } from '@/widgets/sidebar';

export const MonitoringContent = memo(function MonitoringContent() {
  const projectId = String(useSelectedProjectStore((s) => s.project?.id ?? ''));
  const navigate = useNavigate();
  const permissions = usePermissionSet(projectId);
  return (
    <Paper elevation={0} sx={styles.root}>
      <DrawerPageHeader title={t('pages.settings.monitoring.title', 'Agent monitoring')} />
      <Box sx={styles.content} data-testid="settings-monitoring">
        <Typography variant="bodySmall" color="role.textMuted">
          {t(
            'pages.settings.monitoring.description',
            'Choose the agents this project watches and see how each one stands. Scoring from real chats needs the project\'s agreement in Settings > General and is off until a project admin gives it.',
          )}
        </Typography>
        {projectId === '' ? null : (
          <MonitoringPanel
            projectId={projectId}
            canReadTurns={permissions.has(PERMISSIONS.monitoring.analyze)}
            onEvaluateVersion={
              permissions.has(PERMISSIONS.evaluation.runCreate)
                ? (id, versionId) =>
                    void navigate({
                      to: '/agents/$tab/$agentId/$version',
                      params: { tab: 'all', agentId: String(id), version: versionId },
                      search: { evaluation_view: 'runs' },
                    })
                : undefined
            }
            onOpenAgent={(id) => void navigate({ to: '/agents/$tab/$agentId', params: { tab: 'all', agentId: String(id) } })}
          />
        )}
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
    px: 3, py: 3,
    overflow: 'auto',
  },
};
