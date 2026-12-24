import { describe, expect, it } from 'vitest';

import { selectAttachedSkills } from './agentSkillsApi';

describe('selectAttachedSkills with GUID ids', () => {
  it('keeps the GUID version an attached skill is at', () => {
    const skillId = '0b9f6a52-3c1e-4f0a-9d57-2a6c8e1b7d44';
    const versionId = '1c9f6a52-3c1e-4f0a-9d57-2a6c8e1b7d44';
    const rows = selectAttachedSkills({ data: { items: [{ id: skillId, name: 'Docs' }], skills: [{ skill_id: skillId, version_id: versionId }] } });
    expect(rows[0]?.version_id).toBe(versionId);
  });
});
