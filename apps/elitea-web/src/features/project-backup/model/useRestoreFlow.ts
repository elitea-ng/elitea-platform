/**
 * The steps of a restore (issue 3920): choose an archive, read the preview
 * (it writes nothing), choose the categories and the target, start, follow the
 * job. The state lives here, not in the dialog, so closing the dialog while a
 * restore runs does not lose it and a second restore is not started by mistake.
 */
import { useState } from 'react';

import {
  restoreTargetNameMax,
  type BackupCategoryId,
  type ProjectBackupOutput,
  type ProjectRestoreOutput,
  type RestorePreviewOutput,
  type StartProjectRestoreRequest,
} from '@/shared/api/generated/model';

import { useRestoreActions, useRestoreJob, type PreviewRequest } from '../api/backupApi';
import { isActive } from './backupState';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { faultCodeOf } from './faults';

type RestoreStep = 'source' | 'preview' | 'job';
type RestoreSource = { readonly kind: 'file'; readonly file: File } | { readonly kind: 'kept'; readonly backup: ProjectBackupOutput };
export type RestoreMode = 'new_project' | 'this_project';

const NEW_NAME_SUFFIX = ' (restored)';

export interface RestoreFlow {
  readonly step: RestoreStep;
  readonly source: RestoreSource | undefined;
  readonly chooseFile: (file: File | undefined) => void;
  readonly chooseKept: (backup: ProjectBackupOutput) => void;
  /** The passphrase field is shown: a kept backup says it is encrypted, or the server asked for one. */
  readonly needsPassphrase: boolean;
  readonly passphrase: string;
  readonly setPassphrase: (value: string) => void;
  readonly previewing: boolean;
  readonly previewError: unknown;
  readonly runPreview: () => void;
  readonly preview: RestorePreviewOutput | undefined;
  readonly selected: ReadonlySet<BackupCategoryId>;
  readonly toggle: (category: BackupCategoryId) => void;
  readonly mode: RestoreMode;
  readonly setMode: (mode: RestoreMode) => void;
  readonly name: string;
  readonly setName: (name: string) => void;
  readonly canStart: boolean;
  readonly starting: boolean;
  readonly startError: unknown;
  readonly start: () => void;
  /** The project the restore is read from (the one the page is about). */
  readonly projectId: string;
  readonly job: ProjectRestoreOutput | undefined;
  readonly jobError: unknown;
  readonly canceling: boolean;
  readonly cancelError: unknown;
  readonly cancelJob: () => void;
  /** The uploaded file is deleted from the server (it is kept 24 hours only to read the preview). */
  readonly discardUpload: () => void;
  readonly discarding: boolean;
  readonly discardError: unknown;
  /** Back to the first step (after a result, a refusal or a change of mind). */
  readonly reset: () => void;
  /** Back from the preview to the choice of the archive, keeping what was chosen. */
  readonly back: () => void;
  /** A restore is queued or running: a second one cannot start. */
  readonly busy: boolean;
}

function defaultMode(preview: RestorePreviewOutput): RestoreMode {
  return preview.targets.new_project_allowed ? 'new_project' : 'this_project';
}

function defaultSelection(preview: RestorePreviewOutput): ReadonlySet<BackupCategoryId> {
  return new Set(preview.categories.filter((plan) => plan.in_archive && plan.selectable && plan.selected_by_default).map((plan) => plan.category));
}

/** Asked for only when the file is known to be encrypted: a kept backup says so, an upload is told by the server. */
function passphraseNeeded(source: RestoreSource | undefined, previewError: unknown, uploadId: string | undefined): boolean {
  if (source === undefined) return false;
  if (uploadId !== undefined) return true;
  if (source.kind === 'kept') return source.backup.encrypted;
  const code = previewError === undefined || previewError === null ? undefined : faultCodeOf(previewError);
  return code === 'backup.passphrase_required' || code === 'backup.passphrase_wrong';
}

/** The upload the server kept: only a refusal about the passphrase keeps it, and then it names the upload in a header. */
function keptUploadOf(error: unknown): string | undefined {
  const code = faultCodeOf(error);
  if (code !== 'backup.passphrase_wrong' && code !== 'backup.passphrase_required') return undefined;
  return error instanceof EliteaApiError && error.failure.kind === 'http' ? error.failure.previewId : undefined;
}

/** The server was busy: nothing changed, so what the screen holds stays as it is. */
const isBusy = (error: unknown): boolean => faultCodeOf(error) === 'backup.busy';

function previewRequest(source: RestoreSource, passphrase: string): PreviewRequest {
  return source.kind === 'file'
    ? { kind: 'file', file: source.file, passphrase }
    : { kind: 'kept', backupId: source.backup.id, passphrase };
}

export function useRestoreFlow(projectId: string, projectName: string): RestoreFlow {
  const actions = useRestoreActions(projectId);
  const [step, setStep] = useState<RestoreStep>('source');
  const [source, setSource] = useState<RestoreSource | undefined>(undefined);
  const [passphrase, setPassphrase] = useState('');
  // The upload the server kept after a wrong or missing passphrase: the next preview asks about it, no new upload.
  const [uploadId, setUploadId] = useState<string | undefined>(undefined);
  const [preview, setPreview] = useState<RestorePreviewOutput | undefined>(undefined);
  const [selected, setSelected] = useState<ReadonlySet<BackupCategoryId>>(new Set());
  const [mode, setMode] = useState<RestoreMode>('new_project');
  const [name, setName] = useState('');
  const [jobId, setJobId] = useState<string | undefined>(undefined);
  const jobQuery = useRestoreJob(projectId, jobId);
  const job = jobQuery.data;

  const runPreview = (): void => {
    if (source === undefined) return;
    const request: PreviewRequest = source.kind === 'file' && uploadId !== undefined ? { kind: 'upload', previewId: uploadId, passphrase } : previewRequest(source, passphrase);
    actions.preview.mutate(request, {
      onError: (error) => {
        const kept = keptUploadOf(error);
        if (kept !== undefined) setUploadId(kept);
        else if (!isBusy(error)) setUploadId(undefined);
      },
      onSuccess: (result) => {
        setUploadId(undefined);
        setPreview(result);
        setSelected(defaultSelection(result));
        setMode(defaultMode(result));
        setName(`${projectName}${NEW_NAME_SUFFIX}`.slice(0, restoreTargetNameMax));
        setStep('preview');
      },
    });
  };

  const canStart =
    preview !== undefined &&
    selected.size > 0 &&
    (mode === 'new_project' ? preview.targets.new_project_allowed && name.trim() !== '' : preview.targets.this_project_allowed);

  const start = (): void => {
    if (preview === undefined || !canStart) return;
    const body: StartProjectRestoreRequest = {
      preview_id: preview.id,
      target: mode === 'new_project' ? { mode, name: name.trim() } : { mode },
      categories: [...selected],
      ...(preview.source.encrypted && passphrase !== '' ? { passphrase } : {}),
    };
    actions.start.mutate(body, {
      onSuccess: (started) => {
        // The passphrase has done its work: it is not kept in the page.
        setPassphrase('');
        setJobId(started.id);
        setStep('job');
      },
    });
  };

  const reset = (): void => {
    actions.preview.reset();
    actions.start.reset();
    actions.cancel.reset();
    setStep('source');
    setSource(undefined);
    setUploadId(undefined);
    setPassphrase('');
    setPreview(undefined);
    setSelected(new Set());
    setJobId(undefined);
  };

  const choose = (next: RestoreSource | undefined): void => {
    actions.preview.reset();
    setUploadId(undefined);
    setSource(next);
  };

  return {
    step,
    source,
    chooseFile: (file) => choose(file === undefined ? undefined : { kind: 'file', file }),
    chooseKept: (backup) => choose({ kind: 'kept', backup }),
    needsPassphrase: passphraseNeeded(source, actions.preview.error, uploadId),
    passphrase,
    setPassphrase,
    previewing: actions.preview.isPending,
    previewError: actions.preview.error,
    runPreview,
    preview,
    selected,
    toggle: (category) =>
      setSelected((current) => {
        const next = new Set(current);
        if (next.has(category)) next.delete(category);
        else next.add(category);
        return next;
      }),
    mode,
    setMode,
    name,
    setName,
    canStart,
    starting: actions.start.isPending,
    startError: actions.start.error,
    start,
    projectId,
    job,
    jobError: jobQuery.error,
    canceling: actions.cancel.isPending,
    cancelError: actions.cancel.error,
    cancelJob: () => {
      if (jobId !== undefined) actions.cancel.mutate(jobId);
    },
    discardUpload: () => {
      if (preview === undefined || source?.kind !== 'file') return;
      actions.discardPreview.mutate(preview.id, {
        onSuccess: () => {
          setPreview(undefined);
          setSelected(new Set());
          setStep('source');
        },
      });
    },
    discarding: actions.discardPreview.isPending,
    discardError: actions.discardPreview.error,
    reset,
    back: () => {
      actions.start.reset();
      setStep('source');
    },
    busy: step === 'job' && (job === undefined || isActive(job.state)),
  };
}
