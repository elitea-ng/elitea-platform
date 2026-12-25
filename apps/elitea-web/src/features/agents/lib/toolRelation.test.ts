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
  it('sends the agent and its version as the ids the page holds', async () => {
    await setToolkitRelation({ projectId: '00000002-0000-4000-8001-000000000000', applicationId: '00000005-0000-4000-8001-000000000000', versionId: '00000009-0000-4000-8001-000000000000', toolkitId: '00000003-0000-4000-8001-000000000000', hasRelation: true });
    expect(bodies[0]).toMatchObject({ entity_id: '00000005-0000-4000-8001-000000000000', entity_version_id: '00000009-0000-4000-8001-000000000000', has_relation: true });
  });
});
