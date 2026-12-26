import { useCallback, useEffect, useMemo, useState } from 'react';

import { usePipelineDraftEditor } from '@/features/pipelines';

import { needsSelection, savedNodeIds, sha256Hex, type PipelineDraftMode, type PipelineDraftResult } from './pipelineDraft';
import { useAcknowledgements, type Acknowledgements } from './useAcknowledgements';
import { usePipelineDraftRequest, type PipelineDraftRun } from './usePipelineDraftRequest';

export interface DraftDialogInput {
  readonly projectId: string | undefined;
  readonly mode: PipelineDraftMode;
  /** Edit only: the saved, editable version the click works on. */
  readonly edit?: { readonly applicationId: string; readonly versionId: string; readonly savedInstructions: string } | undefined;
  readonly onClose: () => void;
  readonly onApplied?: (() => void) | undefined;
}

type Revision = { readonly status: 'pending' } | { readonly status: 'ready'; readonly value: string } | { readonly status: 'unavailable' };

/** The revision of the saved version the editor holds: the SHA-256 of its text, which the server compares with its own. */
function useSavedRevision(saved: string | undefined): Revision {
  const [revision, setRevision] = useState<{ readonly of: string; readonly value: string | undefined } | undefined>(undefined);
  useEffect(() => {
    if (saved === undefined) return undefined;
    let live = true;
    void sha256Hex(saved).then((value) => {
      if (live) setRevision({ of: saved, value });
    });
    return () => {
      live = false;
    };
  }, [saved]);
  if (revision === undefined || revision.of !== saved) return { status: 'pending' };
  return revision.value === undefined ? { status: 'unavailable' } : { status: 'ready', value: revision.value };
}

/** What one run is tied to: the pipeline, the version, its revision and its text, as they were when Generate was clicked. */
interface RunPin {
  readonly applicationId?: string;
  readonly versionId?: string;
  readonly revision?: string;
  readonly saved: string;
}

type EditInput = NonNullable<DraftDialogInput['edit']>;

/** True when the live version is no longer the one the run was made for: another pipeline, another version, or a changed saved text. */
function isStale(pin: RunPin | undefined, edit: EditInput | undefined, revision: Revision): boolean {
  if (pin?.applicationId === undefined) return false;
  if (edit === undefined || edit.applicationId !== pin.applicationId || edit.versionId !== pin.versionId || edit.savedInstructions !== pin.saved) return true;
  return revision.status === 'ready' && revision.value !== pin.revision;
}

interface Readiness {
  readonly projectId: string | undefined;
  readonly description: string;
  readonly mode: PipelineDraftMode;
  readonly hasEdit: boolean;
  readonly revision: Revision;
  readonly hasUnsavedEdits: boolean;
  readonly unsavedAcknowledged: boolean;
}

/** A click may start with a project, a request, a revision of the saved version (Edit), and the unsaved edits owned up to. */
function canGenerateDraft(r: Readiness): boolean {
  const editReady = r.mode === 'build' || (r.hasEdit && r.revision.status === 'ready');
  return r.projectId !== undefined && r.description.trim() !== '' && editReady && (!r.hasUnsavedEdits || r.unsavedAcknowledged);
}

export interface DraftDialog {
  readonly request: PipelineDraftRun;
  readonly editor: ReturnType<typeof usePipelineDraftEditor>;
  readonly acknowledgements: Acknowledgements;
  readonly description: string;
  readonly setDescription: (value: string) => void;
  readonly unsavedAcknowledged: boolean;
  readonly setUnsavedAcknowledged: (value: boolean) => void;
  readonly applyFailed: boolean;
  readonly canGenerate: boolean;
  readonly selectionNeeded: boolean;
  /** The nodes selected on the canvas that the saved version has: what is sent. */
  readonly sentNodeIds: readonly string[];
  /** The nodes selected on the canvas that the saved version lacks: left out, and said so. */
  readonly leftOutNodeIds: readonly string[];
  /** The saved text the run was made for: what the diff starts from. */
  readonly pinnedSaved: string;
  /** The saved version changed (or is another one) since the run: the draft cannot be applied. */
  readonly stale: boolean;
  readonly revisionUnavailable: boolean;
  readonly generate: () => Promise<void>;
  readonly apply: (draft: PipelineDraftResult) => void;
  /** Aborts the request in flight and closes. */
  readonly close: () => void;
}

/** Everything the dialog does, apart from drawing it. */
export function useDraftDialog({ projectId, mode, edit, onClose, onApplied }: DraftDialogInput): DraftDialog {
  const request = usePipelineDraftRequest();
  const editor = usePipelineDraftEditor();
  const acknowledgements = useAcknowledgements();
  const revision = useSavedRevision(mode === 'edit' ? edit?.savedInstructions : undefined);
  const [description, setDescription] = useState('');
  const [unsavedAcknowledged, setUnsavedAcknowledged] = useState(false);
  const [applyFailed, setApplyFailed] = useState(false);
  const [pin, setPin] = useState<RunPin | undefined>(undefined);
  const { reset: resetRequest, run } = request;
  const { reset: resetAcknowledgements } = acknowledgements;

  const close = useCallback(() => {
    resetRequest();
    resetAcknowledgements();
    setDescription('');
    setUnsavedAcknowledged(false);
    setApplyFailed(false);
    setPin(undefined);
    onClose();
  }, [onClose, resetRequest, resetAcknowledgements]);

  const canGenerate = canGenerateDraft({
    projectId,
    description,
    mode,
    hasEdit: edit !== undefined,
    revision,
    hasUnsavedEdits: editor.hasUnsavedEdits,
    unsavedAcknowledged,
  });

  const base = useMemo(
    () => (edit !== undefined && revision.status === 'ready' ? { applicationId: edit.applicationId, versionId: edit.versionId, baseRevision: revision.value } : undefined),
    [edit, revision],
  );
  const { apply: applyToEditor, selectedNodeIds } = editor;

  // The canvas is the unsaved editor: only its nodes that the saved version has can be sent, and the rest are named as left out.
  const savedIds = useMemo(() => savedNodeIds(mode === 'edit' ? (edit?.savedInstructions ?? '') : ''), [mode, edit?.savedInstructions]);
  const sentNodeIds = useMemo(() => selectedNodeIds.filter((id) => savedIds.has(id)), [selectedNodeIds, savedIds]);
  const leftOutNodeIds = useMemo(() => (mode === 'edit' ? selectedNodeIds.filter((id) => !savedIds.has(id)) : []), [mode, selectedNodeIds, savedIds]);

  const draftRequest = useMemo(() => ({ mode, description, base, selectedNodeIds: sentNodeIds }), [mode, description, base, sentNodeIds]);
  const runPin = useMemo<RunPin>(
    () => (base === undefined || edit === undefined ? { saved: '' } : { ...base, revision: base.baseRevision, saved: edit.savedInstructions }),
    [base, edit],
  );

  const generate = useCallback(async () => {
    if (!canGenerate || projectId === undefined) return;
    resetAcknowledgements();
    setApplyFailed(false);
    setPin(runPin);
    await run(projectId, draftRequest);
  }, [canGenerate, resetAcknowledgements, run, projectId, draftRequest, runPin]);

  const stale = isStale(pin, edit, revision);
  const apply = useCallback(
    (draft: PipelineDraftResult) => {
      if (stale) return;
      if (!applyToEditor(draft.instructions)) {
        setApplyFailed(true);
        return;
      }
      close();
      onApplied?.();
    },
    [stale, applyToEditor, close, onApplied],
  );

  return {
    request,
    editor,
    acknowledgements,
    description,
    setDescription,
    unsavedAcknowledged,
    setUnsavedAcknowledged,
    applyFailed,
    canGenerate,
    sentNodeIds,
    leftOutNodeIds,
    pinnedSaved: pin?.saved ?? '',
    stale,
    selectionNeeded: mode === 'edit' && needsSelection(edit?.savedInstructions ?? ''),
    revisionUnavailable: mode === 'edit' && revision.status === 'unavailable',
    generate,
    apply,
    close,
  };
}
