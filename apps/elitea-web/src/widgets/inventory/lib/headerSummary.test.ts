import { describe, expect, it } from 'vitest';

import type { InventorySource } from '@/entities/inventory';

import { headerSummary, toolkitDescription } from './headerSummary';

function row(overrides: Partial<InventorySource>): InventorySource {
  return {
    toolkitId: '00000001-0000-4000-8001-000000000000',
    name: 'repo',
    type: 'github',
    branch: '',
    filePatterns: '',
    excludePatterns: '',
    preset: '',
    autoRefresh: false,
    minIntervalMinutes: '',
    refreshReason: '',
    refreshCheckedAt: '',
    commitSha: '',
    indexedAt: '',
    status: 'completed',
    entityCount: 0,
    relationCount: 0,
    lastUpdated: '',
    errorMessage: '',
    ...overrides,
  };
}

describe('headerSummary', () => {
  it('knows nothing before the status read answered', () => {
    expect(headerSummary([row({}), row({ toolkitId: '00000002-0000-4000-8001-000000000000' })], false)).toEqual({
      loaded: false,
      sources: 2,
      entities: null,
      relations: null,
      lastCompletedRun: '',
      anyDone: false,
      running: false,
    });
  });

  it('adds the reported counts and takes the latest FINISHED run, read as UTC', () => {
    const summary = headerSummary(
      [
        row({ entityCount: 4, relationCount: 2, lastUpdated: '2026-12-15T08:00:00.000000' }),
        row({ toolkitId: '00000002-0000-4000-8001-000000000000', status: 'done', entityCount: 6, relationCount: 1, lastUpdated: '2026-12-16T09:30:00.250000' }),
        // A later run that did not finish is not the last COMPLETED one.
        row({ toolkitId: '00000003-0000-4000-8001-000000000000', status: 'error', entityCount: null, relationCount: null, lastUpdated: '2026-12-16T10:00:00' }),
      ],
      true,
    );
    expect(summary).toMatchObject({
      sources: 3,
      entities: 10,
      relations: 3,
      lastCompletedRun: '2026-12-16T09:30:00.250Z',
      anyDone: true,
    });
  });

  it('counts a removed source’s entities and run, but not the source', () => {
    // joinSources keeps such a row with no toolkit id; its entities stay in the graph.
    const summary = headerSummary(
      [
        row({ status: '', entityCount: null, relationCount: null }),
        row({ toolkitId: '', name: 'code', entityCount: 4, relationCount: 3, lastUpdated: '2026-12-16T08:00:00' }),
        row({ toolkitId: '', name: 'docs', entityCount: 2, relationCount: 2, lastUpdated: '2026-12-15T08:00:00' }),
      ],
      true,
    );
    expect(summary).toMatchObject({ sources: 1, entities: 6, relations: 5, lastCompletedRun: '2026-12-16T08:00:00.000Z' });
  });

  it('leaves a count no row reports unknown, and a finished run with no time without one', () => {
    // The e2e fixture's shape: removed sources reported Done with entity
    // counts, but no relation count and no timestamp.
    const summary = headerSummary(
      [
        row({ status: '', entityCount: null, relationCount: null }),
        row({ toolkitId: '', name: 'code', entityCount: 4, relationCount: null }),
        row({ toolkitId: '', name: 'docs', entityCount: 2, relationCount: null }),
      ],
      true,
    );
    expect(summary).toMatchObject({ entities: 6, relations: null, lastCompletedRun: '', anyDone: true });
  });

  it('keeps a timestamp that already names its zone', () => {
    expect(headerSummary([row({ lastUpdated: '2026-12-16T09:30:00+02:00' })], true).lastCompletedRun).toBe(
      '2026-12-16T07:30:00.000Z',
    );
  });

  it('says a run is under way and that none finished yet', () => {
    expect(headerSummary([row({ status: 'in_progress', lastUpdated: '2026-12-16T09:30:00' })], true)).toMatchObject({
      entities: 0,
      relations: 0,
      lastCompletedRun: '',
      anyDone: false,
      running: true,
    });
  });
});

describe('toolkitDescription', () => {
  it('reads a string description and nothing else', () => {
    expect(toolkitDescription({ description: '  Checkout services ' })).toBe('Checkout services');
    expect(toolkitDescription({ description: { text: 'x' } })).toBe('');
    expect(toolkitDescription({})).toBe('');
  });
});
