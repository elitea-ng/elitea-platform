/**
 * The additional folders' product copy. The confirmation's statements are one
 * key group (`desktop.folders.v1.*`); `ADDITIONAL_FOLDERS_CONFIRMATION_VERSION`
 * is the version of that text which `additional_folder_add` sends. Changing a
 * statement means new keys and a new version: the host refuses an outdated one
 * (`confirmation_outdated`).
 */
import type { AdditionalFolder } from '@/shared/desktop/additionalFoldersIpc';
import { t } from '@/shared/i18n';

export const ADDITIONAL_FOLDERS_CONFIRMATION_VERSION = 1;

export const additionalFolderStatements = (): string[] => [
  t('desktop.folders.v1.read', 'The agent can read and search the files in it. Its file tools cannot create, change or delete files there.'),
  t('desktop.folders.v1.commands', 'A command that runs without a sandbox, in a trusted folder, runs as you: this read-only limit does not hold it.'),
  t('desktop.folders.v1.steer', 'Content that the agent reads there can steer what it asks to run. In a trusted folder, after such a read, the app asks about each command that no rule of yours allows, for the rest of the turn.'),
  t('desktop.folders.v1.keep', 'Task worktrees made from this folder can read it too. The permission stays until you remove it.'),
];

/** Why the agent cannot use a listed folder now; `null` while it can. */
export function inactiveText(folder: Pick<AdditionalFolder, 'active' | 'inactive_reason'>): string | null {
  if (folder.active) return null;
  switch (folder.inactive_reason) {
    case 'missing':
      return t('desktop.folders.inactiveMissing', 'Not in use: the folder is missing.');
    case 'moved':
      return t('desktop.folders.inactiveMoved', 'Not in use: the folder was moved or replaced. Remove it, then add it again.');
    case 'refused':
      return t('desktop.folders.inactiveRefused', 'Not in use: this folder is not allowed any more.');
    case null:
      // The list as a whole is not in use (the policy): the list's own note says why.
      return t('desktop.folders.inactive', 'Not in use.');
  }
}

/** A host refusal as the person reads it; the host's own message when it says more than a code can. */
export function folderErrorText(error: { code?: string; message: string }): string {
  switch (error.code) {
    case 'confirmation_outdated':
      return t('desktop.folders.outdated', 'This confirmation is out of date for the desktop app. Update the app, then try again.');
    case 'folders_not_allowed':
      return t('desktop.folders.notAllowed', 'Your organisation’s policy does not allow changes to additional folders here.');
    case 'pick_expired':
      return t('desktop.folders.expired', 'This choice expired. Close this window, then choose the folder again.');
    case 'too_many_folders':
      return t('desktop.folders.tooMany', 'This folder already has the most additional folders it can have. Remove one first.');
    case undefined:
    default:
      return error.message;
  }
}
