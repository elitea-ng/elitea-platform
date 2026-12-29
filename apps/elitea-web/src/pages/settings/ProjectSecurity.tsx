/**
 * Settings › Security (ADR-0058 decisions 8 and 9, E5.11, issue 2413): the
 * security signals of the selected project, for a member who holds
 * `security.signals.project.view` there (the drawer row's gate,
 * `settingsSections.ts`).
 *
 * The list and its drawer are the console's own components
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
import { shortId } from '@/shared/ui/IdText';
import { DrawerPageHeader } from '@/shared/ui/settings/DrawerPageHeader';
import { useSelectedProjectStore } from '@/widgets/app-shell';
import { parseObjectId, type ProjectId } from '@elitea/client-core/ids';

import { LinkProjectAlert, useLinkProject } from './LinkProject';
import type { LinkProjectState } from './LinkProject';

/** The selected project's id, or undefined when none is selected (nothing is read). */
function selectedProjectId(raw: unknown): ProjectId | undefined {
  return parseObjectId(raw) ?? undefined;
}

function ProjectSignals({ projectId }: { readonly projectId: ProjectId }) {
  const [selected, setSelected] = useState<string | null>(null);
  return <SecuritySignalList projectId={projectId} selectedId={selected} onSelect={setSelected} />;
}

/**
 * A signal's link names its project (`?project_id=`). While that is not the
 * selected project, the list below would be another project's, so it is held
 * back: the person switches (when the project is theirs) or is told it cannot
 * be opened. A malformed id is no link at all.
 */
function LinkNotice({ link }: { readonly link: LinkProjectState }) {
  if (!link.mismatch) return null;
  const { linkProjectName, selectedProjectName, onSwitch, onDismiss } = link.notice;
  // Until the project list is read, the page cannot tell "not yours" from "not loaded yet".
  if (onSwitch === null && !link.projectsKnown) return null;
  return (
    <LinkProjectAlert
      message={
        onSwitch === null
          ? t('pages.settings.security.link.unavailable', 'This link is for {{linkProject}}, which you cannot open.', { linkProject: linkProjectName })
          : t(
              'pages.settings.security.link.mismatch',
              'This link is for {{linkProject}}, but {{selectedProject}} is selected. Switch to {{linkProject}} to see its signals.',
              { linkProject: linkProjectName, selectedProject: selectedProjectName },
            )
      }
      switchLabel={t('pages.settings.security.link.switch', 'Switch to {{project}}', { project: linkProjectName })}
      dismissLabel={t('pages.settings.security.link.dismiss', 'Show the selected project')}
      onSwitch={onSwitch}
      onDismiss={onDismiss}
    />
  );
}

export const ProjectSecurityContent = memo(function ProjectSecurityContent({ linkProjectId }: { readonly linkProjectId?: string | undefined }) {
  const projectId = selectedProjectId(useSelectedProjectStore((s) => s.project?.id));
  const linkId = parseObjectId(linkProjectId) ?? '';
  const link = useLinkProject(linkId, (id) => t('pages.settings.security.link.unknownProject', 'project {{id}}', { id: shortId(id) }));
  const held = link.mismatch;
  return (
    <Paper elevation={0} sx={styles.root}>
      <DrawerPageHeader title={t('pages.settings.security.title', 'Security')} />
      <Box sx={styles.content} data-testid="settings-security" data-project-id={projectId ?? ''}>
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {t(
            'pages.settings.security.description',
            "The security signals of this project: blocked prompt attacks, refused calls and other findings, as the platform recorded them. Only this project's signals are shown. Reviewing them is done by the security team in the console.",
          )}
        </Typography>
        <LinkNotice link={link} />
        {projectId === undefined || held ? null : <ProjectSignals key={projectId} projectId={projectId} />}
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
