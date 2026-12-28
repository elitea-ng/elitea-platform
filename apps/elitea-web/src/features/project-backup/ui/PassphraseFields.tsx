/**
 * The passphrase of an archive, typed twice when it is made and once when it is
 * read. The text says what a passphrase costs: nobody can recover a lost one.
 * It is never shown, stored or sent anywhere but in the body of the call.
 */
import { useId, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { PassphraseProblem } from '../model/passphrase';

export interface PassphraseFieldsProps {
  readonly passphrase: string;
  readonly onPassphrase: (value: string) => void;
  /** The confirmation. Absent when the archive is only read. */
  readonly confirmation?: string | undefined;
  readonly onConfirmation?: ((value: string) => void) | undefined;
  readonly minLength: number;
  /** The label says it is needed. */
  readonly required?: boolean | undefined;
  /** A line says it is recommended (private content is chosen). */
  readonly recommended?: boolean | undefined;
  readonly problem?: PassphraseProblem | 'required' | undefined;
  /** Tells that the passphrase of a file is asked, not made. */
  readonly forReading?: boolean | undefined;
}

function problemText(problem: PassphraseFieldsProps['problem'], minLength: number): string | undefined {
  if (problem === undefined) return undefined;
  switch (problem) {
    case 'short':
      return t('projectBackup.passphrase.tooShort', 'Use at least {{min}} characters.', { min: minLength });
    case 'mismatch':
      return t('projectBackup.passphrase.mismatch', 'The two passphrases are not the same.');
    case 'required':
      return t('projectBackup.passphrase.requiredProblem', 'A passphrase is needed for the chosen categories.');
  }
}

function fieldLabel(forReading: boolean, required: boolean): string {
  if (forReading) return t('projectBackup.passphrase.readLabel', 'Passphrase of the file (only if it is encrypted)');
  return required
    ? t('projectBackup.passphrase.requiredLabel', 'Passphrase (required)')
    : t('projectBackup.passphrase.optionalLabel', 'Passphrase (optional)');
}

export function PassphraseFields({
  passphrase,
  onPassphrase,
  confirmation,
  onConfirmation,
  minLength,
  required = false,
  recommended = false,
  problem,
  forReading = false,
}: PassphraseFieldsProps): ReactNode {
  const warningId = useId();
  const text = problemText(problem, minLength);
  const label = fieldLabel(forReading, required);
  return (
    <Box sx={columnSx} data-testid="backup-passphrase">
      <TextField
        type="password"
        size="small"
        autoComplete="new-password"
        label={label}
        value={passphrase}
        onChange={(event) => onPassphrase(event.target.value)}
        error={problem === 'short'}
        helperText={problem === 'mismatch' ? undefined : text}
        slotProps={{ htmlInput: { 'aria-describedby': forReading ? undefined : warningId, 'data-testid': 'backup-passphrase-input' } }}
      />
      {onConfirmation === undefined ? null : (
        <TextField
          type="password"
          size="small"
          autoComplete="new-password"
          label={t('projectBackup.passphrase.confirmLabel', 'Type the passphrase again')}
          value={confirmation ?? ''}
          onChange={(event) => onConfirmation(event.target.value)}
          error={problem === 'mismatch'}
          helperText={problem === 'mismatch' ? text : undefined}
          slotProps={{ htmlInput: { 'data-testid': 'backup-passphrase-confirm' } }}
        />
      )}
      {forReading ? null : (
        <Typography id={warningId} variant="bodySmall" sx={mutedSx} data-testid="backup-passphrase-warning">
          {t(
            'projectBackup.passphrase.cannotRecover',
            'A lost passphrase cannot be recovered. Nobody, including the administrators of the platform, can open the file without it.',
          )}
        </Typography>
      )}
      {recommended && !required ? (
        <Typography variant="bodySmall" sx={mutedSx} data-testid="backup-passphrase-recommended">
          {t('projectBackup.passphrase.recommended', 'A passphrase is recommended for the chosen categories: it encrypts the whole file.')}
        </Typography>
      ) : null}
    </Box>
  );
}

const columnSx = { display: 'flex', flexDirection: 'column', gap: 1.5 } as const;
const mutedSx = { color: 'role.textMuted' } as const;
