import { describe, expect, it } from 'vitest';

import { isLastUsed } from './useAgentSelection';

describe('isLastUsed', () => {
  it('keeps a saved selection whose project id is a GUID', () => {
    const projectId = '0b9f6a52-3c1e-4f0a-9d57-2a6c8e1b7d44';
    expect(isLastUsed({ projectId, agentId: 'a', versionId: 'v' })).toEqual({ projectId, agentId: 'a', versionId: 'v' });
  });

  it('keeps the project id as the GUID text and drops junk, an old number too', () => {
    expect(isLastUsed({ projectId: '00000007-0000-4000-8001-000000000000', agentId: 'a', versionId: 'v' })?.projectId).toBe('00000007-0000-4000-8001-000000000000');
    expect(isLastUsed({ projectId: '00000007-0000-4000-8001-000000000000', agentId: 'a', versionId: 'v' })).toBeUndefined();
    expect(isLastUsed({ projectId: 'abc', agentId: 'a', versionId: 'v' })).toBeUndefined();
  });
});
