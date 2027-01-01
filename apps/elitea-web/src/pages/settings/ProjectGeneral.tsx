/**
 * Settings › General — the PROJECT section's first tab and the tab
 * `/settings` itself opens on.
 *
 * Ported from `EliteaUI/src/[fsd]/features/settings/ui/project-general/
 * ProjectGeneralContent.jsx`. This app had no General tab at all: the
 * reference's first PROJECT row, and its `DEFAULT_TAB`, simply did not
 * exist here. Two of its three sections had been grafted onto other tabs
 * instead — the project identity row onto Project Context, the AI
 * configuration summary onto AI Providers' "OpenAI Template" — and the third
 * (Agent & Pipeline Builder) was absent from the app entirely.
 *
 * Accordions, all expanded, all left-chevron, in this order:
 *   GENERAL                   — avatar, name, teammate count
 *   CONNECTION                — how to call this project: the OpenAI base URL,
 *                               server URL and project id, with call samples
 *                               (anchor `connection`; `ProjectConnectionPanel`)
 *   DEFAULT MODULES           — per module, a Chats and an Agents switch: the
 *                               modules a new chat or agent starts with
 *                               (#3716, #3717; `./DefaultModules`). As in v1,
 *                               Agent & Pipeline Builder is one of its rows,
 *                               not a section of its own
 *   CHAT TEMPLATES            — up to five saved sets of participants; the
 *                               default one is what a new chat starts with
 *                               (#4237, `@/features/chat-templates`)
 *   SEND TO CLOUD             — the project's cloud executor on/off (ADR-0034
 *                               decision 11); not in the reference, which had
 *                               no cloud executor
 *   SECURITY SIGNAL EXCERPTS  — the project's excerpt switch of the security
 *                               signal export (ADR-0058 decision 7); for the
 *                               project admin only, because both of its
 *                               routes need models.project_settings.edit
 *   SIEM EXPORT               — the project's own export sinks (ADR-0058
 *                               section 6, E4.13b); for the project admin,
 *                               and only while the platform allows project
 *                               sinks (`./ProjectSiemExport`)
 *
 * The measured column on a live deployment is 750px wide inside a 24px
 * gutter with 24px between panels, which is `body`'s `46.875rem` /
 * `1rem 1.5rem` / `2.375rem` bottom / `1.5rem` gap below — the reference's
 * own numbers.
 */
import { memo, useCallback, useEffect } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { isPersonalProjectName, useUpdateProjectInfoMutation } from '@/entities/project';
import { MonitoringConsentCard } from '@/features/agent-monitoring';
import { ChatTemplatesSection } from '@/features/chat-templates';
import { ProjectChatDiscoverySection } from '@/features/chat-discovery-switch';
import { ProjectCloudExecutorSection } from '@/features/cloud-executor-switch';
import { ProjectExcerptSection } from '@/features/excerpt-switch';
import { aiConfigurationFeature, projectContextFeature, type SelectedProjectIcon } from '@/features/settings';
import { AccordionConstants } from '@/shared/lib/constants';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { t } from '@/shared/i18n';
import { BasicAccordion } from '@/shared/ui/BasicAccordion';
import { DrawerPageHeader } from '@/shared/ui/settings/DrawerPageHeader';
import { usePermissionSet } from '@/widgets/sidebar';

import { DefaultModules } from './DefaultModules';
import { ProjectSiemExport } from './ProjectSiemExport';

const { ProjectParamsHeader } = projectContextFeature;
const { ProjectConnectionPanel } = aiConfigurationFeature;

/** Scrolls to `id` when the address carries `#id`. The page opens once per visit, so this reads the address once. */
function scrollToHash(id: string): void {
  if (window.location.hash.replace(/^#/, '') !== id) return;
  document.getElementById(id)?.scrollIntoView?.({ block: 'start' });
}

export interface ProjectGeneralProps {
  readonly projectId: string;
  readonly projectName: string;
}

export const ProjectGeneral = memo(function ProjectGeneral({
  projectId,
  projectName,
}: ProjectGeneralProps) {
  const permissionSet = usePermissionSet(projectId);
  /*
   * The project identity (name, icon) is the project ADMIN's (#6789). The
   * server gates `project_info` and `project_icon` writes on
   * `models.project_settings.edit`, which only the admin role holds. In a
   * personal project the owner is often an `editor`, and the server accepts
   * `models.project_context.edit` there, so this mirrors that exception.
   */
  const canEditProject =
    permissionSet.has(PERMISSIONS.projectSettings.edit) ||
    (isPersonalProjectName(projectName) && permissionSet.has(PERMISSIONS.projectContext.edit));
  /*
   * The Default Modules switches write the caller's OWN profile, not the
   * project, so they keep the reference's `projectContext.edit` gate.
   */
  const canEditModules = permissionSet.has(PERMISSIONS.projectContext.edit);
  /*
   * Send to cloud is the project ADMIN's, with no personal-project
   * exception: the server gates its write on `models.project_settings.edit`
   * alone, the same rule the `cloud_executor` configuration rows follow.
   * The security signal excerpt switch uses the same permission for its read
   * and its write, so its section is shown to the project admin only.
   */
  const canEditCloudExecutor = permissionSet.has(PERMISSIONS.projectSettings.edit);

  /*
   * The agreement to evaluate agents from chat history (ADR-0040 Amendment
   * 1, issue 4129) is shown to whoever may read the monitoring list; the
   * server lets only the project admin change it.
   */
  const canSeeMonitoring = permissionSet.has(PERMISSIONS.monitoring.read);

  const updateProjectInfo = useUpdateProjectInfoMutation(projectId);

  /*
   * `#connection` (AI Providers links here) scrolls to the connection block.
   * The section is open from the first render, so the element exists as soon
   * as this page has drawn.
   */
  useEffect(() => {
    scrollToHash('connection');
  }, []);

  /*
   * The project icon moved here WITH its writer. `ProjectContext.tsx` used to
   * own this mutation because it owned the header; leaving the mutation
   * behind would have shipped a header whose edit button opens a dialog that
   * saves nothing.
   *
   * The `url` travels with the `name`. Sending the name alone stores an
   * `icon_meta` the header cannot draw — it renders `icon_meta.url` and has
   * no way to resolve a name into an image.
   */
  const handleIconChange = useCallback(
    (icon: SelectedProjectIcon | null) => {
      updateProjectInfo.mutate(icon ? { name: icon.name, url: icon.url ?? null } : null);
    },
    [updateProjectInfo],
  );

  return (
    /* NO `DrawerPage` WRAPPER. The reference's root is the centring flex
     * column itself (`ProjectGeneralContent.jsx`'s `root`: `alignItems:
     * center`), with the header and body as its direct children. Wrapping
     * them in `DrawerPage` — a full-width box — defeats that: the wrapper
     * fills the column, so centring it moves nothing and the 750px body sits
     * flush left. Measured on the live page the body is centred in the
     * settings pane (x=843 of 436..2000); with the wrapper this app drew it
     * at x=460. */
    <Box sx={rootSx} data-testid="project-general-body">
      <DrawerPageHeader title={t('settings.projectGeneral.title', 'General')} showBorder />
      <Box sx={bodySx}>
        <BasicAccordion
          data-testid="project-general-section"
          showMode={AccordionConstants.AccordionShowMode.LeftMode}
          defaultExpanded
          slotSx={{ details: detailsSx }}
          items={[
            {
              title: t('settings.projectGeneral.general', 'General'),
              content: (
                <ProjectParamsHeader
                  projectId={projectId}
                  projectName={projectName}
                  canEdit={canEditProject}
                  onIconChange={handleIconChange}
                />
              ),
            },
          ]}
        />
        <BasicAccordion
          data-testid="connection-section"
          showMode={AccordionConstants.AccordionShowMode.LeftMode}
          defaultExpanded
          slotSx={{ details: detailsSx }}
          items={[
            {
              title: t('settings.projectGeneral.connection', 'Connection'),
              // In a narrow pane the address row and the code sample scroll sideways instead of being cut off.
              content: (
                <Box sx={{ minWidth: 0, overflowX: 'auto' }}>
                  <ProjectConnectionPanel projectId={projectId} />
                </Box>
              ),
            },
          ]}
        />
        <BasicAccordion
          data-testid="default-modules-section"
          showMode={AccordionConstants.AccordionShowMode.LeftMode}
          defaultExpanded
          slotSx={{ details: detailsSx }}
          items={[
            {
              title: t('settings.projectGeneral.defaultModules.section', 'Default Modules'),
              content: <DefaultModules canEdit={canEditModules} projectId={projectId} />,
            },
          ]}
        />
        <BasicAccordion
          data-testid="chat-templates-section"
          showMode={AccordionConstants.AccordionShowMode.LeftMode}
          defaultExpanded
          slotSx={{ details: detailsSx }}
          items={[
            {
              title: t('chatTemplates.section', 'Chat templates'),
              content: <ChatTemplatesSection projectId={projectId} canEdit={canEditProject} />,
            },
          ]}
        />
        <BasicAccordion
          data-testid="cloud-executor-section"
          showMode={AccordionConstants.AccordionShowMode.LeftMode}
          defaultExpanded
          slotSx={{ details: detailsSx }}
          items={[
            {
              title: t('features.cloudExecutorSwitch.project.section', 'Send to cloud (cloud executor)'),
              content: <ProjectCloudExecutorSection projectId={projectId} canEdit={canEditCloudExecutor} />,
            },
          ]}
        />
        <BasicAccordion
          data-testid="chat-discovery-section"
          showMode={AccordionConstants.AccordionShowMode.LeftMode}
          defaultExpanded
          slotSx={{ details: detailsSx }}
          items={[
            {
              title: t('features.chatDiscoverySwitch.section', 'Auto-discovery in chats'),
              content: <ProjectChatDiscoverySection projectId={projectId} canEdit={canEditCloudExecutor} />,
            },
          ]}
        />
        {canEditCloudExecutor ? (
          <BasicAccordion
            data-testid="excerpt-section"
            showMode={AccordionConstants.AccordionShowMode.LeftMode}
            defaultExpanded
            slotSx={{ details: detailsSx }}
            items={[
              {
                title: t('features.excerptSwitch.section', 'Security signal excerpts'),
                content: <ProjectExcerptSection projectId={projectId} />,
              },
            ]}
          />
        ) : null}
        {canSeeMonitoring ? (
          <BasicAccordion
            data-testid="monitoring-consent-section"
            showMode={AccordionConstants.AccordionShowMode.LeftMode}
            defaultExpanded
            slotSx={{ details: detailsSx }}
            items={[
              {
                title: t('features.agentMonitoring.consent.section', 'Agent monitoring'),
                content: <MonitoringConsentCard projectId={projectId} />,
              },
            ]}
          />
        ) : null}
        <ProjectSiemExport projectId={projectId} canEdit={canEditCloudExecutor} />
      </Box>
    </Box>
  );
});

const rootSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  height: '100%',
  alignItems: 'center',
};

const bodySx: SxProps<Theme> = {
  flex: 1,
  overflow: 'auto',
  minHeight: 0,
  padding: '1rem 1.5rem',
  paddingBottom: '2.375rem',
  display: 'flex',
  flexDirection: 'column',
  gap: '1.5rem',
  width: '100%',
  maxWidth: '46.875rem',
};

/* Live page: `MuiAccordionDetails-root` has `padding: 0 0 0 36px` here — the
 * body lines up under the summary's label, not under its chevron. */
const detailsSx: SxProps<Theme> = { padding: '0 0 0 2.25rem' };
