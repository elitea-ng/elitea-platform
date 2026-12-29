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

  const ids = { projectId: '00000002-0000-4000-8001-000000000000', applicationId: '00000005-0000-4000-8001-000000000000', versionId: '00000009-0000-4000-8001-000000000000', toolkitId: '00000003-0000-4000-8001-000000000000', hasRelation: true } as const;

  // ADR-0073: a request that does not state Keep ready must not carry the key at all,
  // so the server leaves the stored value as it is (an older page, an attach, a tool selection).
  it('leaves keep_ready off the wire unless it is stated', async () => {
    await setToolkitRelation({ ...ids, selectedTools: ['a'] });
    expect(bodies[0]).not.toHaveProperty('keep_ready');
  });

  it('sends keep_ready when it is stated, true or false, and nothing about the selection', async () => {
    await setToolkitRelation({ ...ids, keepReady: true });
    await setToolkitRelation({ ...ids, keepReady: false });
    expect(bodies[0]).toMatchObject({ keep_ready: true });
    expect(bodies[1]).toMatchObject({ keep_ready: false });
    expect(bodies[0]).not.toHaveProperty('selected_tools');
  });
});
