import { QueryClient } from '@tanstack/react-query';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';
import type { TurnStartRequest } from '@/shared/desktop/workspaceIpc';

import { server } from '../../test/setup';

import { rerouted, THREAD_FLOOR_STALE_MS, threadFloorQuery, withVersion } from './useSendPrompt';

const BASE = '/api/v2';
const globals = globalThis as unknown as Record<string, unknown>;

const coder = { id: '00000077-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000005-0000-4000-8001-000000000000', name: 'Coder' }, entity_settings: { version_id: '00000009-0000-4000-8001-000000000000' } };
const reviewer = { id: '00000088-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000006-0000-4000-8001-000000000000', name: 'Reviewer' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000', executor: 'cloud' } };
const detail = { id: '00000077-0000-4000-8001-000000000000', uuid: '00000077-0000-4000-8001-000000000000', name: 'fix it', meta: { floor: { policy: 'lead', lead_participant_id: '00000088-0000-4000-8001-000000000000' } }, participants: [coder, reviewer] };

/** Answers the thread's detail (`body`) and counts the reads, per conversation id. */
function serveThread(body: (id: string) => Record<string, unknown>): Record<string, number> {
  const reads: Record<string, number> = {};
  server.use(
    http.get(`${BASE}/elitea_core/conversation/prompt_lib/00000042-0000-4000-8001-000000000000/:id`, ({ params }) => {
      const id = String(params['id']);
      reads[id] = (reads[id] ?? 0) + 1;
      return HttpResponse.json(body(id));
    }),
  );
  return reads;
}

/** Answers `GET application` for agent 6 with `answer`, and counts the reads. */
function serveApplication(answer: () => Response): { reads: number } {
  const seen = { reads: 0 };
  server.use(
    http.get(`${BASE}/elitea_core/application/prompt_lib/00000042-0000-4000-8001-000000000000/00000006-0000-4000-8001-000000000000`, () => {
      seen.reads += 1;
      return answer();
    }),
  );
  return seen;
}

beforeEach(() => {
  resetConfigForTests();
  globals['elitea_ui_config'] = { vite_server_url: 'https://elitea.example', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
  resetConfigForTests();
  delete globals['elitea_ui_config'];
});

describe('threadFloorQuery (#1928)', () => {
  it('reads a thread once per send window, and again when asked for a fresh read', async () => {
    const reads = serveThread(() => detail);
    const client = new QueryClient();
    const query = threadFloorQuery('00000042-0000-4000-8001-000000000000', '00000077-0000-4000-8001-000000000000');

    const first = await client.query(query);
    await client.query(query);
    expect(reads['00000077-0000-4000-8001-000000000000']).toBe(1);
    expect(first.agents.map((agent) => agent.participantId)).toEqual(['00000077-0000-4000-8001-000000000000', '00000088-0000-4000-8001-000000000000']);
    expect(first.meta).toEqual(detail.meta);
    expect(query.staleTime).toBe(THREAD_FLOOR_STALE_MS);

    await client.query({ ...query, staleTime: 0 });
    expect(reads['00000077-0000-4000-8001-000000000000']).toBe(2);
  });

  it('keeps one copy per thread', async () => {
    const reads = serveThread(() => detail);
    const client = new QueryClient();
    await client.query(threadFloorQuery('00000042-0000-4000-8001-000000000000', '00000077-0000-4000-8001-000000000000'));
    await client.query(threadFloorQuery('00000042-0000-4000-8001-000000000000', '00000078-0000-4000-8001-000000000000'));
    expect(reads).toEqual({ '00000077-0000-4000-8001-000000000000': 1, '00000078-0000-4000-8001-000000000000': 1 });
  });
});

describe('withVersion (#1926)', () => {
  const unpinned = { addressed_to: ['00000088-0000-4000-8001-000000000000'], application_id: '00000006-0000-4000-8001-000000000000', version_id: null, participant_id: '00000088-0000-4000-8001-000000000000' };

  it('runs an unpinned agent on its default version', async () => {
    serveApplication(() => HttpResponse.json({ id: '00000006-0000-4000-8001-000000000000', name: 'Reviewer', versions: [{ id: '00000003-0000-4000-8001-000000000000', name: 'base' }] }));
    await expect(withVersion('00000042-0000-4000-8001-000000000000', unpinned)).resolves.toEqual({ ...unpinned, version_id: '00000003-0000-4000-8001-000000000000' });
  });

  it('keeps the address when the default version cannot be read, so the agent named still answers', async () => {
    serveApplication(() => HttpResponse.json({ error: 'down' }, { status: 503 }));
    await expect(withVersion('00000042-0000-4000-8001-000000000000', unpinned)).resolves.toEqual({ addressed_to: ['00000088-0000-4000-8001-000000000000'] });
    serveApplication(() => HttpResponse.json({ id: '00000006-0000-4000-8001-000000000000', name: 'Reviewer', versions: [] }));
    await expect(withVersion('00000042-0000-4000-8001-000000000000', unpinned)).resolves.toEqual({ addressed_to: ['00000088-0000-4000-8001-000000000000'] });
    await expect(withVersion('00000042-0000-4000-8001-000000000000', { application_id: '00000006-0000-4000-8001-000000000000', version_id: null, participant_id: '00000088-0000-4000-8001-000000000000' })).resolves.toEqual({});
  });

  it('leaves a pinned agent alone', async () => {
    const seen = serveApplication(() => HttpResponse.json({ id: '00000006-0000-4000-8001-000000000000', versions: [{ id: '00000003-0000-4000-8001-000000000000', name: 'base' }] }));
    await expect(withVersion('00000042-0000-4000-8001-000000000000', { ...unpinned, version_id: '00000010-0000-4000-8001-000000000000' })).resolves.toEqual({ ...unpinned, version_id: '00000010-0000-4000-8001-000000000000' });
    expect(seen.reads).toBe(0);
  });
});

describe('rerouted (#1931)', () => {
  const base: TurnStartRequest = { workspace_id: 'w', project_id: '00000042-0000-4000-8001-000000000000', conversation_id: '00000077-0000-4000-8001-000000000000', application_id: '00000005-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', prompt: 'fix it', plan_mode: false, mentions: [], skills: [] };
  const refused = { ...base, participant_id: '00000077-0000-4000-8001-000000000000' };

  it('does not resend a start that falls back to the agent the refused one was on', async () => {
    // The thread now reads one agent: the retry would be the composer's agent again, with no participant named.
    serveThread(() => ({ ...detail, meta: {}, participants: [coder] }));
    await expect(rerouted(new QueryClient(), refused, '00000042-0000-4000-8001-000000000000', '00000077-0000-4000-8001-000000000000', base)).resolves.toBeUndefined();
  });

  it('resends on the agent the thread now routes to', async () => {
    serveThread(() => detail);
    await expect(rerouted(new QueryClient(), refused, '00000042-0000-4000-8001-000000000000', '00000077-0000-4000-8001-000000000000', base)).resolves.toMatchObject({ application_id: '00000006-0000-4000-8001-000000000000', version_id: '00000010-0000-4000-8001-000000000000', participant_id: '00000088-0000-4000-8001-000000000000', cloud_agent: true });
  });
});
