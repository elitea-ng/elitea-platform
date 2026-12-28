import { describe, expect, it } from 'vitest';

import { normalizeCredential, normalizeCredentialPage } from './normalizeCredential';

describe('normalizeCredential', () => {
  it('preserves the authorization UUID separately from the row id', () => {
    expect(normalizeCredential({ id: 'credential-uuid', type: 'openapi' }))
      .toEqual({ id: 'credential-uuid', type: 'openapi' });
  });
  it('maps every wire field to its camelCase entity counterpart', () => {
    const result = normalizeCredential({
      id: 'u1',
      type: 'openai',
      data: { base_url: 'https://x' },
      elitea_title: 'My Cred',
      label: 'Label',
      shared: true,
      section: 'llm',
      project_id: '00000042-0000-4000-8001-000000000000',
      is_pinned: true,
    });
    expect(result).toEqual({
      id: 'u1',
      type: 'openai',
      data: { base_url: 'https://x' },
      eliteaTitle: 'My Cred',
      label: 'Label',
      shared: true,
      section: 'llm',
      projectId: '00000042-0000-4000-8001-000000000000',
      isPinned: true,
    });
  });

  it('omits optional fields entirely when the wire object omits them (exactOptionalPropertyTypes safety)', () => {
    const result = normalizeCredential({ type: 'openai' });
    expect(Object.keys(result).sort()).toEqual(['id', 'type']);
  });
});

describe('normalizeCredentialPage', () => {
  it('normalizes items and the shared sub-page', () => {
    const result = normalizeCredentialPage({
      items: [{ id: 'a', type: 'openai' }],
      total: 1,
      limit: 20,
      offset: 0,
      shared: { items: [{ id: 'b', type: 'azure' }], total: 1 },
    });
    expect(result.items).toEqual([{ id: 'a', type: 'openai' }]);
    expect(result.shared).toEqual({ items: [{ id: 'b', type: 'azure' }], total: 1 });
  });

  it('omits shared when the wire response has none', () => {
    const result = normalizeCredentialPage({ items: [], total: 0, limit: 20, offset: 0 });
    expect(result.shared).toBeUndefined();
  });
});
