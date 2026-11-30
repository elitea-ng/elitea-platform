/**
 * Public API — a desktop folder's additional folders (read-only directories
 * outside it): the Thread settings row's content with its confirmation, and
 * Settings › Additional folders. Reached only from the `desktop` build's
 * modules.
 */
export { ThreadAdditionalFolders } from './ui/ThreadAdditionalFolders';
export { AdditionalFoldersList } from './ui/AdditionalFoldersList';
/** The desktop harness hands in its own client (`entries/desktop/devHarness.tsx`). */
export { AdditionalFoldersIpcProvider, useAdditionalFoldersOffered } from './model/useAdditionalFolders';
