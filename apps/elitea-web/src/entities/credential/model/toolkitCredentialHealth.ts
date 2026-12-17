/**
 * Moved to `@elitea/client-core/toolkit` (libs/ts/client-core/src/toolkit) so
 * the mobile participants sheet (#4010) marks a toolkit by the same rule;
 * this file keeps the slice's import path and its tests.
 */
export {
  collectCredentialTitles,
  isToolkitCredentialMissing,
  readToolkitCredentialReference,
  type CredentialTitleSource,
  type ToolkitCredentialReference,
} from '@elitea/client-core/toolkit';
