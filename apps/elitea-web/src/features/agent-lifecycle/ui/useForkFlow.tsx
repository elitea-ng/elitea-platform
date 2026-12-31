import type { ReactNode } from 'react';
import { useCallback, useMemo, useState } from 'react';

import { PERMISSIONS } from '@/shared/lib/permissions';

import { buildForkReport, type ForkReport } from '../lib/forkReport';
import { isStandaloneFork, type ForkKind } from '../lib/forkKind';
import { previewForkDocument, STANDALONE_PREVIEW, withoutSkills } from '../lib/forkPreview';
import { copyLink, navigateToCopy } from '../lib/navigateToCopy';
import type { LinkedEntity } from '../lib/shareLink';
import { useCreatableProjects } from '../model/useCreatableProjects';
import { useForkDocument } from '../model/useForkDocument';
import { useForkMutation } from '../model/useForkMutation';
import { forkErrorMessage } from '../model/useEntityLifecycle';
import { ForkEntityDialog, type ForkTargetProject } from './ForkEntityDialog';

export interface ForkFlowParams {
  readonly kind: ForkKind;
  /** The project the entity lives in. It is never a target. */
  readonly projectId: string | undefined;
  readonly entityId: string | undefined;
  readonly entityName: string;
  /** The version the fork copies; the default or the newest when absent. A toolkit has none. */
  readonly versionId?: string | undefined;
  /** Fork targets, from the mounting page's `useProjectOptions`. */
  readonly projects: readonly ForkTargetProject[];
  /** The list the copy opens in: `agents`, `pipelines`, `skills`, `toolkits` or `mcps`. */
  readonly link: LinkedEntity;
  /** Opens the link of the copy that a fork made. A full navigation by default; a test passes its own. */
  readonly openCopy?: ((link: string) => void) | undefined;
  /** Told the text of a failed fork, for a page that also shows it outside the dialog. */
  readonly onError?: ((message: string) => void) | undefined;
}

export interface ForkFlow {
  /** Opens the dialog. Each opening reads the document again. */
  readonly start: () => void;
  /** The dialog, to render where the page renders its dialogs. */
  readonly dialog: ReactNode;
}

/**
 * What a fork writes into the target, besides the permission the route gates on:
 * the permission to create what is written. The project list offers only the
 * projects that hold all of them.
 */
function requiredPermissions(kind: ForkKind): readonly string[] {
  if (kind === 'skill') return [PERMISSIONS.applications.create, PERMISSIONS.skills.create];
  if (kind === 'toolkit') return [PERMISSIONS.applications.create, PERMISSIONS.toolkits.create];
  return [PERMISSIONS.applications.create];
}

/**
 * The Fork flow of an agent, a pipeline, a skill and a toolkit: the one dialog,
 * the one read of the document, the one write, the one "Fork Complete" with its
 * "Got it". A page asks for it with the kind of its entity and calls `start`
 * from its menu, so the four pages cannot drift into four dialogs.
 */
export function useForkFlow(params: ForkFlowParams): ForkFlow {
  const { kind, projectId, entityId, entityName, versionId, projects, link, openCopy = navigateToCopy, onError } = params;
  const [open, setOpen] = useState(false);
  // Counts the openings of the dialog: each one reads its own document.
  const [session, setSession] = useState(0);
  const [report, setReport] = useState<ForkReport>();
  const [target, setTarget] = useState<string>();
  const targets = useCreatableProjects(projects, open, requiredPermissions(kind));
  const document = useForkDocument(kind, projectId, entityId, versionId, open, session);
  const mutation = useForkMutation(projectId);
  const preview = useMemo(() => {
    if (document.document === undefined) return undefined;
    return isStandaloneFork(kind) ? STANDALONE_PREVIEW : previewForkDocument(document.document);
  }, [document.document, kind]);

  const start = useCallback(() => {
    setReport(undefined);
    mutation.reset();
    setSession((count) => count + 1);
    setOpen(true);
  }, [mutation]);

  const dialog = (
    <ForkEntityDialog
      open={open}
      entityName={entityName}
      entityType={kind}
      sourceProjectId={projectId}
      projects={targets.projects}
      projectsChecking={targets.isChecking}
      preview={preview}
      previewLoading={document.isLoading}
      previewFailed={document.isError}
      onRetryPreview={document.retry}
      isForking={mutation.isPending}
      error={mutation.error === null ? undefined : forkErrorMessage(mutation.error)}
      report={report}
      onClose={() => setOpen(false)}
      onOpenCopy={() => {
        setOpen(false);
        if (report?.copyId === undefined || target === undefined) return;
        openCopy(copyLink(target, link, report.copyId));
      }}
      onFork={(targetProjectId, droppedSkills) => {
        // Fork is off until the document of this opening is there, so it is never read again here.
        if (entityId === undefined || targetProjectId === projectId || document.document === undefined) return;
        mutation.mutate(
          { targetProjectId, document: withoutSkills(document.document, droppedSkills) },
          {
            onSuccess: (outcome) => {
              // The dialog stays open and turns into "Fork Complete": it lists what was
              // created and what failed. A 207 is the errors channel; it shows there.
              setTarget(targetProjectId);
              setReport(buildForkReport(outcome, { id: entityId, name: entityName, ...(isStandaloneFork(kind) ? { kind } : {}) }));
            },
            onError: (cause) => onError?.(forkErrorMessage(cause)),
          },
        );
      }}
    />
  );
  return { start, dialog };
}
