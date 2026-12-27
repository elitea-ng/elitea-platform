/**
 * The turn of the console assistant, answered from the browser: a journey or a
 * picture that needs a turn without a model serves the start of a turn and its
 * events here. The opening and the closing of the panel are not served: a
 * journey runs them against the stack, and a picture serves them itself
 * (`stubAssistantPanel`).
 */
import type { Page, Route } from '@playwright/test';

const PROJECT = '7a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
const EXECUTION = '5c1f0a2e-9b3d-4e7f-8a6b-1d2c3e4f5a6b';

export interface ScriptedPlan {
  readonly id: string;
  readonly summary: string;
  readonly steps: readonly { readonly summary: string; readonly danger?: string }[];
  readonly expiresAt: string;
}

function sse(frames: readonly Record<string, unknown>[]): string {
  return frames
    .map((frame, index) => `id: ${String(index + 1)}\nevent: execution.node_event\ndata: ${JSON.stringify(frame)}\n\n`)
    .join('');
}

/** Answers every turn with a sentence, a plan tool result and a last sentence. */
export async function stubAssistantTurn(page: Page, plan: ScriptedPlan): Promise<void> {
  const frames = [
    { type: 'agent_llm_chunk', content: 'I made a plan. ' },
    {
      type: 'agent_tool_end',
      response_metadata: {
        tool_name: 'plan_set_budget',
        tool_output: JSON.stringify({
          plan_id: plan.id,
          state: 'ready',
          summary: plan.summary,
          steps: plan.steps.map((step) => ({ ...step, status: 'not_run' })),
          expires_at: plan.expiresAt,
          console_url: 'https://example.invalid/not-followed',
        }),
      },
    },
    {
      type: 'agent_llm_chunk',
      content: 'Review it on its page: [Plan](/console/plans/' + plan.id + '). ![chart](https://example.invalid/p.png)',
    },
    { type: 'agent_response', content: '' },
  ];
  await page.route('**/api/v2/console/assistant/panels/*/turns', (route: Route) =>
    route.fulfill({
      status: 202,
      json: {
        turn_id: '0b7d4c1e-3f52-4a86-9d10-5e6f7a8b9c0d',
        execution_id: EXECUTION,
        events_url: `/api/v2/console/assistant/turns/${PROJECT}/${EXECUTION}/events`,
      },
    }),
  );
  await page.route(`**/api/v2/console/assistant/turns/${PROJECT}/${EXECUTION}/events`, (route: Route) =>
    route.fulfill({
      status: 200,
      headers: { 'content-type': 'text/event-stream', 'cache-control': 'no-store' },
      body: sse(frames),
    }),
  );
}

/** Opens and closes a panel without a server: for a picture. The capability document is the real one with the single field that shows the button. */
export async function stubAssistantPanel(page: Page): Promise<void> {
  await page.route('**/api/v2/console/capabilities', async (route: Route) => {
    const response = await route.fetch();
    const body = (await response.json()) as Record<string, unknown>;
    await route.fulfill({ response, json: { ...body, assistant_available: true } });
  });
  await page.route('**/api/v2/console/assistant/panels', (route: Route) =>
    route.fulfill({
      status: 201,
      json: {
        panel_id: '6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b',
        expires_at: new Date(Date.now() + 900_000).toISOString(),
        personal_data: 'hidden',
      },
    }),
  );
  await page.route('**/api/v2/console/assistant/panels/*', (route: Route) =>
    route.request().method() === 'DELETE' ? route.fulfill({ status: 204 }) : route.fallback(),
  );
}
