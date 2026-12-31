import type { ReactNode } from 'react';
import { useCallback, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { useNavigate } from '@tanstack/react-router';

import { EntityLifecycleControls } from '@/features/agent-lifecycle';
import {
  DeleteApplicationButton,
  ExportApplicationButton,
  applicationServerErrorMessage,
  useApplicationsStore,
} from '@/features/agents';
import { StopAgentButton } from '@/features/kill-switch';

import { ChatWithAgentButton } from './ChatWithAgentButton';
import { PersonalAgentCopyButton } from './PersonalAgentCopyButton';
import { useForkTargetProjects } from '../lib/useForkTargetProjects';
import { useComparePublicAction } from '../lib/useComparePublicAction';
import type { ApplicationDetail, ApplicationVersionDetail } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { useApplicationPermissionState } from '@/shared/lib/applicationEditAccess';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { disarmUnsavedChangesNavBlocker } from '@/widgets/app-shell';

/**
 * The agent editor's entity-level actions — export and delete — mounted next
 * to the save bar, where the baseline puts them
 * (`apps/elitea-ui/src/[fsd]/entities/application-tab-bar/ui/
 * ApplicationControls.jsx`, which renders `ExportApplicationButton` and
 * `DeleteApplicationButton` side by side for the agent's own page).
 *
 * #307 — both components were fully ported and fully tested with ZERO
 * importers; this is the mount point they were missing. Split into its own
 * file rather than inlined into `EditApplication.tsx` because that page is
 * at its §3.5 400-line/complexity-12 budget (the same reason every other
 * hook of that page lives in `./lib/`).
 *
 * Not rendered on the public project (`EditApplication`'s `showActions`):
 * the baseline's `ApplicationControls` sits inside the block
 * `ApplicationTabBar.jsx:65` hides for `ViewMode.Public`. It IS rendered for
 * a Viewer of a team project (issue 3509), because Chat, Export and the menu
 * are theirs to use. Every write in this row therefore gates itself on its
 * own permission: Delete on `models.applications.application.delete`, and the
 * menu's items in `EntityLifecycleControls`. A new write added here needs its
 * own gate too.
 */
export interface EditApplicationActionsProps {
  /** The agent's id, as the route carries it. `undefined` while the route param is unparseable — the actions then render disabled rather than acting on a wrong id. */
  readonly applicationId: string | undefined;
  readonly detail: ApplicationDetail | undefined;
  /** Currently-open version — export follows exactly this one version (`ExportApplicationButton`'s own contract), and the Chat button pins the conversation's participant to it. */
  readonly activeVersion: ApplicationVersionDetail | undefined;
  /** The list tab to return to once the agent is gone. */
  readonly tab: string | undefined;
  /** The selected project — the Chat button creates its conversation there. */
  readonly projectId: string | undefined;
}

/*
 * The `?.`/`??` unwrapping below deliberately lives HERE rather than at the
 * `<EditApplicationActions .../>` call site: `EditApplication` sits at the
 * §3.5 cyclomatic-complexity budget (12) exactly, and three optional-chain
 * props passed inline took it to 15.
 */
export function EditApplicationActions({
  applicationId,
  detail,
  activeVersion,
  tab,
  projectId,
}: EditApplicationActionsProps): ReactNode {
  const name = detail?.name;
  const currentVersionId = activeVersion?.id;
  const listTab = tab ?? 'latest';
  const navigate = useNavigate();
  const forkTargets = useForkTargetProjects(projectId);
  const openCompareVersions = useApplicationsStore((state) => state.setCompareVersionsOpen);
  // #1997 — the version bar's compare modal, offered from the ⋮ menu too; same
  // two-version gate as `CompareVersionsButton`.
  const canCompare = hasTwoVersions(detail);
  const comparePublic = useComparePublicAction(projectId, applicationId, detail);
  const [error, setError] = useState<string | undefined>(undefined);
  const [notice, setNotice] = useState<string | undefined>(undefined);
  const canDelete = useApplicationPermissionState(projectId, PERMISSIONS.applications.delete).allowed;

  const handleDeleted = useCallback(() => {
    // The agent no longer exists, so the edits still in the form are moot —
    // without this, the nav guard `EditApplication` arms from its own dirty
    // state would prompt "you have unsaved changes" on the way out of a
    // page whose subject was just deleted (#133's own disarm contract, same
    // call `CreateApplication`'s Cancel makes).
    disarmUnsavedChangesNavBlocker();
    void navigate({ to: '/agents/$tab', params: { tab: listTab } });
  }, [navigate, listTab]);

  const handleDeleteError = useCallback(
    () => setError(t('pages.agents.editApplication.deleteError', 'Failed to delete this agent.')),
    [],
  );
  const handleExportError = useCallback(
    () => setError(t('pages.agents.editApplication.exportError', 'Failed to export this agent.')),
    [],
  );
  const handleChatError = useCallback(
    // The server's own refusal when it gave one (an agent or pipeline whose
    // attachments break the composition rule, FU-244), else the generic text.
    (error?: unknown) =>
      setError(
        applicationServerErrorMessage(
          error,
          t('pages.agents.editApplication.chatError', 'Failed to open a chat with this agent.'),
        ),
      ),
    [],
  );

  return (
    <Box sx={wrapperSx}>
      <ActionMessages error={error} notice={notice} />
      <ChatWithAgentButton
        projectId={projectId}
        applicationId={applicationId}
        name={name}
        activeVersion={activeVersion}
        onError={handleChatError}
      />
      <ExportApplicationButton
        applicationId={applicationId}
        name={name}
        currentVersionId={currentVersionId}
        onError={handleExportError}
      />
      {/* ADR-0050 decision 1: a personal agent's independent copy in a team project. */}
      <PersonalAgentCopyButton
        projectId={projectId}
        applicationId={applicationId}
        name={name}
        projects={forkTargets}
        onNotice={setNotice}
      />
      {/* ADR-0041 decision 1: the project admin's kill switch for this agent. */}
      <StopAgentButton projectId={projectId} applicationId={applicationId} onError={setError} />
      {canDelete && (
        <DeleteApplicationButton
          applicationId={applicationId ?? ''}
          name={name}
          disabled={applicationId === undefined}
          onDeleted={handleDeleted}
          onError={handleDeleteError}
        />
      )}
      {/*
       * #120 / validation-matrix gaps 10 and 12 — Publish, Unpublish, Share
       * and Fork. Every one of those routes was generated months ago and had
       * no caller at all (`endpoints.manifest.json` recorded `"usedBy": []`
       * for publish, unpublish, publish_validate and fork), which is why the
       * Published/Moderation tabs on the list page could never fill and ELITEA
       * Catalog stayed permanently empty.
       */}
      <EntityLifecycleControls
        entity="agents"
        projectId={projectId}
        projects={forkTargets}
        entityId={applicationId}
        entityName={name ?? ''}
        tab={tab}
        activeVersionId={currentVersionId}
        activeVersionStatus={activeVersion?.status}
        activeVersionNotes={activeVersion?.notes}
        {...(canCompare ? { onCompareVersions: () => openCompareVersions(true) } : {})}
        {...(comparePublic === undefined ? {} : { entityActions: comparePublic })}
      />
    </Box>
  );
}

function ActionMessages({
  error,
  notice,
}: {
  readonly error: string | undefined;
  readonly notice: string | undefined;
}): ReactNode {
  return (
    <>
      {error !== undefined && (
        <Typography role="alert" variant="bodySmall">
          {error}
        </Typography>
      )}
      {notice !== undefined && (
        <Typography component="output" variant="bodySmall" data-testid="agent-copy-notice">
          {notice}
        </Typography>
      )}
    </>
  );
}

/** Same two-version gate as `CompareVersionsButton`. */
function hasTwoVersions(detail: ApplicationDetail | undefined): boolean {
  return (detail?.versions.length ?? 0) >= 2;
}

const wrapperSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 0.5 };
