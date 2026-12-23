import type { ChangeEvent, ReactNode } from 'react';
import { useRef, useState } from 'react';

import UploadFileOutlinedIcon from '@mui/icons-material/UploadFileOutlined';
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import { inspectSkillImportFile, MAX_IMPORT_FILE_BYTES, type SkillImportPreview } from '../lib/skillImport';

export interface SkillImportButtonProps {
  readonly isImporting: boolean;
  readonly onImport: (file: File) => Promise<void>;
}

function validateImportSelection(file: File): string | undefined {
  const lower = file.name.toLowerCase();
  if (!lower.endsWith('.md') && !lower.endsWith('.zip') && !lower.endsWith('.skill')) {
    return t('skills.import.onlySupported', 'Only .md, .zip, or .skill files can be imported.');
  }
  if (file.size > MAX_IMPORT_FILE_BYTES) {
    return t('skills.import.tooLarge', 'Import file exceeds the 32 MB limit.');
  }
  return undefined;
}

export function SkillImportButton({ isImporting, onImport }: SkillImportButtonProps): ReactNode {
  const inputRef = useRef<HTMLInputElement>(null);
  const [pending, setPending] = useState<{ readonly file: File; readonly preview: SkillImportPreview }>();
  const [error, setError] = useState<string>();

  const handleFile = async (event: ChangeEvent<HTMLInputElement>): Promise<void> => {
    const file = event.target.files?.[0];
    event.target.value = '';
    if (!file) return;
    const selectionError = validateImportSelection(file);
    if (selectionError) {
      setError(selectionError);
      return;
    }
    try {
      setPending({ file, preview: await inspectSkillImportFile(file) });
      setError(undefined);
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : t('skills.import.invalid', 'Invalid skill file.'));
    }
  };

  const handleConfirm = (): void => {
    if (!pending) return;
    void onImport(pending.file)
      .then(() => {
        setPending(undefined);
        setError(undefined);
      })
      .catch((cause: unknown) => {
        setPending(undefined);
        setError(serverErrorMessage(cause, t('skills.import.failed', 'Failed to import skill.')));
      });
  };

  return (
    <>
      <BaseBtn
        variant="secondary"
        startIcon={<UploadFileOutlinedIcon />}
        disabled={isImporting}
        data-testid="skill-import-button"
        onClick={() => inputRef.current?.click()}
      >
        {t('skills.import.button', 'Import')}
      </BaseBtn>
      <input
        ref={inputRef}
        hidden
        type="file"
        accept=".md,.zip,.skill,text/markdown,application/zip"
        data-testid="skill-import-input"
        onChange={(event) => {
          void handleFile(event);
        }}
      />
      {error && <Typography role="alert">{error}</Typography>}
      <BaseModal
        open={pending !== undefined}
        title={t('skills.import.title', 'Import skill')}
        onClose={() => setPending(undefined)}
        onConfirm={handleConfirm}
        actions={{
          confirmText: t('skills.import.confirm', 'Import'),
          confirming: isImporting,
        }}
        content={
          pending ? (
            <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
              <Typography variant="headingSmall">{pending.preview.name}</Typography>
              <Typography>{pending.preview.description}</Typography>
              <Typography variant="bodySmall">
                {t('skills.import.file', 'File')}: {pending.file.name}
              </Typography>
              {pending.preview.fileCount > 0 && pending.preview.kind === 'archive' && (
                <Typography variant="bodySmall">
                  {t('skills.import.packageFileCount', 'Included package files: {{count}}', {
                    count: pending.preview.fileCount,
                  })}
                </Typography>
              )}
              {pending.preview.instructions !== undefined && pending.preview.instructions !== '' && (
                <Box
                  component="section"
                  aria-labelledby="skill-import-instructions-label"
                  sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}
                >
                  <Typography
                    id="skill-import-instructions-label"
                    variant="bodySmall"
                  >
                    {t('skills.import.instructions', 'Instructions')}
                  </Typography>
                  <Box
                    component="pre"
                    tabIndex={0}
                    aria-labelledby="skill-import-instructions-label"
                    data-testid="skill-import-preview-instructions"
                    sx={instructionsSx}
                  >
                    {pending.preview.instructions}
                  </Box>
                </Box>
              )}
              {pending.preview.pluginSkills && pending.preview.pluginSkills.length > 0 && (
                <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, mt: 0.5 }}>
                  {pending.preview.pluginSkills.map((skillName) => (
                    <Chip key={skillName} size="small" label={skillName} />
                  ))}
                </Box>
              )}
            </Box>
          ) : null
        }
      />
    </>
  );
}

const instructionsSx: SxProps<Theme> = (theme) => ({
  m: 0,
  p: 1,
  maxHeight: 240,
  overflow: 'auto',
  whiteSpace: 'pre-wrap',
  overflowWrap: 'anywhere',
  fontFamily: theme.typography.fontFamily,
  fontSize: 'inherit',
  color: theme.vars.palette.role.codeText,
  backgroundColor: theme.vars.palette.role.codeBg,
  border: `1px solid ${theme.vars.palette.role.border}`,
  borderRadius: theme.vars.shape.radiusMd,
});
