import { beforeEach, describe, expect, it, vi } from 'vitest';

import * as runtimeConfig from '@/shared/config';

import { computeProjectGating } from './configurationsPanel.helpers';

function pageSays(allowProjectOwnLlms: unknown): void {
  vi.spyOn(runtimeConfig, 'getConfig').mockReturnValue({
    status: 'ok',
    config: { vite_server_url: 'https://elitea.example.test/api/v2', vite_base_uri: '/', vite_public_project_id: '1', allow_project_own_llms: allowProjectOwnLlms },
  });
}

describe('computeProjectGating and the server\'s allow_project_own_llms (#4234)', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    pageSays(true);
  });

  it('keeps the button when the server says nothing or says yes', () => {
    expect(computeProjectGating(false, true).canCreateConfiguration).toBe(true);
    expect(computeProjectGating(false, true, undefined).canCreateConfiguration).toBe(true);
    expect(computeProjectGating(false, true, true).canCreateConfiguration).toBe(true);
  });

  it('turns it off in a non-public project when the server says false', () => {
    expect(computeProjectGating(false, true, false).canCreateConfiguration).toBe(false);
  });

  it('never turns it off in the public project', () => {
    expect(computeProjectGating(true, true, false).canCreateConfiguration).toBe(true);
  });

  it('offers the public project only once the server has said which one it is', () => {
    expect(computeProjectGating(true, false, false).canCreateConfiguration).toBe(false);
  });

  it('still honours the page\'s own setting', () => {
    pageSays(false);
    expect(computeProjectGating(false, true, true).canCreateConfiguration).toBe(false);
    expect(computeProjectGating(true, true, true).canCreateConfiguration).toBe(true);
  });
});
