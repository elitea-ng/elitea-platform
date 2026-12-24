import type { ChangeEvent, ReactNode } from 'react';
import { useRef } from 'react';

import UploadFileOutlinedIcon from '@mui/icons-material/UploadFileOutlined';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { useSkillImportFlow, type SkillImportFlowOptions } from '../model/useSkillImportFlow';
import { SkillImportDialog } from './SkillImportDialog';

export interface SkillImportButtonProps extends SkillImportFlowOptions {
  readonly isImporting: boolean;
}

/**
 * Import on the Skills page: pick a file, read it, ask which of its names the
 * project already holds, and open the dialog in its final state (#4508): the
 * plain preview, or the choice between Replace and a duplicate. The choice is
 * the server's to enforce; this only asks and says.
 */
export function SkillImportButton({ isImporting, projectId, onImport, onImported }: SkillImportButtonProps): ReactNode {
  const inputRef = useRef<HTMLInputElement>(null);
  const flow = useSkillImportFlow({ projectId, onImport, onImported });

  const handleFile = (event: ChangeEvent<HTMLInputElement>): void => {
    const file = event.target.files?.[0];
    event.target.value = '';
    if (file) void flow.begin(file);
  };

  return (
    <>
      <BaseBtn
        variant="secondary"
        startIcon={<UploadFileOutlinedIcon />}
        disabled={isImporting || flow.isChecking}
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
        onChange={handleFile}
      />
      {flow.error && <Typography role="alert">{flow.error}</Typography>}
      <SkillImportDialog
        pending={flow.pending}
        isSubmitting={flow.isSubmitting || isImporting}
        pickedId={flow.pickedId}
        onPick={flow.pick}
        onCancel={flow.cancel}
        onSubmit={flow.submit}
      />
    </>
  );
}
