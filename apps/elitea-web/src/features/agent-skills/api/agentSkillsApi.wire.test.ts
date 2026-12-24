import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { attachSkill, detachSkill, fetchSkillVersions, switchSkillVersion } from './agentSkillsApi';

const PATH = '/api/v2/elitea_core/skill/prompt_lib/:projectId/:skillId';
const P = '254d24d7-d582-43db-8eba-218657890e39';
const SKILL = '0acf31b0-f480-4d3a-bf3e-0d86c54029af';
const ENTITY_VERSION = '3dcfb7c9-4355-4923-882a-98f74d764040';
const SKILL_VERSION = '25c8c0e2-1ed1-4d07-8ee6-0a0b503ce8c9';
const NEXT_SKILL_VERSION = '1c9f6a52-3c1e-4f0a-9d57-2a6c8e1b7d44';
let bodies: Record<string, unknown>[] = [];

beforeEach(() => {
  bodies = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.patch(PATH, async ({ request }) => {
      bodies.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({ ok: true });
    }),
  );
});
afterEach(() => resetGeneratedClient());

// The ids go out as the GUIDs the page holds, as text.
describe('the agent-skill requests', () => {
  it('attach and detach send the version ids as GUID text', async () => {
    await attachSkill(P, SKILL, ENTITY_VERSION, SKILL_VERSION);
    await detachSkill(P, SKILL, ENTITY_VERSION);
    expect(bodies).toEqual([
      { has_relation: true, entity_version_id: ENTITY_VERSION, entity_type: 'agent', skill_version_id: SKILL_VERSION },
      { has_relation: false, entity_version_id: ENTITY_VERSION, entity_type: 'agent' },
    ]);
  });

  it('a version switch detaches and attaches with GUID text', async () => {
    await switchSkillVersion(P, SKILL, ENTITY_VERSION, SKILL_VERSION, NEXT_SKILL_VERSION);
    expect(bodies.map((body) => [body['has_relation'], body['entity_version_id'], body['skill_version_id']])).toEqual([
      [false, ENTITY_VERSION, undefined],
      [true, ENTITY_VERSION, NEXT_SKILL_VERSION],
    ]);
  });

  it('lists the versions of a skill and drops an id that is not a GUID', async () => {
    server.use(
      http.get(PATH, () =>
        HttpResponse.json({ versions: [{ id: SKILL_VERSION, name: 'base' }, { id: NEXT_SKILL_VERSION, name: 'next' }, { id: '70', name: 'old' }, { id: 'abc', name: 'bad' }] }),
      ),
    );
    expect(await fetchSkillVersions(P, SKILL)).toEqual([
      { id: SKILL_VERSION, name: 'base' },
      { id: NEXT_SKILL_VERSION, name: 'next' },
    ]);
  });
});
