import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { attachSkill, detachSkill, fetchSkillVersions, switchSkillVersion } from './agentSkillsApi';

const PATH = '/api/v2/elitea_core/skill/prompt_lib/:projectId/:skillId';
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

// The server reads these ids as numbers and refuses "11"; an id the page holds as text goes out as a number.
describe('the agent-skill requests', () => {
  it('attach and detach send the version ids as numbers', async () => {
    await attachSkill('2', '7', '11', '70');
    await detachSkill('2', '7', '11');
    expect(bodies).toEqual([
      { has_relation: true, entity_version_id: 11, entity_type: 'agent', skill_version_id: 70 },
      { has_relation: false, entity_version_id: 11, entity_type: 'agent' },
    ]);
  });

  it('a version switch detaches and attaches with numbers', async () => {
    await switchSkillVersion('2', '7', '11', '70', '71');
    expect(bodies.map((body) => [body['has_relation'], body['entity_version_id'], body['skill_version_id']])).toEqual([
      [false, 11, undefined],
      [true, 11, 71],
    ]);
  });

  it('lists the versions of a skill in one form and keeps a GUID', async () => {
    const guid = '1c9f6a52-3c1e-4f0a-9d57-2a6c8e1b7d44';
    server.use(
      http.get(PATH, () => HttpResponse.json({ versions: [{ id: '70', name: 'base' }, { id: guid, name: 'next' }, { id: 'abc', name: 'bad' }] })),
    );
    expect(await fetchSkillVersions('2', 7)).toEqual([
      { id: 70, name: 'base' },
      { id: guid, name: 'next' },
    ]);
  });
});
