import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { setToolkitRelation } from './toolRelation';

let bodies: Record<string, unknown>[] = [];
beforeEach(() => {
  bodies = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.patch('/api/v2/elitea_core/tool/prompt_lib/:projectId/:toolkitId', async ({ request }) => {
      bodies.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({ ok: true });
    }),
  );
});
afterEach(() => resetGeneratedClient());

describe('setToolkitRelation', () => {
  it('sends the agent and its version as numbers when the page holds them as text', async () => {
    await setToolkitRelation({ projectId: '2', applicationId: '5', versionId: '9', toolkitId: '3', hasRelation: true });
    expect(bodies[0]).toMatchObject({ entity_id: 5, entity_version_id: 9, has_relation: true });
  });
});
