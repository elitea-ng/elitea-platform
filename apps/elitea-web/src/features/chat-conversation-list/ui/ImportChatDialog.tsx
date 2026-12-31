/**
 * "Import chat" — a file that the chat export made (.json, or the .zip with
 * attachments) becomes a new private chat of the person who chooses it. The
 * server reads only the title and the role, text and time of each message, so
 * nothing in the file is run, and the files of a .zip are not imported. The new
 * chat opens when it is done; a file that cannot be imported says why.
 */
import { useRef, useState, type ChangeEvent } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { sizeRem } from '@/shared/brand/sizes';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import { IMPORT_EXTENSIONS, importFailureMessage, importFileProblem } from '../lib/importChat';
import { useImportConversation } from '../lib/hooks/useImportConversation.hooks';

export interface ImportChatDialogProps {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly projectId: string | undefined;
  /** The new chat, once it exists: the caller opens it. */
  readonly onImported: (conversation: { readonly id: string; readonly name: string }) => void;
}

export function ImportChatDialog({ open, onClose, projectId, onImported }: ImportChatDialogProps): React.JSX.Element {
  const input = useRef<HTMLInputElement>(null);
  const [file, setFile] = useState<File | undefined>(undefined);
  const [problem, setProblem] = useState<string | undefined>(undefined);
  const importer = useImportConversation(projectId);

  const choose = (event: ChangeEvent<HTMLInputElement>): void => {
    const picked = event.target.files?.[0];
    event.target.value = '';
    if (picked === undefined) return;
    importer.reset();
    const refusal = importFileProblem(picked);
    setProblem(refusal);
    setFile(refusal === undefined ? picked : undefined);
  };
  const submit = (): void => {
    if (file === undefined || importer.isPending) return;
    importer.mutate(file, {
      onSuccess: (row) => {
        onImported({ id: row.id, name: row.name });
        onClose();
      },
    });
  };
  const shown = problem ?? (importer.isError ? importFailureMessage(importer.error) : undefined);

  return (
    <BaseModal
      open={open}
      onClose={onClose}
      onConfirm={submit}
      title={t('features.chatConversationList.import.title', 'Import chat')}
      data-testid="import-chat-dialog"
      actions={{
        confirmText: t('features.chatConversationList.import.confirm', 'Import'),
        confirmDisabled: file === undefined,
        confirming: importer.isPending,
      }}
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2, minWidth: { xs: 0, sm: sizeRem(400) } }}>
          <Typography variant="bodyMedium">
            {t(
              'features.chatConversationList.import.help',
              'Choose a file that the chat export made: a .json file, or a .zip file with attachments. The files inside a .zip are not imported. The chat is added to your chats as a new private chat.',
            )}
          </Typography>
          <Box sx={{ display: 'flex', alignItems: 'center', gap: 1.5 }}>
            <BaseBtn variant="secondary" size="small" onClick={() => input.current?.click()} data-testid="import-chat-choose">
              {t('features.chatConversationList.import.choose', 'Choose file')}
            </BaseBtn>
            <Typography variant="bodySmall" data-testid="import-chat-file">
              {file?.name ?? t('features.chatConversationList.import.noFile', 'No file chosen')}
            </Typography>
            <input
              ref={input}
              hidden
              type="file"
              accept={IMPORT_EXTENSIONS.map((extension) => `.${extension}`).join(',')}
              onChange={choose}
              data-testid="import-chat-input"
            />
          </Box>
          {shown !== undefined && (
            <Alert severity="error" data-testid="import-chat-error">
              {shown}
            </Alert>
          )}
        </Box>
      }
    />
  );
}
