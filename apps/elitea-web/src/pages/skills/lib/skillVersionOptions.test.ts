/**
 * #917 — the `SkillVersion` -> `AgentPipelineVersionOption` adapter. The
 * synthetic-id branch is the one that matters: a skill created client-side
 * has versions with no id at all, and the shared selector addresses rows by
 * an id, so an unmapped row would silently never match the selection.
 */
import { describe, expect, it } from 'vitest';

import type { SkillVersion } from '@/features/skills';

import { buildVersionKeyById, defaultVersionOptionId, selectedVersionOptionId, toSkillVersionOptions, versionOptionId } from './skillVersionOptions';

const V11 = '0000000b-0000-4000-8001-000000000000';
const V12 = '0000000c-0000-4000-8001-000000000000';

function version(overrides: Partial<SkillVersion> = {}): SkillVersion {
  return { name: 'base', instructions: '', tags: [], ...overrides };
}

const SAVED: readonly SkillVersion[] = [
  version({ id: V11, name: 'base', created_at: '2026-09-01T10:00:00Z' }),
  version({ id: V12, name: 'draft-v1', created_at: '2026-09-02T10:00:00Z', is_default: true, author: { id: '3', name: 'Ada', email: 'ada@example.com' } }),
];

describe('versionOptionId', () => {
  it('uses the wire id when there is one', () => {
    expect(versionOptionId(version({ id: V11 }), 0)).toBe(V11);
    expect(versionOptionId(version({ id: V12 }), 1)).toBe(V12);
  });

  it('falls back to a synthetic id for an unsaved version, which can never collide with a real id', () => {
    expect(versionOptionId(version(), 0)).toBe('unsaved-1');
    expect(versionOptionId(version({ id: '' }), 2)).toBe('unsaved-3');
  });
});

describe('toSkillVersionOptions', () => {
  it('carries the fields the shared selector renders — timestamp, default flag and creator', () => {
    const [base, draft] = toSkillVersionOptions(SAVED);
    expect(base).toEqual({ id: V11, name: 'base', created_at: '2026-09-01T10:00:00Z' });
    expect(draft?.is_default).toBe(true);
    expect(draft?.author).toEqual({ id: '3', name: 'Ada', email: 'ada@example.com' });
  });
});

describe('buildVersionKeyById', () => {
  it('maps a picked option back to the key the editor navigates by', () => {
    const map = buildVersionKeyById(SAVED);
    expect(map.get(V11)).toBe(V11);
    expect(map.get(V12)).toBe(V12);
  });

  it('maps an unsaved version back to its NAME, the key `skillVersionKey` gives it', () => {
    expect(buildVersionKeyById([version({ name: 'fresh' })]).get('unsaved-1')).toBe('fresh');
  });
});

describe('defaultVersionOptionId / selectedVersionOptionId', () => {
  it('names the default version, and nothing when no version claims it', () => {
    expect(defaultVersionOptionId(SAVED)).toBe(V12);
    expect(defaultVersionOptionId([version({ id: V11 })])).toBeUndefined();
  });

  it('resolves the open version by its key, and answers undefined for a key no version has', () => {
    expect(selectedVersionOptionId(SAVED, V12)).toBe(V12);
    expect(selectedVersionOptionId(SAVED, 'nope')).toBeUndefined();
  });
});
