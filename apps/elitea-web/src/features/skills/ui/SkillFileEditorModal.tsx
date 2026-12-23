import type { ReactNode } from 'react';
import { useEffect, useState } from 'react';

import Box from '@mui/material/Box';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import type { SkillPackageFile } from '../model/types';

export type PackageFolder = 'references' | 'scripts' | 'assets';

export interface SkillFileEditorModalProps {
  readonly open: boolean;
  readonly mode: 'create' | 'view';
  readonly file: SkillPackageFile | undefined;
  readonly initialText: string;
  readonly loading: boolean;
  readonly saving: boolean;
  readonly readOnly: boolean;
  readonly onClose: () => void;
  readonly onSave: (path: string, content: string) => Promise<void>;
  readonly onDownload: (file: SkillPackageFile) => void;
}

const FOLDERS: readonly PackageFolder[] = ['references', 'scripts', 'assets'];

function CreatePathRow({
  folder,
  relativeName,
  onFolderChange,
  onNameChange,
}: {
  readonly folder: PackageFolder;
  readonly relativeName: string;
  readonly onFolderChange: (next: PackageFolder) => void;
  readonly onNameChange: (next: string) => void;
}): ReactNode {
  return (
    <Box sx={pathRowSx}>
      <TextField
        select
        size="small"
        label={t('skills.files.folderLabel', 'Folder')}
        value={folder}
        onChange={(event) => onFolderChange(event.target.value as PackageFolder)}
        sx={folderSelectSx}
        slotProps={{ htmlInput: { 'data-testid': 'skill-file-folder-select' } }}
      >
        {FOLDERS.map((opt) => (
          <MenuItem key={opt} value={opt}>
            {opt}/
          </MenuItem>
        ))}
      </TextField>
      <TextField
        fullWidth
        size="small"
        label={t('skills.files.relativePath', 'File path')}
        placeholder={t('skills.files.relativePathPlaceholder', 'guide.md')}
        value={relativeName}
        onChange={(event) => onNameChange(event.target.value)}
        slotProps={{ htmlInput: { 'data-testid': 'skill-file-path-input' } }}
      />
    </Box>
  );
}

function EditorBody({
  loading,
  file,
  content,
  canEdit,
  onContentChange,
  onDownload,
}: {
  readonly loading: boolean;
  readonly file: SkillPackageFile | undefined;
  readonly content: string;
  readonly canEdit: boolean;
  readonly onContentChange: (next: string) => void;
  readonly onDownload: (file: SkillPackageFile) => void;
}): ReactNode {
  if (loading) return <Typography>{t('common.loading', 'Loading...')}</Typography>;
  if (file && !file.is_text) {
    return (
      <Box sx={binaryBoxSx}>
        <Typography variant="bodySmall">
          {t('skills.files.binaryPreviewNotice', 'Binary file ({{contentType}}, {{size}} bytes).', {
            contentType: file.content_type,
            size: file.size,
          })}
        </Typography>
        <BaseBtn variant="secondary" onClick={() => onDownload(file)}>
          {t('common.download', 'Download')}
        </BaseBtn>
      </Box>
    );
  }
  return (
    <TextField
      fullWidth
      multiline
      minRows={10}
      maxRows={20}
      label={t('skills.files.contentLabel', 'Content')}
      value={content}
      disabled={!canEdit}
      onChange={(event) => onContentChange(event.target.value)}
      slotProps={{ htmlInput: { 'data-testid': 'skill-file-content-input' } }}
    />
  );
}

function resolveEditorMeta(
  mode: 'create' | 'view',
  readOnly: boolean,
  file: SkillPackageFile | undefined,
  folder: PackageFolder,
  relativeName: string,
): { readonly isCreate: boolean; readonly canEdit: boolean; readonly title: string; readonly targetPath: string } {
  const isCreate = mode === 'create';
  const canEdit = !readOnly && (isCreate || Boolean(file?.is_text));
  const title = isCreate
    ? t('skills.files.newTitle', 'New package file')
    : (file?.path ?? t('skills.files.viewTitle', 'Package file'));
  const targetPath = isCreate ? `${folder}/${relativeName.trim().replace(/^\/+/, '')}` : (file?.path ?? '');
  return { isCreate, canEdit, title, targetPath };
}

export function SkillFileEditorModal({
  open,
  mode,
  file,
  initialText,
  loading,
  saving,
  readOnly,
  onClose,
  onSave,
  onDownload,
}: SkillFileEditorModalProps): ReactNode {
  const [folder, setFolder] = useState<PackageFolder>('references');
  const [relativeName, setRelativeName] = useState('');
  const [content, setContent] = useState(initialText);
  const [localError, setLocalError] = useState<string>();

  useEffect(() => {
    setContent(initialText);
    setLocalError(undefined);
    if (mode === 'create') setRelativeName('');
  }, [initialText, mode, file?.path, open]);

  const { isCreate, canEdit, title, targetPath } = resolveEditorMeta(mode, readOnly, file, folder, relativeName);

  const handleConfirm = (): void => {
    if (isCreate && relativeName.trim() === '') {
      setLocalError(t('skills.files.nameRequired', 'Enter a file name under the selected folder.'));
      return;
    }
    void onSave(targetPath, content).catch((err: unknown) => {
      setLocalError(serverErrorMessage(err, t('skills.files.saveError', 'Failed to save file.')));
    });
  };

  return (
    <BaseModal
      open={open}
      title={title}
      onClose={onClose}
      {...(canEdit ? { onConfirm: handleConfirm } : {})}
      actions={{ confirmText: t('common.save', 'Save'), confirming: saving }}
      content={
        <Box sx={modalColumnSx}>
          {isCreate && (
            <CreatePathRow
              folder={folder}
              relativeName={relativeName}
              onFolderChange={setFolder}
              onNameChange={setRelativeName}
            />
          )}
          <EditorBody
            loading={loading}
            file={file}
            content={content}
            canEdit={canEdit}
            onContentChange={setContent}
            onDownload={onDownload}
          />
          {localError && <Typography role="alert">{localError}</Typography>}
        </Box>
      }
    />
  );
}

const modalColumnSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1.5, pt: 1 };
const pathRowSx: SxProps<Theme> = { display: 'flex', gap: 1, alignItems: 'center' };
const folderSelectSx: SxProps<Theme> = { minWidth: 150 };
const binaryBoxSx: SxProps<Theme> = (theme: Theme) => ({
  p: 2,
  border: 1,
  borderColor: theme.vars.palette.role.border,
  borderRadius: theme.vars.shape.radiusMd,
  display: 'flex',
  flexDirection: 'column',
  alignItems: 'flex-start',
  gap: 1,
});
