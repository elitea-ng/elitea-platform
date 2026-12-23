import { describe, expect, it } from 'vitest';

import {
  getPipelineId,
  pipelineDisplayName,
  pipelineViewMode,
} from './pipelineEditorViewState';

describe('getPipelineId', () => {
  it('prefers entity_meta.id', () => {
    expect(getPipelineId({ entity_meta: { id: 'a' }, id: 'b', meta: { id: 'c' } })).toBe('a');
  });

  it('falls back to id when entity_meta.id is absent', () => {
    expect(getPipelineId({ id: 'b', meta: { id: 'c' } })).toBe('b');
  });

  it('falls back to meta.id when neither entity_meta.id nor id are present', () => {
    expect(getPipelineId({ meta: { id: 'c' } })).toBe('c');
  });

  it('returns undefined for null/undefined pipeline', () => {
    expect(getPipelineId(null)).toBeUndefined();
    expect(getPipelineId(undefined)).toBeUndefined();
  });
});

describe('pipelineViewMode', () => {
  it('maps canEditIt to Owner/Public', () => {
    expect(pipelineViewMode(true)).toBe('Owner');
    expect(pipelineViewMode(false)).toBe('Public');
  });
});

describe('pipelineDisplayName', () => {
  it('prefers meta.name, then name, then the fallback', () => {
    expect(pipelineDisplayName({ meta: { name: 'Meta name' }, name: 'Plain name' })).toBe('Meta name');
    expect(pipelineDisplayName({ name: 'Plain name' })).toBe('Plain name');
    expect(pipelineDisplayName({}, 'Unnamed Pipeline')).toBe('Unnamed Pipeline');
    expect(pipelineDisplayName(null, 'Unnamed Pipeline')).toBe('Unnamed Pipeline');
  });
});
