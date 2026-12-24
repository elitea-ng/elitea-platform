import { useEffect, useState } from 'react';

import type { ToolkitImportMatch } from '@/shared/api/generated/model';

import { checkToolkitImports } from '../api/toolkitImportCheckApi';
import type { EntityExportDocument } from '../api/lifecycleApi';
import { applyToolkitChoices, checkableToolkits, defaultChoice, toolkitCheckItems, type ToolkitChoice } from '../lib/importToolkitCheck';

/** How long the preview waits for the check before it says so and creates new toolkits, as today (#4509). */
const TOOLKIT_CHECK_TIMEOUT_MS = 1000;

type ToolkitCheckStatus = 'idle' | 'checking' | 'done' | 'failed';

/** One toolkit of the file that exists in the project, with what the person chose. */
export interface ExistingToolkitRow {
  readonly key: string;
  readonly name: string;
  readonly type: string;
  readonly matches: readonly ToolkitImportMatch[];
  readonly choice: ToolkitChoice;
}

export interface ToolkitImportCheck {
  readonly status: ToolkitCheckStatus;
  readonly rows: readonly ExistingToolkitRow[];
  readonly setUseExisting: (key: string, useExisting: boolean) => void;
  readonly setMatch: (key: string, matchId: string) => void;
  /**
   * The server refused a reuse (a toolkit changed since the check): that toolkit is created new. A
   * refusal that names no import uuid (the entry carried none) cannot say which, so every reuse is dropped.
   */
  readonly refuse: (key: string) => void;
  /** The document with the choices written into it; unchanged when none uses an existing toolkit. */
  readonly apply: (document: EntityExportDocument) => EntityExportDocument;
}

interface Answer {
  readonly forDocument: EntityExportDocument;
  readonly status: 'done' | 'failed';
  readonly matches: ReadonlyMap<string, readonly ToolkitImportMatch[]>;
}

/**
 * The toolkit check of an import preview (#4509): when a file is read, asks
 * which of its toolkits already exist and preselects the safe choice. A check
 * that fails or takes longer than a second says so and changes nothing: new
 * toolkits are created, as before. The answer belongs to the document it was
 * asked for, so a new file never shows the last one's matches.
 */
export function useToolkitImportCheck(projectId: string | undefined, document: EntityExportDocument | undefined): ToolkitImportCheck {
  const [answer, setAnswer] = useState<Answer>();
  const [overrides, setOverrides] = useState<ReadonlyMap<string, ToolkitChoice>>(new Map());
  const askable = projectId !== undefined && document !== undefined && toolkitCheckItems(document).length > 0;

  useEffect(() => {
    setOverrides(new Map());
    if (!askable || document === undefined) return undefined;
    const controller = new AbortController();
    let cancelled = false;
    const timer = setTimeout(() => controller.abort(), TOOLKIT_CHECK_TIMEOUT_MS);
    checkToolkitImports(projectId, toolkitCheckItems(document), controller.signal)
      .then((results) => {
        if (!cancelled) setAnswer({ forDocument: document, status: 'done', matches: new Map(results.map((result) => [result.import_uuid, result.matches])) });
      })
      .catch(() => {
        // A timeout aborts the request and lands here too: the preview says so and creates new toolkits.
        if (!cancelled) setAnswer({ forDocument: document, status: 'failed', matches: new Map() });
      })
      .finally(() => clearTimeout(timer));
    return () => {
      cancelled = true;
      controller.abort();
      clearTimeout(timer);
    };
  }, [askable, document, projectId]);

  const current = answer !== undefined && answer.forDocument === document ? answer : undefined;
  const status: ToolkitCheckStatus = !askable ? 'idle' : (current?.status ?? 'checking');
  const rows = rowsOf(document, current, overrides);
  const change = (key: string, next: (choice: ToolkitChoice) => ToolkitChoice): void => {
    const row = rows.find((candidate) => candidate.key === key);
    if (row !== undefined) setOverrides((previous) => new Map(previous).set(key, next(row.choice)));
  };

  return {
    status,
    rows,
    setUseExisting: (key, useExisting) => change(key, (choice) => ({ ...choice, useExisting })),
    setMatch: (key, matchId) => change(key, () => ({ useExisting: true, matchId })),
    refuse: (key) =>
      key === ''
        ? setOverrides(new Map(rows.map((row) => [row.key, { ...row.choice, useExisting: false }])))
        : change(key, (choice) => ({ ...choice, useExisting: false })),
    apply: (source) =>
      applyToolkitChoices(
        source,
        new Map(rows.filter((row) => row.choice.useExisting && row.choice.matchId !== undefined).map((row) => [row.key, row.choice.matchId as string])),
      ),
  };
}

function rowsOf(
  document: EntityExportDocument | undefined,
  answer: Answer | undefined,
  overrides: ReadonlyMap<string, ToolkitChoice>,
): readonly ExistingToolkitRow[] {
  if (document === undefined || answer === undefined) return [];
  return checkableToolkits(document).flatMap(({ key, entry }) => {
    const matches = answer.matches.get(key) ?? [];
    if (matches.length === 0) return [];
    return [{ key, name: String(entry['name']), type: String(entry['type']), matches, choice: overrides.get(key) ?? defaultChoice(matches) }];
  });
}
