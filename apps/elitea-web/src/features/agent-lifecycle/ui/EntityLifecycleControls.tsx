import type { ReactNode } from 'react';
import { useCallback, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { handleCopy } from '@/shared/lib/clipboard';
import { t } from '@/shared/i18n';

import { useAgentRegistry } from '../api/governanceApi';
import { isChangeRequestRequired } from '../lib/governanceRefusal';
import { buildEntityShareLink, getLifecycleBasename, type LifecycleEntity } from '../lib/shareLink';
import { lifecycleErrorMessage, useEntityLifecycle } from '../model/useEntityLifecycle';
import { useAgentPublishPolicy, useLifecycleGrants, type AgentPublishPolicy, type LifecycleGrants } from '../model/useLifecycleGates';
import { EntityLifecycleMenu, type PublishMenuActions } from './EntityLifecycleMenu';
import { ForkEntityDialog, type ForkTargetProject } from './ForkEntityDialog';
import { GovernanceDialog } from './GovernanceDialog';
import { tierNeedsChangeRequest } from './governanceLabels';
import { PublishVersionDialog } from './PublishVersionDialog';
import { ReleaseHistoryDialog } from './ReleaseHistoryDialog';
import { RequestPublishDialog } from './RequestPublishDialog';
import { UnpublishVersionDialog } from './UnpublishVersionDialog';

/**
 * The lifecycle controls, mounted on BOTH editors.
 *
 * `projects` is a PROP because the only source of a project list in this app
 * is `useProjectOptions`, which lives in `widgets/sidebar` — a layer a
 * `features/` slice may not import (`no-upward-from-features`). The two pages
 * that mount this are above both layers and call the hook themselves; two
 * lines of duplication at the call sites is the price of not putting a widget
 * dependency inside a feature.
 *
 * `entity` is what makes the same component serve agents and pipelines. The
 * one behavioural difference is publish: the server refuses a pipeline with
 * 400 `pipeline_not_publishable`, so the pipeline copy renders no publish and
 * no unpublish item at all rather than a control whose only outcome is a
 * refusal.
 *
 * Publish, Unpublish and Fork are offered only to a caller who holds the
 * route's permission, and Publish is shown disabled with its reason while the
 * platform blocks publishing from this project (issues 3466 and 3553; see
 * `../model/useLifecycleGates.ts`).
 */
export interface EntityLifecycleControlsProps {
  readonly entity: LifecycleEntity;
  readonly projectId: string | undefined;
  /** Fork targets, from the mounting page's `useProjectOptions`. */
  readonly projects: readonly ForkTargetProject[];
  readonly entityId: string | undefined;
  readonly entityName: string;
  /** The list tab the editor was opened from; the share link points back at it. */
  readonly tab: string | undefined;
  /** `application_versions.id`, a STRING on the wire ("Numeric id serialized as string"). */
  readonly activeVersionId: string | undefined;
  /** `application_versions.status` of the open version. */
  readonly activeVersionStatus: string | undefined;
  /** The open version's Editor notes (`meta.notes`); the Fork dialog shows them read-only. */
  readonly activeVersionNotes?: string | undefined;
  /** #1997 — adds "Compare versions" to the menu's VERSION group. The caller owns the comparison modal. */
  readonly onCompareVersions?: () => void;
  /** Adds an Export item to the menu's ENTITY group. Omitted where the editor already carries an Export button. */
  readonly onExport?: () => void;
  /** Adds a Delete item to the menu's ENTITY group. The caller owns the confirmation dialog. */
  readonly onDelete?: () => void;
}

export function EntityLifecycleControls({
  entity,
  projectId,
  projects,
  entityId,
  entityName,
  tab,
  activeVersionId,
  activeVersionStatus,
  activeVersionNotes,
  onExport,
  onDelete,
  onCompareVersions,
}: EntityLifecycleControlsProps): ReactNode {
  const [notice, setNotice] = useState<string>();
  const [error, setError] = useState<string>();
  const [publishOpen, setPublishOpen] = useState(false);
  const [forkOpen, setForkOpen] = useState(false);
  const [historyOpen, setHistoryOpen] = useState(false);
  const [governanceOpen, setGovernanceOpen] = useState(false);
  const [requestOpen, setRequestOpen] = useState(false);
  const [unpublishOpen, setUnpublishOpen] = useState(false);
  const lifecycle = useEntityLifecycle(projectId, entityId);
  // The risk tier decides what Publish opens (ADR-0040 decision 3): low
  // publishes directly, medium and above request approval. An unread tier
  // falls back to the direct wizard, whose 409 change_request_required
  // reopens the request dialog anyway.
  const registry = useAgentRegistry(projectId, numericId(entityId), entity === 'agents');
  const riskTier = registry.data?.risk_tier;
  const grants = useLifecycleGrants(projectId);
  const publishPolicy = useAgentPublishPolicy(projectId);

  const share = useCallback(
    (versionId: number | undefined) => {
      if (entityId === undefined) return;
      const link = buildEntityShareLink({
        origin: window.location.origin,
        basename: getLifecycleBasename(),
        ...(projectId === undefined ? {} : { projectId }),
        entity,
        tab: tab ?? 'all',
        entityId,
        ...(versionId === undefined ? {} : { versionId: String(versionId) }),
        name: entityName,
      });
      void handleCopy(link);
      setError(undefined);
      setNotice(t('features.agentLifecycle.notice.linkCopied', 'The link has been copied to the clipboard.'));
    },
    [entity, entityId, entityName, projectId, tab],
  );

  // One conversion, at this boundary. Every lifecycle route takes the version
  // id as a path integer; an unparseable id disables the whole version group
  // rather than sending `NaN` into a URL.
  const versionId = parseVersionId(activeVersionId);
  const hasVersionActions = entity === 'agents' && versionId !== undefined;
  const isPublished = activeVersionStatus === 'published';

  return (
    <Box sx={wrapperSx}>
      <LifecycleMessages notice={notice} error={error} />
      <EntityLifecycleMenu
        testIdPrefix={entity === 'agents' ? 'agent' : 'pipeline'}
        disabled={entityId === undefined}
        isPublished={isPublished}
        {...(versionId === undefined ? {} : { onShareVersion: () => share(versionId) })}
        onShareEntity={() => share(undefined)}
        {...(entity === 'pipelines' ? { shareEntityLabel: t('features.agentLifecycle.menu.sharePipeline', 'Share pipeline link') } : {})}
        entityActions={entityActionHandlers(onExport, onDelete)}
        {...(onCompareVersions === undefined ? {} : { onCompareVersions })}
        {...releaseHistoryHandler(entity, () => setHistoryOpen(true))}
        {...governanceHandler(entity, () => setGovernanceOpen(true))}
        {...forkHandler(grants.fork, () => {
          setError(undefined);
          setNotice(undefined);
          setForkOpen(true);
        })}
        {...(hasVersionActions
          ? {
              publishActions: publishMenuActions(grants, publishPolicy, {
                publish: () => {
                  setError(undefined);
                  setNotice(undefined);
                  lifecycle.validate.reset();
                  lifecycle.publish.reset();
                  (tierNeedsChangeRequest(riskTier) ? setRequestOpen : setPublishOpen)(true);
                },
                unpublish: () => {
                  setError(undefined);
                  setNotice(undefined);
                  setUnpublishOpen(true);
                },
              }),
            }
          : {})}
      />
      <PublishVersionDialog
        open={publishOpen}
        validation={lifecycle.validate.data}
        isValidating={lifecycle.validate.isPending}
        isPublishing={lifecycle.publish.isPending}
        error={firstErrorMessage(lifecycle.validate.error, lifecycle.publish.error)}
        onClose={() => setPublishOpen(false)}
        onValidate={(versionName, category) => {
          if (versionId === undefined) return;
          lifecycle.validate.mutate({ versionId, versionName, category });
        }}
        onPublish={(versionName, category, validationToken, releaseNotes) => {
          if (versionId === undefined) return;
          lifecycle.publish.mutate(
            { versionId, versionName, category, validationToken, releaseNotes },
            {
              onSuccess: (outcome) => {
                setPublishOpen(false);
                // The catalogue ids are the proof the entry reached ELITEA
                // Catalog and not only the Published tab. Saying "published"
                // without them would repeat the split this release closed.
                setNotice(
                  outcome.catalogVersionId === undefined
                    ? t('features.agentLifecycle.notice.published', 'This version is published.')
                    : t(
                        'features.agentLifecycle.notice.publishedToCatalog',
                        'This version is published to the Catalog.',
                      ),
                );
              },
              onError: (cause) => {
                // The tier was raised, or read as low, after the menu
                // opened: the same request dialog, not a raw 409.
                if (!isChangeRequestRequired(cause)) {
                  setError(lifecycleErrorMessage(cause));
                  return;
                }
                setPublishOpen(false);
                void registry.refetch();
                setRequestOpen(true);
              },
            },
          );
        }}
      />
      <UnpublishVersionDialog
        open={unpublishOpen}
        entityName={entityName}
        isUnpublishing={lifecycle.unpublish.isPending}
        onClose={() => setUnpublishOpen(false)}
        onConfirm={() => {
          if (versionId === undefined) return;
          // The dialog stays open, its Confirm disabled, until the server answers.
          lifecycle.unpublish.mutate(versionId, {
            onSuccess: () =>
              setNotice(t('features.agentLifecycle.notice.unpublished', 'This version is no longer published.')),
            onError: (cause) => setError(lifecycleErrorMessage(cause)),
            onSettled: () => setUnpublishOpen(false),
          });
        }}
      />
      <RequestPublishDialog
        open={requestOpen}
        projectId={projectId}
        applicationId={numericId(entityId)}
        versionId={versionId}
        riskTier={riskTier}
        onClose={() => setRequestOpen(false)}
      />
      <GovernanceDialog
        open={governanceOpen}
        projectId={projectId}
        applicationId={numericId(entityId)}
        onClose={() => setGovernanceOpen(false)}
      />
      <ReleaseHistoryDialog
        open={historyOpen}
        projectId={projectId}
        applicationId={numericId(entityId)}
        versionId={versionId}
        onClose={() => setHistoryOpen(false)}
      />
      <ForkEntityDialog
        open={forkOpen}
        entityName={entityName}
        entityType={entity === 'agents' ? 'agent' : 'pipeline'}
        notes={activeVersionNotes}
        projects={projects}
        defaultProjectId={projectId}
        isForking={lifecycle.fork.isPending}
        error={firstErrorMessage(lifecycle.fork.error, null)}
        onClose={() => setForkOpen(false)}
        onFork={(targetProjectId) => {
          if (entityId === undefined) return;
          lifecycle.fork.mutate(
            { entityId: Number(entityId), targetProjectId, versionId },
            {
              onSuccess: (outcome) => {
                setForkOpen(false);
                // 207 means SOME of it forked. Reporting that as a plain
                // success hides the errors channel the server just sent.
                setNotice(
                  outcome.status === 207
                    ? t(
                        'features.agentLifecycle.notice.forkedPartly',
                        'The copy was created, but part of it was not copied.',
                      )
                    : t('features.agentLifecycle.notice.forked', 'A copy was created in the chosen project.'),
                );
              },
              onError: (cause) => setError(lifecycleErrorMessage(cause)),
            },
          );
        }}
      />
    </Box>
  );
}

/**
 * Publish and Unpublish, each only with its permission (issue 3466). While the
 * platform blocks publishing from this project, Publish carries the reason and
 * no handler, so the wizard cannot open (issue 3553); while the policy is
 * still loading it is disabled without a reason. Unpublish stays, as the
 * server's guardrail covers publishing only.
 */
function publishMenuActions(
  grants: LifecycleGrants,
  policy: AgentPublishPolicy,
  open: { readonly publish: () => void; readonly unpublish: () => void },
): PublishMenuActions {
  const unpublish = grants.unpublish ? { onUnpublish: open.unpublish } : {};
  if (!grants.publish) return unpublish;
  // The policy has not answered yet: Publish is shown disabled, with no reason to state.
  if (policy === 'pending') return { ...unpublish, publishPending: true };
  if (policy === 'blocked') {
    return {
      ...unpublish,
      publishBlockedReason: t(
        'features.agentLifecycle.publish.blockedByPolicy',
        'Publishing is blocked on this deployment for this project. An administrator can change that on Features, under Agent Publishing.',
      ),
    };
  }
  return { ...unpublish, onPublish: open.publish };
}

/**
 * The two optional ENTITY-group handlers, as one spreadable object.
 *
 * Lives outside the component for the §3.5 cyclomatic-complexity budget (12),
 * which two inline `undefined` checks take the component past — the same
 * reason `pages/agents/ui/EditApplicationActions.tsx` moved its own optional
 * unwrapping out of its call site.
 */
function entityActionHandlers(
  onExport: (() => void) | undefined,
  onDelete: (() => void) | undefined,
): { onExport?: () => void; onDelete?: () => void } {
  return {
    ...(onExport === undefined ? {} : { onExport }),
    ...(onDelete === undefined ? {} : { onDelete }),
  };
}

/** Fork, only for a caller who holds `models.applications.fork.post` (issue 3466). */
function forkHandler(granted: boolean, open: () => void): { onFork?: () => void } {
  return granted ? { onFork: open } : {};
}

/** Release history exists for agents only: a pipeline is never published. */
function releaseHistoryHandler(entity: LifecycleEntity, open: () => void): { onReleaseHistory?: () => void } {
  return entity === 'agents' ? { onReleaseHistory: open } : {};
}

/** Governance exists for agents only, like release history. */
function governanceHandler(entity: LifecycleEntity, open: () => void): { onGovernance?: () => void } {
  return entity === 'agents' ? { onGovernance: open } : {};
}

function LifecycleMessages({
  notice,
  error,
}: {
  readonly notice: string | undefined;
  readonly error: string | undefined;
}): ReactNode {
  return (
    <>
      {notice !== undefined && (
        <Typography component="output" variant="bodySmall" data-testid="lifecycle-notice">
          {notice}
        </Typography>
      )}
      {error !== undefined && (
        <Typography role="alert" variant="bodySmall" data-testid="lifecycle-error">
          {error}
        </Typography>
      )}
    </>
  );
}

/** The version id as the path integer every lifecycle route takes; `undefined` when absent or unparseable. */
function parseVersionId(id: string | undefined): number | undefined {
  if (id === undefined) return undefined;
  const parsed = Number(id);
  return Number.isFinite(parsed) ? parsed : undefined;
}

function numericId(id: string | undefined): number | undefined {
  return id === undefined ? undefined : Number(id);
}

/**
 * The first of two mutations that failed, as text.
 *
 * Both halves of the publish wizard can fail, and the dialog has one error
 * slot. Validation runs first, so its failure is the one that explains the
 * state the reader is looking at.
 */
function firstErrorMessage(primary: Error | null, secondary: Error | null): string | undefined {
  if (primary !== null) return lifecycleErrorMessage(primary);
  if (secondary !== null) return lifecycleErrorMessage(secondary);
  return undefined;
}

const wrapperSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: '0.25rem' };
