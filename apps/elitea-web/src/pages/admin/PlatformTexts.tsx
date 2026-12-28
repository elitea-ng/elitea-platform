/**
 * Console › Platform texts — the AI instructions and the display settings of
 * the whole platform, which were settings of the public project before.
 *
 * Authorisation: `platform.texts.view` opens the page, `platform.texts.manage`
 * changes it, on the server for every write (the generic configuration
 * routes refuse these two kinds of rows without it). Reads stay open to every
 * project's features. The old addresses in Settings come here.
 */
import { useCallback, useState } from 'react';

import Alert from '@mui/material/Alert';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { PageFrame, PageHeader } from '@/shared/ui/page-frame';

import { ADMIN_ITEM } from './adminItemIds';
import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { AiInstructionDialog } from './AiInstructionDialog';
import { AiInstructionsTable } from './AiInstructionsTable';
import { DisplaySettings } from './DisplaySettings';
import { usePlatformTexts } from './usePlatformTexts';

function messageOf(error: unknown): string {
  return error instanceof Error && error.message !== '' ? error.message : t('pages.admin.platformTexts.saveFailed', 'The change could not be saved.');
}

function PlatformTextsBody() {
  const texts = usePlatformTexts();
  const [editing, setEditing] = useState<string | undefined>(undefined);
  const [error, setError] = useState<string | undefined>(undefined);
  const viewOnly = !texts.writable;
  const row = texts.instructions.find((entry) => entry.key === editing);
  const { saveInstruction, saveEnvironment } = texts;
  const instructions = texts.instructions;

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
      <Stack spacing={1} component="section" aria-labelledby="platform-texts-display-title">
        <Typography id="platform-texts-display-title" variant="headingSmall" component="h2">
          {t('pages.admin.platformTexts.display.title', 'Display settings')}
        </Typography>
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {t('pages.admin.platformTexts.display.subtitle', 'How the platform names itself in system messages and how long it shows an error.')}
        </Typography>
        <DisplaySettings
          types={texts.environmentTypes}
          row={texts.environmentRow}
          viewOnly={viewOnly}
          isSaving={texts.isSaving}
          serverError={error}
          onSave={(data) => void run(() => saveEnvironment(data))}
        />
      </Stack>
      <Stack spacing={1} component="section" aria-labelledby="platform-texts-instructions-title">
        <Typography id="platform-texts-instructions-title" variant="headingSmall" component="h2">
          {t('pages.admin.platformTexts.instructions.title', 'AI instructions')}
        </Typography>
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {t('pages.admin.platformTexts.instructions.subtitle', 'The texts the platform sends to a model on a person’s behalf. A change takes effect for everyone on their next request.')}
        </Typography>
        <AiInstructionsTable
          rows={instructions}
          isLoading={texts.isLoading}
          viewOnly={viewOnly}
          onEdit={setEditing}
          onReset={reset}
        />
      </Stack>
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

export function AdminPlatformTexts() {
  return (
    <PageFrame>
      <PageHeader
        title={t('pages.admin.platformTexts.title', 'Platform texts')}
        subtitle={t(
          'pages.admin.platformTexts.subtitle',
          'The AI instructions and display settings of the whole platform. Only administrators with the platform texts permission can change them.',
        )}
      />
      <AdminWritable itemId={ADMIN_ITEM.platformTexts}>
        <PlatformTextsBody />
      </AdminWritable>
    </PageFrame>
  );
}
