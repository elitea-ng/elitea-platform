import { useCallback, useEffect, useMemo, useState } from 'react';

import { usePipelineDraftEditor } from '@/features/pipelines';

import { needsSelection, sha256Hex, type PipelineDraftMode, type PipelineDraftResult } from './pipelineDraft';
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
  const { reset: resetRequest, run } = request;
  const { reset: resetAcknowledgements } = acknowledgements;

  const close = useCallback(() => {
    resetRequest();
    resetAcknowledgements();
    setDescription('');
    setUnsavedAcknowledged(false);
    setApplyFailed(false);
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

  const generate = useCallback(async () => {
    if (!canGenerate || projectId === undefined) return;
    resetAcknowledgements();
    setApplyFailed(false);
    await run(projectId, { mode, description, base, selectedNodeIds });
  }, [canGenerate, resetAcknowledgements, mode, base, run, projectId, description, selectedNodeIds]);

  const apply = useCallback(
    (draft: PipelineDraftResult) => {
      if (!applyToEditor(draft.instructions)) {
        setApplyFailed(true);
        return;
      }
      close();
      onApplied?.();
    },
    [applyToEditor, close, onApplied],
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
    selectionNeeded: mode === 'edit' && needsSelection(edit?.savedInstructions ?? ''),
    revisionUnavailable: mode === 'edit' && revision.status === 'unavailable',
    generate,
    apply,
    close,
  };
}
