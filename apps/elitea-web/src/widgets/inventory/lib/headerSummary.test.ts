import { describe, expect, it } from 'vitest';

import { headerSummary, toolkitDescription } from './headerSummary';

type StatusRow = NonNullable<Parameters<typeof headerSummary>[1]>[number];

function row(overrides: Partial<StatusRow>): StatusRow {
  return {
    source: 'github:1',
    status: 'completed',
    entityCount: 0,
    relationCount: 0,
    lastUpdated: '',
    errorMessage: '',
    ...overrides,
  };
}

describe('headerSummary', () => {
  it('counts nothing before the status read answered', () => {
    expect(headerSummary(2, null)).toEqual({ sources: 2, entities: null, relations: null, lastCompletedRun: '' });
  });

  it('adds the sources’ counts and takes the latest COMPLETED run, read as UTC', () => {
    const summary = headerSummary(3, [
      row({ entityCount: 4, relationCount: 2, lastUpdated: '2026-12-15T08:00:00.000000' }),
      row({ source: 'github:2', entityCount: 6, relationCount: 1, lastUpdated: '2026-12-16T09:30:00.250000' }),
      // A later run that did not complete is not the last COMPLETED one.
      row({ source: 'github:3', status: 'error', entityCount: null, lastUpdated: '2026-12-16T10:00:00' }),
    ]);
    expect(summary).toEqual({
      sources: 3,
      entities: 10,
      relations: 3,
      lastCompletedRun: '2026-12-16T09:30:00.250Z',
    });
  });

  it('keeps a timestamp that already names its zone', () => {
    expect(headerSummary(1, [row({ lastUpdated: '2026-12-16T09:30:00+02:00' })]).lastCompletedRun).toBe(
      '2026-12-16T07:30:00.000Z',
    );
  });

  it('reports no completed run for an inventory that never finished one', () => {
    expect(headerSummary(1, [row({ status: 'in_progress', lastUpdated: '2026-12-16T09:30:00' })])).toEqual({
      sources: 1,
      entities: 0,
      relations: 0,
      lastCompletedRun: '',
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
