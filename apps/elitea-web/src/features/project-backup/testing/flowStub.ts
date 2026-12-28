/** A `RestoreFlow` that stands still, for the stories of the restore dialog (issue 3920). */
import type { RestoreFlow } from '../model/useRestoreFlow';
import { PROJECT_ID } from './fixtures';

const nothing = (): void => undefined;

export function flowStub(overrides: Partial<RestoreFlow> = {}): RestoreFlow {
  return {
    step: 'source',
    source: undefined,
    chooseFile: nothing,
    chooseKept: nothing,
    needsPassphrase: false,
    passphrase: '',
    setPassphrase: nothing,
    previewing: false,
    previewError: undefined,
    runPreview: nothing,
    preview: undefined,
    selected: new Set(['definitions', 'agent_memory']),
    toggle: nothing,
    mode: 'new_project',
    setMode: nothing,
    name: 'Project A (restored)',
    setName: nothing,
    canStart: true,
    starting: false,
    startError: undefined,
    start: nothing,
    projectId: PROJECT_ID,
    job: undefined,
    jobError: undefined,
    canceling: false,
    cancelError: undefined,
    cancelJob: nothing,
    discardUpload: nothing,
    discarding: false,
    discardError: undefined,
    reset: nothing,
    back: nothing,
    busy: false,
    ...overrides,
  };
}
