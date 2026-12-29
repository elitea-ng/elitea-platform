/**
 * Console › AI instructions — the texts the platform sends to a model on a
 * person's behalf (Service Prompts before; a setting of the public project).
 *
 * Authorisation: `platform.texts.view` opens the page, `platform.texts.manage`
 * changes it, on the server for every write (the generic configuration
 * routes refuse these rows without it). Reads stay open to every project's
 * features. The old Settings addresses come here.
 */
import { useCallback, useState } from 'react';

import Alert from '@mui/material/Alert';

import { t } from '@/shared/i18n';
import { PageFrame, PageHeader } from '@/shared/ui/page-frame';

import { ADMIN_ITEM } from './adminItemIds';
import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { AiInstructionDialog } from './AiInstructionDialog';
import { AiInstructionsTable } from './AiInstructionsTable';
import { usePlatformTexts } from './usePlatformTexts';

function messageOf(error: unknown): string {
  return error instanceof Error && error.message !== '' ? error.message : t('pages.admin.platformTexts.saveFailed', 'The change could not be saved.');
}

function AiInstructionsBody() {
  const texts = usePlatformTexts();
  const [editing, setEditing] = useState<string | undefined>(undefined);
  const [error, setError] = useState<string | undefined>(undefined);
  const row = texts.instructions.find((entry) => entry.key === editing);
  const { saveInstruction, instructions } = texts;

  const run = useCallback(async (action: () => Promise<void>, onDone?: () => void): Promise<void> => {
    setError(undefined);
    try {
      await action();
      onDone?.();
    } catch (cause) {
      setError(messageOf(cause));
    }
  }, []);

  const reset = useCallback(
    (key: string): void => {
      const target = instructions.find((entry) => entry.key === key);
      if (target !== undefined) void run(() => saveInstruction(target, target.builtIn));
    },
    [instructions, run, saveInstruction],
  );

  return (
    <>
      <AdminViewOnlyNotice />
      {texts.isError ? <Alert severity="error">{t('pages.admin.platformTexts.loadFailed', 'The texts could not be loaded.')}</Alert> : null}
      {error !== undefined && row === undefined ? <Alert severity="error">{error}</Alert> : null}
      <AiInstructionsTable
        rows={instructions}
        isLoading={texts.isLoading}
        viewOnly={!texts.writable}
        onEdit={setEditing}
        onReset={reset}
      />
      {row !== undefined ? (
        <AiInstructionDialog
          key={row.key}
          row={row}
          isSaving={texts.isSaving}
          serverError={error}
          onClose={() => {
            setEditing(undefined);
            setError(undefined);
          }}
          onSave={(text) => void run(() => saveInstruction(row, text), () => setEditing(undefined))}
        />
      ) : null}
    </>
  );
}

export function AdminAiInstructions() {
  return (
    <PageFrame>
      <PageHeader
        title={t('pages.admin.platformTexts.title', 'AI instructions')}
        subtitle={t(
          'pages.admin.platformTexts.subtitle',
          'The texts the platform sends to a model on a person’s behalf. A change takes effect for everyone on their next request. Only administrators with the AI instructions permission can change them.',
        )}
      />
      <AdminWritable itemId={ADMIN_ITEM.aiInstructions}>
        <AiInstructionsBody />
      </AdminWritable>
    </PageFrame>
  );
}
