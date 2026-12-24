import { useState } from 'react';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';

import { checkSkillNameMatches, type SkillNameCheck } from '../api/skillsApi';
import { importDoneMessage, importedSkillId, skillConflictOf, type SkillConflictState } from '../lib/skillImportConflict';
import { inspectSkillImportFile, MAX_IMPORT_FILE_BYTES, type SkillImportPreview } from '../lib/skillImport';
import type { SkillImportRequest, SkillImportResponse } from './types';

/** How long the name check may take before the dialog opens without its answer (#4508). */
const NAME_CHECK_TIMEOUT_MS = 1000;

export interface PendingSkillImport {
  readonly file: File;
  readonly preview: SkillImportPreview;
  /** A name of the file is taken: the dialog shows the choice. */
  readonly conflict?: SkillConflictState | undefined;
  /** The check timed out or failed: the dialog says so, and the import asks again. */
  readonly checkFailed: boolean;
  /** The skill chosen to be replaced is gone: the dialog says so, and Import creates the skill. */
  readonly targetGone?: boolean | undefined;
}

/** What the page does after an import: say what happened, and open the skill when exactly one was written. */
interface SkillImportDone {
  readonly message: string;
  readonly skillId?: string | undefined;
}

export interface SkillImportFlowOptions {
  readonly projectId: string | undefined;
  readonly onImport: (request: SkillImportRequest) => Promise<SkillImportResponse>;
  readonly onImported?: ((done: SkillImportDone) => void) | undefined;
}

export interface SkillImportFlow {
  readonly pending: PendingSkillImport | undefined;
  readonly error: string | undefined;
  /** The file is being read and checked: the Import button waits. */
  readonly isChecking: boolean;
  readonly isSubmitting: boolean;
  readonly pickedId: string | undefined;
  readonly pick: (id: string) => void;
  readonly begin: (file: File) => Promise<void>;
  readonly cancel: () => void;
  /** Import without a choice (`ask`), or with Replace or a duplicate once the conflict is shown. */
  readonly submit: (choice: Pick<SkillImportRequest, 'onConflict' | 'targetId' | 'expectedBase' | 'expectedBases'>) => void;
}

function validateSelection(file: File): string | undefined {
  const lower = file.name.toLowerCase();
  if (!lower.endsWith('.md') && !lower.endsWith('.zip') && !lower.endsWith('.skill')) {
    return t('skills.import.onlySupported', 'Only .md, .zip, or .skill files can be imported.');
  }
  if (file.size > MAX_IMPORT_FILE_BYTES) return t('skills.import.tooLarge', 'Import file exceeds the 32 MB limit.');
  return undefined;
}

/** The check, or undefined when it failed or took longer than {@link NAME_CHECK_TIMEOUT_MS}: the import asks again. */
async function checkWithin(projectId: string | undefined, names: readonly string[]): Promise<SkillNameCheck | undefined> {
  if (projectId === undefined) return undefined;
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), NAME_CHECK_TIMEOUT_MS);
  try {
    return await checkSkillNameMatches(projectId, names, controller.signal);
  } catch {
    return undefined;
  } finally {
    clearTimeout(timer);
  }
}

/** The skill import: read the file, ask which names exist, open the dialog in its final state, then write what the person chose. */
export function useSkillImportFlow({ projectId, onImport, onImported }: SkillImportFlowOptions): SkillImportFlow {
  const [pending, setPending] = useState<PendingSkillImport>();
  const [error, setError] = useState<string>();
  const [isChecking, setChecking] = useState(false);
  const [isSubmitting, setSubmitting] = useState(false);
  const [pickedId, setPickedId] = useState<string>();

  const begin = async (file: File): Promise<void> => {
    const selectionError = validateSelection(file);
    if (selectionError) {
      setError(selectionError);
      return;
    }
    setChecking(true);
    try {
      const preview = await inspectSkillImportFile(file);
      const check = await checkWithin(projectId, preview.names);
      const conflict: SkillConflictState | undefined = check && check.matches.length > 0 ? { ...check, code: 'skill_name_exists' } : undefined;
      setPickedId(undefined);
      setPending({ file, preview, conflict, checkFailed: check === undefined });
      setError(undefined);
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : t('skills.import.invalid', 'Invalid skill file.'));
    } finally {
      setChecking(false);
    }
  };

  const submit: SkillImportFlow['submit'] = (choice) => {
    if (!pending || isSubmitting) return;
    setSubmitting(true);
    void onImport({ file: pending.file, ...choice })
      .then((answer) => {
        setPending(undefined);
        setError(undefined);
        onImported?.({ message: importDoneMessage(answer), skillId: importedSkillId(answer) });
      })
      .catch((cause: unknown) => {
        const conflict = skillConflictOf(cause);
        if (conflict !== undefined && conflict.matches.length === 0 && conflict.code === 'skill_target_changed') {
          // Nothing of this name is left to replace or to duplicate: the plain
          // preview, with a line that says so. Nothing is written until the
          // person confirms.
          setPickedId(undefined);
          setPending({ file: pending.file, preview: pending.preview, checkFailed: false, targetGone: true });
          return;
        }
        if (conflict !== undefined && (conflict.matches.length > 0 || conflict.code === 'skill_name_exists')) {
          // The file is kept: the same dialog shows what the server found.
          setPickedId(undefined);
          setPending({ ...pending, conflict, checkFailed: false });
          return;
        }
        setPending(undefined);
        setError(serverErrorMessage(cause, t('skills.import.failed', 'Failed to import skill.')));
      })
      .finally(() => setSubmitting(false));
  };

  return { pending, error, isChecking, isSubmitting, pickedId, pick: setPickedId, begin, cancel: () => setPending(undefined), submit };
}
