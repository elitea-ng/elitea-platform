import { describe, expect, it } from 'vitest';

import type { MarketplaceUpstreamReview, MarketplaceVersion } from '@/shared/api/generated/model';

import { forkSideForPublicCompare, offeredPublicVersions, publicSideData } from './comparePublic';
import type { AgentCompareData } from './compareVersions';

function version(id: string, overrides: Partial<MarketplaceVersion> = {}): MarketplaceVersion {
  return {
    id,
    name: id,
    state: 'available',
    release_notes: '',
    digest: '',
    published_at: '2026-01-01T00:00:00Z',
    requirements: {
      items: [
        { key: 'a', kind: 'toolkit', type: 'github', name: 'Repo', tools: [], has_write_tools: false },
        { key: 'b', kind: 'skill', type: 'Summarise', name: 'ignored', tools: [], has_write_tools: false },
      ],
      model_class: 'chat',
      tier: 'low',
      has_write_tools: false,
    },
    ...overrides,
  };
}

describe('offeredPublicVersions', () => {
  it('drops yanked and withdrawn versions, and keeps the one the fork came from', () => {
    const all = [
      version('ok'),
      version('yanked', { state: 'yanked' }),
      version('withdrawn', { withdrawn: true }),
      version('origin', { state: 'yanked' }),
      version('old', { state: 'deprecated' }),
    ];
    expect(offeredPublicVersions(all, 'origin').map((entry) => entry.id)).toEqual(['ok', 'origin', 'old']);
  });
});

describe('publicSideData', () => {
  it('reads the text fields of the review and pairs attachments by kind and name', () => {
    const review = {
      fields: [
        { key: 'instructions', theirs: 'Be brief' },
        { key: 'welcome_message', theirs: 'Hi' },
        { key: 'conversation_starters', theirs: ['One', 2, 'Two'] },
      ],
    } as unknown as MarketplaceUpstreamReview;
    const data = publicSideData(review, version('ok'));
    expect(data.instructions).toBe('Be brief');
    expect(data.welcomeMessage).toBe('Hi');
    expect(data.conversationStarters).toEqual(['One', 'Two']);
    expect(data.tools.map((tool) => `${tool.entityType}:${tool.id}`)).toEqual(['toolkit:Repo', 'skill:Summarise']);
  });

  it('is empty before anything has loaded', () => {
    expect(publicSideData(undefined, undefined)).toMatchObject({ instructions: '', tools: [], keepReadyModules: [] });
  });
});

describe('forkSideForPublicCompare', () => {
  it('pairs a fork attachment with the same toolkit of the public version', () => {
    const fork: AgentCompareData = {
      instructions: '',
      welcomeMessage: '',
      conversationStarters: [],
      keepReadyModules: ['web'],
      tools: [
        { id: '7', name: 'Repo', entityType: 'toolkit', keepReady: true },
        { id: '8', name: 'Flow', entityType: 'pipeline', keepReady: false },
      ],
    };
    const shaped = forkSideForPublicCompare(fork);
    expect(shaped.tools.map((tool) => `${tool.entityType}:${tool.id}`)).toEqual(['toolkit:Repo', 'agent:Flow']);
    expect(shaped.keepReadyModules).toEqual([]);
    expect(shaped.tools.every((tool) => !tool.keepReady)).toBe(true);
  });
});
