import type { ChangeEvent, ReactNode } from 'react';
import { useMemo, useRef, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { triggerBlobDownload } from '@/shared/lib/download';
import { DeleteEntityModal } from '@/shared/ui/DeleteEntityModal';

import { getSkillFile } from '../api/skillsApi';
import type { SkillPackageFile } from '../model/types';
import { useSkillFiles } from '../model/useSkillFiles';
import { SkillFileEditorModal, type PackageFolder } from './SkillFileEditorModal';
import { SkillFileRenameModal, SkillFilesFolderList, SkillFilesToolbar } from './SkillFilesListParts';

const EMPTY_FILES: readonly SkillPackageFile[] = [];
const CLOSED_EDITOR = { mode: 'view' as const, file: undefined, initialText: '', loading: false };
const MAX_PACKAGE_FILE_BYTES = 10 * 1024 * 1024;

export interface SkillFilesTabProps {
  readonly projectId: string;
  readonly skillId: string;
  readonly versionId: string | undefined;
  readonly manifestSha256?: string | undefined;
  readonly readOnly: boolean;
}

export function SkillFilesTab({
  projectId,
  skillId,
  versionId,
  manifestSha256,
  readOnly,
}: SkillFilesTabProps): ReactNode {
  const uploadInputRef = useRef<HTMLInputElement>(null);
  const [uploadFolder, setUploadFolder] = useState<PackageFolder>('references');
  const [error, setError] = useState<string>();
  const [editorState, setEditorState] = useState<{
    readonly mode: 'create' | 'view';
    readonly file: SkillPackageFile | undefined;
    readonly initialText: string;
    readonly loading: boolean;
  }>();
  const [renaming, setRenaming] = useState<{ readonly file: SkillPackageFile; readonly nextPath: string }>();
  const [deleting, setDeleting] = useState<SkillPackageFile>();

  const filesHook = useSkillFiles(projectId, skillId, versionId);
  const files = filesHook.list.data ?? EMPTY_FILES;
  const totalBytes = useMemo(() => files.reduce((acc, item) => acc + item.size, 0), [files]);

  if (!versionId) {
    return (
      <Typography sx={{ p: 2 }} color="textSecondary">
        {t('skills.files.saveSkillFirst', 'Save the skill first before managing package files.')}
      </Typography>
    );
  }

  const handleUpload = async (event: ChangeEvent<HTMLInputElement>): Promise<void> => {
    const selected = Array.from(event.target.files ?? []);
    event.target.value = '';
    setError(undefined);
    for (const file of selected) {
      if (file.size > MAX_PACKAGE_FILE_BYTES) {
        setError(t('skills.files.tooLarge', 'File exceeds the 10 MB per-file limit.'));
        break;
      }
      try {
        await filesHook.put.mutateAsync({ path: `${uploadFolder}/${file.name}`, payload: file });
      } catch (cause) {
        setError(serverErrorMessage(cause, t('skills.files.uploadError', 'Failed to upload package file.')));
        break;
      }
    }
  };

  const openFile = async (file: SkillPackageFile): Promise<void> => {
    setError(undefined);
    if (!file.is_text) {
      setEditorState({ mode: 'view', file, initialText: '', loading: false });
      return;
    }
    setEditorState({ mode: 'view', file, initialText: '', loading: true });
    try {
      const res = await getSkillFile(projectId, skillId, versionId, file.path);
      setEditorState({ mode: 'view', file, initialText: new TextDecoder().decode(res.data), loading: false });
    } catch (cause) {
      setEditorState(undefined);
      setError(serverErrorMessage(cause, t('skills.files.readError', 'Failed to read package file.')));
    }
  };

  const downloadFile = async (file: SkillPackageFile): Promise<void> => {
    try {
      const res = await getSkillFile(projectId, skillId, versionId, file.path);
      triggerBlobDownload(new Blob([res.data], { type: res.contentType }), file.path.split('/').pop() ?? 'file');
    } catch {
      setError(t('skills.files.downloadError', 'Failed to download package file.'));
    }
  };

  return (
    <Box sx={rootSx} data-testid="skill-files-tab">
      <SkillFilesToolbar
        filesCount={files.length}
        totalBytes={totalBytes}
        manifestSha256={manifestSha256}
        readOnly={readOnly}
        uploadFolder={uploadFolder}
        busy={filesHook.put.isPending}
        onFolderChange={setUploadFolder}
        onTriggerUpload={() => uploadInputRef.current?.click()}
        onNewFile={() => setEditorState({ mode: 'create', file: undefined, initialText: '', loading: false })}
        onUploadInput={(event) => void handleUpload(event)}
        uploadInputRef={uploadInputRef}
      />

      {readOnly && (
        <Typography variant="bodySmall" color="textSecondary">
          {t('skills.files.readOnlyNotice', 'Published versions and read-only skills cannot modify package files.')}
        </Typography>
      )}
      {error && <Typography role="alert">{error}</Typography>}

      <SkillFilesFolderList
        files={files}
        loading={filesHook.list.isFetching}
        readOnly={readOnly}
        onView={(file) => void openFile(file)}
        onDownload={(file) => void downloadFile(file)}
        onRename={(file) => setRenaming({ file, nextPath: file.path })}
        onDelete={setDeleting}
      />

      <SkillFileEditorModal
        open={editorState !== undefined}
        {...(editorState ?? CLOSED_EDITOR)}
        saving={filesHook.put.isPending}
        readOnly={readOnly}
        onClose={() => setEditorState(undefined)}
        onSave={async (targetPath, nextText) => {
          if (new TextEncoder().encode(nextText).length > MAX_PACKAGE_FILE_BYTES) {
            throw new Error(t('skills.files.tooLarge', 'File exceeds the 10 MB per-file limit.'));
          }
          await filesHook.put.mutateAsync({ path: targetPath, payload: nextText });
          setEditorState(undefined);
        }}
        onDownload={(file) => void downloadFile(file)}
      />

      <SkillFileRenameModal
        renaming={renaming}
        confirming={filesHook.rename.isPending}
        onChangePath={(nextPath) => {
          if (renaming) setRenaming({ ...renaming, nextPath });
        }}
        onClose={() => setRenaming(undefined)}
        onConfirm={() => {
          if (!renaming) return;
          void filesHook.rename
            .mutateAsync({ oldPath: renaming.file.path, newPath: renaming.nextPath })
            .then(() => setRenaming(undefined))
            .catch((cause: unknown) => {
              setError(serverErrorMessage(cause, t('skills.files.renameError', 'Failed to rename file.')));
            });
        }}
      />

      <DeleteEntityModal
        open={deleting !== undefined}
        name={deleting?.path ?? ''}
        confirming={filesHook.remove.isPending}
        onClose={() => setDeleting(undefined)}
        onConfirm={() => {
          if (!deleting) return;
          void filesHook.remove
            .mutateAsync(deleting.path)
            .then(() => setDeleting(undefined))
            .catch((cause: unknown) => {
              setError(serverErrorMessage(cause, t('skills.files.deleteError', 'Failed to delete file.')));
            });
        }}
      />
    </Box>
  );
}

const rootSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2, maxWidth: 960 };
