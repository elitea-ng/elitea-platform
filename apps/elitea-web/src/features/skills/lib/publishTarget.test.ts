import { describe, expect, it } from 'vitest';

import { publishTargetOf } from './publishTarget';
import type { SkillRecord } from '../model/types';

const GUID = '3f2c9e0a-1b2c-4d3e-8f4a-5b6c7d8e9f01';

describe('publishTargetOf', () => {
  it('keeps a GUID version from the route', () => {
    expect(publishTargetOf(undefined, '5', GUID).versionId).toBe(GUID);
  });

  it('keeps today\'s number version from the route as it is', () => {
    expect(publishTargetOf(undefined, '5', '9').versionId).toBe('9');
  });

  it('falls back to the version on screen, and has none when there is no version', () => {
    const skill = { version_details: { id: 12 } } as unknown as SkillRecord;
    expect(publishTargetOf(skill, '5', undefined).versionId).toBe(12);
    expect(publishTargetOf(undefined, '5', undefined).versionId).toBeUndefined();
  });
});
