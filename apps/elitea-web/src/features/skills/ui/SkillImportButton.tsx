import type { ChangeEvent, ReactNode } from 'react';
import { useRef, useState } from 'react';

import UploadFileOutlinedIcon from '@mui/icons-material/UploadFileOutlined';
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import { inspectSkillImportFile, type SkillImportPreview } from '../lib/skillImport';

export interface SkillImportButtonProps {
  readonly isImporting: boolean;
  readonly onImport: (file: File) => Promise<void>;
}

export function SkillImportButton({ isImporting, onImport }: SkillImportButtonProps): ReactNode {
  const inputRef = useRef<HTMLInputElement>(null);
  const [pending, setPending] = useState<{ readonly file: File; readonly preview: SkillImportPreview }>();
  const [error, setError] = useState<string>();

  const handleFile = async (event: ChangeEvent<HTMLInputElement>): Promise<void> => {
    const file = event.target.files?.[0];
    event.target.value = '';
    if (!file) return;
    const lower = file.name.toLowerCase();
    if (!lower.endsWith('.md') && !lower.endsWith('.zip') && !lower.endsWith('.skill')) {
      setError(t('skills.import.onlySupported', 'Only .md, .zip, or .skill files can be imported.'));
      return;
    }
    try {
      setPending({ file, preview: await inspectSkillImportFile(file) });
      setError(undefined);
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : t('skills.import.invalid', 'Invalid skill file.'));
    }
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
        onConfirm={() => {
          if (!pending) return;
          void onImport(pending.file).then(() => setPending(undefined));
        }}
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
