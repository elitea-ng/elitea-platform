import type { ChangeEvent, ReactNode, RefObject } from 'react';
import { useMemo } from 'react';

import DeleteOutlineIcon from '@mui/icons-material/DeleteOutlineOutlined';
import DownloadOutlinedIcon from '@mui/icons-material/DownloadOutlined';
import DriveFileRenameOutlineIcon from '@mui/icons-material/DriveFileRenameOutline';
import NoteAddOutlinedIcon from '@mui/icons-material/NoteAddOutlined';
import UploadFileOutlinedIcon from '@mui/icons-material/UploadFileOutlined';
import VisibilityOutlinedIcon from '@mui/icons-material/VisibilityOutlined';
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import IconButton from '@mui/material/IconButton';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import type { SkillPackageFile } from '../model/types';
import type { PackageFolder } from './SkillFileEditorModal';

const FOLDERS: readonly PackageFolder[] = ['references', 'scripts', 'assets'];
const MAX_FILES = 500;
const MAX_TOTAL_BYTES = 30 * 1024 * 1024;

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${String(bytes)} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function groupByFolder(files: readonly SkillPackageFile[]): Record<PackageFolder, SkillPackageFile[]> {
  const map: Record<PackageFolder, SkillPackageFile[]> = { references: [], scripts: [], assets: [] };
  for (const file of files) {
    const root = file.path.split('/')[0] as PackageFolder;
    if (root in map) map[root].push(file);
  }
  return map;
}

function FolderFileRow({
  file,
  readOnly,
  onView,
  onDownload,
  onRename,
  onDelete,
}: {
  readonly file: SkillPackageFile;
  readonly readOnly: boolean;
  readonly onView: (file: SkillPackageFile) => void;
  readonly onDownload: (file: SkillPackageFile) => void;
  readonly onRename: (file: SkillPackageFile) => void;
  readonly onDelete: (file: SkillPackageFile) => void;
}): ReactNode {
  return (
    <Box sx={fileRowSx} data-testid="skill-file-row">
      <Box sx={fileMetaSx}>
        <Typography variant="bodyMedium">{file.path}</Typography>
        <Typography variant="bodySmall" color="textSecondary">
          {formatBytes(file.size)} · {file.content_type}
        </Typography>
      </Box>
      <Box sx={rowActionsSx}>
        <IconButton
          size="small"
          aria-label={t('skills.files.viewAction', 'View {{path}}', { path: file.path })}
          onClick={() => onView(file)}
        >
          <VisibilityOutlinedIcon fontSize="small" />
        </IconButton>
        <IconButton
          size="small"
          aria-label={t('skills.files.downloadAction', 'Download {{path}}', { path: file.path })}
          onClick={() => onDownload(file)}
        >
          <DownloadOutlinedIcon fontSize="small" />
        </IconButton>
        {!readOnly && (
          <>
            <IconButton
              size="small"
              aria-label={t('skills.files.renameAction', 'Rename {{path}}', { path: file.path })}
              onClick={() => onRename(file)}
            >
              <DriveFileRenameOutlineIcon fontSize="small" />
            </IconButton>
            <IconButton
              size="small"
              aria-label={t('skills.files.deleteAction', 'Delete {{path}}', { path: file.path })}
              onClick={() => onDelete(file)}
            >
              <DeleteOutlineIcon fontSize="small" />
            </IconButton>
          </>
        )}
      </Box>
    </Box>
  );
}

export function SkillFilesToolbar({
  filesCount,
  totalBytes,
  manifestSha256,
  readOnly,
  uploadFolder,
  busy,
  onFolderChange,
  onTriggerUpload,
  onNewFile,
  onUploadInput,
  uploadInputRef,
}: {
  readonly filesCount: number;
  readonly totalBytes: number;
  readonly manifestSha256: string | undefined;
  readonly readOnly: boolean;
  readonly uploadFolder: PackageFolder;
  readonly busy: boolean;
  readonly onFolderChange: (folder: PackageFolder) => void;
  readonly onTriggerUpload: () => void;
  readonly onNewFile: () => void;
  readonly onUploadInput: (event: ChangeEvent<HTMLInputElement>) => void;
  readonly uploadInputRef: RefObject<HTMLInputElement | null>;
}): ReactNode {
  return (
    <Box sx={toolbarSx}>
      <Box sx={summaryRowSx}>
        <Typography variant="headingSmall">{t('skills.files.title', 'Package files')}</Typography>
        <Chip size="small" label={`${String(filesCount)} / ${String(MAX_FILES)}`} />
        <Chip size="small" label={`${formatBytes(totalBytes)} / ${formatBytes(MAX_TOTAL_BYTES)}`} />
        {manifestSha256 && (
          <Tooltip title={manifestSha256}>
            <Chip size="small" label={`sha256:${manifestSha256.slice(0, 8)}`} />
          </Tooltip>
        )}
      </Box>
      {!readOnly && (
        <Box sx={actionsRowSx}>
          <TextField
            select
            size="small"
            label={t('skills.files.uploadFolder', 'Target folder')}
            value={uploadFolder}
            onChange={(event) => onFolderChange(event.target.value as PackageFolder)}
            sx={folderSelectSx}
            slotProps={{ htmlInput: { 'data-testid': 'skill-files-upload-folder' } }}
          >
            {FOLDERS.map((opt) => (
              <MenuItem key={opt} value={opt}>
                {opt}/
              </MenuItem>
            ))}
          </TextField>
          <BaseBtn
            variant="secondary"
            startIcon={<UploadFileOutlinedIcon />}
            disabled={busy}
            data-testid="skill-files-upload-button"
            onClick={onTriggerUpload}
          >
            {t('skills.files.uploadButton', 'Upload')}
          </BaseBtn>
          <BaseBtn
            variant="secondary"
            startIcon={<NoteAddOutlinedIcon />}
            disabled={busy}
            data-testid="skill-files-new-button"
            onClick={onNewFile}
          >
            {t('skills.files.newButton', 'New file')}
          </BaseBtn>
          <input
            ref={uploadInputRef}
            hidden
            multiple
            type="file"
            data-testid="skill-files-upload-input"
            onChange={onUploadInput}
          />
        </Box>
      )}
    </Box>
  );
}

export function SkillFilesFolderList({
  files,
  loading,
  readOnly,
  onView,
  onDownload,
  onRename,
  onDelete,
}: {
  readonly files: readonly SkillPackageFile[];
  readonly loading: boolean;
  readonly readOnly: boolean;
  readonly onView: (file: SkillPackageFile) => void;
  readonly onDownload: (file: SkillPackageFile) => void;
  readonly onRename: (file: SkillPackageFile) => void;
  readonly onDelete: (file: SkillPackageFile) => void;
}): ReactNode {
  const grouped = useMemo(() => groupByFolder(files), [files]);

  if (loading && files.length === 0) {
    return <Typography>{t('common.loading', 'Loading...')}</Typography>;
  }
  if (files.length === 0) {
    return (
      <Box sx={emptyBoxSx}>
        <Typography color="textSecondary">
          {t(
            'skills.files.empty',
            'No package files yet. Add supporting documents under references/, scripts/, or assets/.',
          )}
        </Typography>
      </Box>
    );
  }
  return (
    <Box sx={folderListSx}>
      {FOLDERS.map((folder) => {
        const folderFiles = grouped[folder];
        if (folderFiles.length === 0) return null;
        return (
          <Box key={folder} sx={folderCardSx}>
            <Typography variant="subtitle" sx={folderHeadingSx}>
              {t('skills.files.folderHeading', '{{folder}}/ ({{count}})', {
                folder,
                count: folderFiles.length,
              })}
            </Typography>
            {folderFiles.map((file) => (
              <FolderFileRow
                key={file.path}
                file={file}
                readOnly={readOnly}
                onView={onView}
                onDownload={onDownload}
                onRename={onRename}
                onDelete={onDelete}
              />
            ))}
          </Box>
        );
      })}
    </Box>
  );
}

export function SkillFileRenameModal({
  renaming,
  confirming,
  onChangePath,
  onClose,
  onConfirm,
}: {
  readonly renaming: { readonly file: SkillPackageFile; readonly nextPath: string } | undefined;
  readonly confirming: boolean;
  readonly onChangePath: (nextPath: string) => void;
  readonly onClose: () => void;
  readonly onConfirm: () => void;
}): ReactNode {
  return (
    <BaseModal
      open={renaming !== undefined}
      title={t('skills.files.renameTitle', 'Rename package file')}
      onClose={onClose}
      onConfirm={onConfirm}
      actions={{ confirmText: t('common.rename', 'Rename'), confirming }}
      content={
        renaming ? (
          <Box sx={{ pt: 1 }}>
            <TextField
              fullWidth
              size="small"
              label={t('skills.files.relativePath', 'File path')}
              value={renaming.nextPath}
              onChange={(event) => onChangePath(event.target.value)}
              slotProps={{ htmlInput: { 'data-testid': 'skill-file-rename-input' } }}
            />
          </Box>
        ) : null
      }
    />
  );
}

const toolbarSx: SxProps<Theme> = {
  display: 'flex',
  flexWrap: 'wrap',
  alignItems: 'center',
  justifyContent: 'space-between',
  gap: 1.5,
};
const summaryRowSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' };
const actionsRowSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' };
const folderSelectSx: SxProps<Theme> = { minWidth: 140 };
const emptyBoxSx: SxProps<Theme> = (theme: Theme) => ({
  p: 3,
  border: 1,
  borderColor: theme.vars.palette.role.border,
  borderRadius: theme.vars.shape.radiusMd,
  backgroundColor: theme.vars.palette.role.surface,
});
const folderListSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1.5 };
const folderCardSx: SxProps<Theme> = (theme: Theme) => ({
  border: 1,
  borderColor: theme.vars.palette.role.border,
  borderRadius: theme.vars.shape.radiusMd,
  overflow: 'hidden',
});
const folderHeadingSx: SxProps<Theme> = (theme: Theme) => ({
  px: 2,
  py: 1,
  backgroundColor: theme.vars.palette.role.surface,
  borderBottom: 1,
  borderColor: theme.vars.palette.role.border,
});
const fileRowSx: SxProps<Theme> = (theme: Theme) => ({
  px: 2,
  py: 1,
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  gap: 1,
  borderBottom: 1,
  borderColor: theme.vars.palette.role.border,
  '&:last-child': { borderBottom: 0 },
});
const fileMetaSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', minWidth: 0 };
const rowActionsSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 0.5, flexShrink: 0 };
