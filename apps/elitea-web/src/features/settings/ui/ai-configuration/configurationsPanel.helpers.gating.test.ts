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
    expect(computeProjectGating('7').canCreateConfiguration).toBe(true);
    expect(computeProjectGating('7', undefined).canCreateConfiguration).toBe(true);
    expect(computeProjectGating('7', true).canCreateConfiguration).toBe(true);
  });

  it('turns it off in a non-public project when the server says false', () => {
    expect(computeProjectGating('7', false).canCreateConfiguration).toBe(false);
  });

  it('never turns it off in the public project', () => {
    expect(computeProjectGating('1', false).canCreateConfiguration).toBe(true);
  });

  it('still honours the page\'s own setting', () => {
    pageSays(false);
    expect(computeProjectGating('7', true).canCreateConfiguration).toBe(false);
    expect(computeProjectGating('1', true).canCreateConfiguration).toBe(true);
  });
});
