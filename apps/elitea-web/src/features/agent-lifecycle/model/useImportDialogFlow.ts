import { useState } from 'react';

import type { TeamImportSetup, TeamImportSetupResult } from '@/shared/api/generated/model';
import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';

import type { EntityExportDocument, ImportOutcome } from '../api/lifecycleApi';
import type { TeamImportTeamBody } from '../api/teamImportApi';
import { importFollowUps, importRefusalOf, type ImportFollowUps, type ImportRefusal } from '../lib/importFollowUps';
import type { PendingAvatar, ReadImportResult } from '../lib/importTypes';
import type { ConvertedImport } from './useConvertedImport';

export interface ImportRequest {
  readonly document: EntityExportDocument;
  /** The person's choices in the team setup step; absent for a file with no team. */
  readonly setup?: TeamImportSetup | undefined;
  readonly team?: TeamImportTeamBody | undefined;
  readonly avatars?: readonly PendingAvatar[] | undefined;
}

interface Done {
  readonly names: readonly string[];
  readonly followUps: ImportFollowUps;
  /** What the team setup step did; absent for a file that is no team. */
  readonly setup: TeamImportSetupResult | undefined;
  readonly document: EntityExportDocument;
}

/** The write's request: the team's setup rides along only for a team file. */
function requestOf(document: EntityExportDocument, pending: ReadImportResult, setup: TeamImportSetup | undefined): ImportRequest {
  const withSetup = pending.team === undefined || setup === undefined ? {} : { setup };
  return { document, team: pending.team, avatars: pending.avatars, ...withSetup };
}

function refusalOf(cause: unknown): ImportRefusal {
  return (
    importRefusalOf(cause) ?? {
      message: serverErrorMessage(cause, t('features.agentLifecycle.import.failed', 'The import failed. Nothing was imported.')),
      field: undefined,
    }
  );
}

interface ImportDialogFlowOptions {
  readonly pending: ReadImportResult | undefined;
  readonly converted: ConvertedImport | undefined;
  readonly isImporting: boolean;
  /** Resolves with the server's answer, whose toolkits the follow-ups name. */
  readonly onImport: (request: ImportRequest) => Promise<ImportOutcome | void>;
  readonly onClose: () => void;
  /** Writes the person's toolkit choices into the document (#4509); absent leaves it as read. */
  readonly applyChoices?: ((document: EntityExportDocument) => EntityExportDocument) | undefined;
  /** The server refused to reuse a toolkit: its import uuid, so the preview falls back to a new one. */
  readonly onReuseRefused?: ((importUuid: string) => void) | undefined;
  /** The person's choices in the team setup step (#4113); the only source of an approval. */
  readonly setup?: TeamImportSetup | undefined;
}

export interface ImportDialogFlow {
  readonly refusal: ImportRefusal | undefined;
  readonly done: Done | undefined;
  readonly close: () => void;
  readonly confirm: () => Promise<void>;
}

/** The Import dialog's write: the refusal or the follow-ups it leaves, and closing (never mid-import). */
export function useImportDialogFlow({ pending, converted, isImporting, onImport, onClose, applyChoices, onReuseRefused, setup }: ImportDialogFlowOptions): ImportDialogFlow {
  const [refusal, setRefusal] = useState<ImportRefusal>();
  const [done, setDone] = useState<Done>();

  const close = (): void => {
    // Escape and the backdrop as well: closing mid-import would hide its outcome.
    if (isImporting) return;
    setRefusal(undefined);
    setDone(undefined);
    onClose();
  };

  const confirm = async (): Promise<void> => {
    if (pending === undefined || converted === undefined || isImporting || converted.blocked) return;
    setRefusal(undefined);
    try {
      const document = applyChoices?.(converted.document) ?? converted.document;
      const outcome = await onImport(requestOf(document, pending, setup));
      setDone({ names: converted.summary.names, followUps: importFollowUps(converted.document, outcome?.result), setup: outcome?.setup, document });
    } catch (cause) {
      const refused = refusalOf(cause);
      setRefusal(refused);
      if (refused.importUuid !== undefined) onReuseRefused?.(refused.importUuid);
    }
  };

  return { refusal, done, close, confirm };
}
