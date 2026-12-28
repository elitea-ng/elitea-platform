import { describe, expect, it } from 'vitest';
import { http, HttpResponse } from 'msw';

import { configureGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { listSteering, newSteeringKey, queueSteering } from './steeringApi';

describe('steeringApi target_call_id routing', () => {
  it('omits target_call_id for root steering and passes it for child subagent steering', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });

    const postedBodies: unknown[] = [];
    const listUrls: string[] = [];

    server.use(
      http.post('*/elitea_core/task/prompt_lib/00000007-0000-4000-8001-000000000000/resp-1/steering', async ({ request }) => {
        const body = (await request.json()) as { content: string; target_call_id?: string };
        postedBodies.push(body);
        return HttpResponse.json(
          {
            id: body.target_call_id ? 'steer-child-1' : 'steer-root-1',
            response_message_id: 'resp-1',
            target_call_id: body.target_call_id ?? null,
            state: 'pending',
            content: body.content,
            revision: 1,
          },
          { status: 202 },
        );
      }),
      http.get('*/elitea_core/task/prompt_lib/00000007-0000-4000-8001-000000000000/resp-1/steering', ({ request }) => {
        listUrls.push(request.url);
        const url = new URL(request.url);
        const callId = url.searchParams.get('target_call_id');
        return HttpResponse.json({
          items: [
            {
              id: 'steer-child-1',
              response_message_id: 'resp-1',
              target_call_id: callId,
              state: 'injected',
              content: 'focus on auth',
              revision: 2,
            },
          ],
        });
      }),
    );

    const rootResult = await queueSteering({ projectId: '00000007-0000-4000-8001-000000000000', responseMessageId: 'resp-1' }, 'stay concise', newSteeringKey());
    expect(rootResult.ok).toBe(true);
    if (rootResult.ok) {
      expect(rootResult.item?.targetCallId).toBeNull();
    }

    const childResult = await queueSteering({ projectId: '00000007-0000-4000-8001-000000000000', responseMessageId: 'resp-1' }, 'focus on auth', newSteeringKey(), 'call-sub-1');
    expect(childResult.ok).toBe(true);
    if (childResult.ok) {
      expect(childResult.item?.targetCallId).toBe('call-sub-1');
    }

    expect(postedBodies).toEqual([
      { content: 'stay concise' },
      { content: 'focus on auth', target_call_id: 'call-sub-1' },
    ]);

    const listed = await listSteering({ projectId: '00000007-0000-4000-8001-000000000000', responseMessageId: 'resp-1' }, undefined, 'call-sub-1');
    expect(listed).toHaveLength(1);
    expect(listed[0]?.targetCallId).toBe('call-sub-1');
    expect(listUrls[0]).toContain('target_call_id=call-sub-1');
  });
});
