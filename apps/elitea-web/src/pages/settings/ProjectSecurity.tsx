/**
 * Settings › Security (ADR-0058 decisions 8 and 9, E5.11, issue 2413): the
 * security signals of the selected project, for a member who holds
 * `security.signals.project.view` there (the drawer row's gate,
 * `settingsSections.ts`).
 *
 * The list and its drawer are the admin console's own components
 * (`SecuritySignalList` of E5.4a, issue 2406) bound to the project through
 * `projectId`: every read goes to the project routes, never a central one,
 * and the server answers only the project's own partition. A platform
 * signal and another project's signals are never asked for. Triage is the
 * console's: here the drawer shows the state only.
 *
 * The open signal is this page's state, so the drawer closes when the
 * project changes.
 */
import { memo, useState } from 'react';

import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { SecuritySignalList } from '@/pages/admin/SecuritySignalList';
import { t } from '@/shared/i18n';
import { DrawerPageHeader } from '@/shared/ui/settings/DrawerPageHeader';
import { useSelectedProjectStore } from '@/widgets/app-shell';
import { type ProjectId, parseObjectId, wireId } from '@elitea/client-core/ids';

/** The selected project's id as a number, or undefined when none is selected (nothing is read). */
function projectNumber(raw: string | number | undefined): number | undefined {
  const id = parseObjectId(raw);
  return id === null ? undefined : wireId(id);
}

function ProjectSignals({ projectId }: { readonly projectId: ProjectId }) {
  const [selected, setSelected] = useState<string | null>(null);
  return <SecuritySignalList projectId={projectId} selectedId={selected} onSelect={setSelected} />;
}

export const ProjectSecurityContent = memo(function ProjectSecurityContent() {
  const projectId = projectNumber(useSelectedProjectStore((s) => s.project?.id));
  return (
    <Paper elevation={0} sx={styles.root}>
      <DrawerPageHeader title={t('pages.settings.security.title', 'Security')} />
      <Box sx={styles.content} data-testid="settings-security" data-project-id={projectId ?? ''}>
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {t(
            'pages.settings.security.description',
            "The security signals of this project: blocked prompt attacks, refused calls and other findings, as the platform recorded them. Only this project's signals are shown. Reviewing them is done by the security team in the admin console.",
          )}
        </Typography>
        {projectId === undefined ? null : <ProjectSignals key={projectId} projectId={projectId} />}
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
    px: 3,
    pb: 3,
    overflow: 'auto',
  },
};
