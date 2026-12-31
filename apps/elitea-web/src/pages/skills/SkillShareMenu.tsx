import type { ReactNode } from 'react';
import { useCallback, useEffect, useRef, useState } from 'react';

import LinkOutlinedIcon from '@mui/icons-material/LinkOutlined';
import Box from '@mui/material/Box';
import SvgIcon from '@mui/material/SvgIcon';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { useParams } from '@tanstack/react-router';

import { buildEntityShareLink, getLifecycleBasename, useForkFlow } from '@/features/agent-lifecycle';
import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { ControlsDropdown, useCopyLinkMenuItem } from '@/shared/ui/ControlsDropdown';
import { ForkIcon } from '@/shared/ui/icons/fork-icon';
import { usePermissionSet } from '@/widgets/sidebar';

import { useSelectedProjectId } from './lib/useSelectedProjectId';
import { useForkTargetProjects } from './lib/useForkTargetProjects';

/** As long as the toolkits' "Copied!" label: a confirmation, not a status that outlives the action. */
const NOTICE_DURATION_MS = 2500;

interface SkillRouteParams {
  readonly tab?: string;
  readonly skillId?: string;
  /** The id of the version the page shows; absent for the default version. */
  readonly version?: string;
}

/**
 * The skill page's link actions (issue 3399): the `⋮` menu beside the toolbar.
 *
 * v1 has Share in the skill page's VERSION and SKILL menus; this app had
 * neither on skills while agents had Share and toolkits had Copy link. Both
 * are here, each built from the code its own page already uses, so the three
 * pages share one behaviour rather than three:
 *
 *  - **Share skill link** is the agent editor's Share
 *    (`features/agent-lifecycle`'s `buildEntityShareLink`): a link to the
 *    skill itself, `/{projectId}/skills/{tab}/{skillId}`, with no version, so
 *    it opens the skill's default version. It says so with the same notice.
 *  - **Copy link** is the toolkit page's (`useCopyLinkMenuItem`): the page the
 *    reader is on, so a selected version stays in the link.
 *
 * Both links name the skill's project (#2148), so a member who has another
 * project selected opens the same skill. Neither calls the server: a link is
 * not a grant, and the reader still needs access to the project.
 *
 * **Fork** (#4957) copies the version on screen into another project, in the one
 * Fork dialog the agent and pipeline editors use. It is offered to a caller who
 * holds the fork permission; the dialog lists only the projects where the caller
 * can create agents and skills, never this one, and the server asks for the
 * create permissions again.
 */
export function SkillShareMenu({ skillName }: { readonly skillName: string }): ReactNode {
  const params = useParams({ strict: false }) as SkillRouteParams;
  const projectId = useSelectedProjectId();
  const copyLink = useCopyLinkMenuItem(projectId);
  const canFork = usePermissionSet(projectId).has(PERMISSIONS.applications.fork);
  const fork = useForkFlow({
    kind: 'skill',
    projectId,
    entityId: params.skillId,
    entityName: skillName,
    versionId: params.version,
    projects: useForkTargetProjects(projectId),
    link: 'skills',
  });
  const [notice, setNotice] = useState<string>();
  const timeoutRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  useEffect(() => () => clearTimeout(timeoutRef.current), []);
  // The notice is about the skill it was given for: another skill's page
  // (the route keeps this header mounted) starts without one.
  useEffect(() => {
    clearTimeout(timeoutRef.current);
    setNotice(undefined);
  }, [params.skillId, params.tab]);

  const shareSkill = useCallback(() => {
    if (params.skillId === undefined) return;
    const skillId = params.skillId;
    void handleCopy(
      buildEntityShareLink({
        origin: window.location.origin,
        basename: getLifecycleBasename(),
        ...(projectId === undefined ? {} : { projectId }),
        entity: 'skills',
        tab: params.tab ?? 'all',
        entityId: skillId,
        name: skillName,
      }),
    ).then(() => {
      setNotice(t('skills.edit.linkCopied', 'The link has been copied to the clipboard.'));
      clearTimeout(timeoutRef.current);
      timeoutRef.current = setTimeout(() => setNotice(undefined), NOTICE_DURATION_MS);
    });
  }, [params.skillId, params.tab, projectId, skillName]);

  return (
    <Box sx={wrapperSx}>
      {notice !== undefined && (
        <Typography
          component="output"
          variant="bodySmall"
          data-testid="skill-share-notice"
        >
          {notice}
        </Typography>
      )}
      <ControlsDropdown
        id="skill-share-menu"
        triggerAriaLabel={t('skills.edit.moreActions', 'More actions')}
        disabled={params.skillId === undefined}
        items={[
          {
            key: 'share-skill',
            label: t('skills.edit.shareSkillLink', 'Share skill link'),
            icon: <LinkOutlinedIcon fontSize="small" />,
            onClick: shareSkill,
          },
          ...(canFork
            ? [
                {
                  key: 'fork-skill',
                  label: t('features.agentLifecycle.menu.fork', 'Fork'),
                  icon: <SvgIcon component={ForkIcon} inheritViewBox fontSize="small" />,
                  onClick: fork.start,
                },
              ]
            : []),
          ...copyLink,
        ]}
      />
      {fork.dialog}
    </Box>
  );
}

const wrapperSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1 };
