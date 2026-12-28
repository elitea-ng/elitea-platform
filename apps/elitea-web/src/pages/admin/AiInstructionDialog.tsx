/**
 * Console › Platform texts: the editor of one AI instruction.
 *
 * Reset to default puts the built-in text into the field (a save writes it).
 * The placeholders of the built-in text (`{toolkits}`) must stay in the text:
 * a text that loses one cannot be saved, and the dialog names which one.
 */
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Button from '@mui/material/Button';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { monoFontFamily } from '@/shared/brand/typeScale';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

import { missingPlaceholders, placeholdersOf, type InstructionRow } from './platformTextsModel';

export interface AiInstructionDialogProps {
  readonly row: InstructionRow;
  readonly isSaving: boolean;
  readonly serverError: string | undefined;
  readonly onClose: () => void;
  readonly onSave: (text: string) => void;
}

export function AiInstructionDialog({ row, isSaving, serverError, onClose, onSave }: AiInstructionDialogProps) {
  const [text, setText] = useState(row.text);
  const missing = missingPlaceholders(row.builtIn, text);
  const required = placeholdersOf(row.builtIn);
  const empty = text.trim() === '';
  const unchanged = text === row.text;

  return (
    <BaseModal
      open
      variant="complex"
      onClose={onClose}
      onConfirm={() => onSave(text)}
      title={row.label}
      data-testid="platform-texts-instruction-dialog"
      actions={{
        confirmText: t('pages.admin.platformTexts.dialog.save', 'Save'),
        confirmDisabled: empty || missing.length > 0 || unchanged,
        confirming: isSaving,
      }}
      content={
        <Stack spacing={1.5}>
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
            {row.usedIn}
          </Typography>
          {serverError !== undefined ? <Alert severity="error">{serverError}</Alert> : null}
          {missing.length > 0 ? (
            <Alert severity="warning" data-testid="platform-texts-missing-placeholders">
              {t('pages.admin.platformTexts.dialog.missing', 'The text must keep {{names}}. The platform fills them in when it sends the instruction.', {
                names: missing.map((name) => `{${name}}`).join(', '),
              })}
            </Alert>
          ) : null}
          <TextField
            multiline
            minRows={10}
            maxRows={24}
            fullWidth
            label={t('pages.admin.platformTexts.dialog.text', 'Instruction text')}
            value={text}
            disabled={isSaving}
            onChange={(event) => setText(event.target.value)}
            slotProps={{ input: { sx: { fontFamily: monoFontFamily } } }}
            helperText={
              required.length > 0
                ? t('pages.admin.platformTexts.dialog.placeholders', 'Placeholders to keep: {{names}}', {
                    names: required.map((name) => `{${name}}`).join(', '),
                  })
                : undefined
            }
          />
          <Stack direction="row">
            <Button
              variant="text"
              disabled={isSaving || row.builtIn === '' || text === row.builtIn}
              onClick={() => setText(row.builtIn)}
              data-testid="platform-texts-dialog-reset"
            >
              {t('pages.admin.platformTexts.reset', 'Reset to default')}
            </Button>
          </Stack>
        </Stack>
      }
    />
  );
}
