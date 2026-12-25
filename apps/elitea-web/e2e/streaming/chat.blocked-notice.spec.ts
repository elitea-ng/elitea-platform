/**
 * ONE BLOCKED NOTICE FOR EVERY KIND OF REFUSAL (ADR-0058 decision 10, story
 * E6.3, issue 2423) against FIXTURE frames and a FIXTURE notices route.
 *
 * WHY A FIXTURE. No offline stack can make every control refuse on demand
 * (a guardrail block, a throttle, a budget, a run cap, a suspension, an
 * egress refusal, a rejected approval), and Main sends the typed notice only
 * from E6.1b and E6.9 on. So each journey creates a real conversation, serves
 * its message list with one streaming answer, serves the answer's run events
 * with the failure frame a worker sends (`error`, with
 * `response_metadata.blocked_notice`), and serves the guardrail notices route
 * with `blocked_notices`. Every notice is a `v2.yaml` example
 * (`e2e/fixtures/blockedNoticeExamples.ts`, held equal to the contract by a
 * unit test): the frame carries it without its reference, as Main writes the
 * frame before the refusal's signal exists, and the route answers it with the
 * reference.
 *
 * What it proves in a real browser, once per kind: the notice shows the
 * kind's text, the support reference and its copy button (the rejected
 * approval's example has no reference, and its journey proves there is no
 * copy button), and the wait of a throttle. It never shows a detector, a
 * label or a score: each journey plants markers in the old notice fields of
 * the route (the guardrail entry, the detector, the labels) and in the
 * failure text, and asserts none of them reaches the page.
 */
import { testGuid } from '../../scripts/lib/test-guids.mjs';
import { test, expect, type Page } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import { AUTOTEST_PREFIX, createConversation, deleteConversation, readCallerPersonalProjectId } from '../fixtures/api';
import { BLOCKED_NOTICE_EXAMPLES } from '../fixtures/blockedNoticeExamples';
import { chatIds, chatPath } from '../fixtures/chatAddress';

const USER_ID = '00000000-0000-4000-8000-000000002423';
const ANSWER_ID = '00000000-0000-4000-8000-000000002424';
const EXECUTION_ID = 'e2e0blockednotice000000000000001';

/** The answer's run events, the stream the page reattaches to. */
const EVENTS_URL = /\/api\/v2\/executions\/.*\/events/;

/** Strings a refusal notice must never show. */
const MARKERS = { entry: 'entry-marker-q7x2', detector: 'detector-marker-z3k9', label: 'label-marker-w4n8', score: '0.123456789' };

/** The kinds, each with its example and the headline client-core words it with. */
const JOURNEYS: readonly { readonly example: string; readonly text: string }[] = [
  { example: 'BlockedNoticeGuardrailInput', text: 'Your message was blocked by a content guardrail.' },
  { example: 'BlockedNoticeToolDenied', text: 'A tool call was refused by policy.' },
  { example: 'BlockedNoticeApprovalRejected', text: 'A tool call was not approved.' },
  { example: 'BlockedNoticeRateLimited', text: 'Too many requests right now.' },
  { example: 'BlockedNoticeBudgetExceeded', text: 'The usage budget for this work is used up.' },
  { example: 'BlockedNoticeSuspended', text: 'This agent is suspended.' },
  { example: 'BlockedNoticeCapReached', text: 'The run stopped at its limit.' },
  { example: 'BlockedNoticeEgressRefused', text: 'A connection to an outside address was refused.' },
  { example: 'BlockedNoticeAccessDenied', text: 'You do not have access to this.' },
];

function transcript(conversationId: string) {
  return {
    items: [
      { id: testGuid(9201), uid: USER_ID, role: 'user', content: 'Do the thing', conversation_id: conversationId, created_at: '2026-12-06T10:00:00Z' },
      { id: testGuid(9202), uid: ANSWER_ID, role: 'assistant', content: '', conversation_id: conversationId, created_at: '2026-12-06T10:00:01Z', is_streaming: true, task_id: EXECUTION_ID, metadata: {} },
    ],
    total: 2,
    page: 0,
    page_size: 50,
    total_pages: 1,
  };
}

/** The failure frame: the notice without its reference, and a failure text holding the markers. */
function failureEvents(conversationId: string, notice: Readonly<Record<string, unknown>>): string {
  const { reference: _reference, ...frameNotice } = notice;
  const data = {
    type: 'error',
    stream_id: conversationId,
    message_id: ANSWER_ID,
    content: `refused by ${MARKERS.entry} / ${MARKERS.detector} (${MARKERS.label}, score ${MARKERS.score})`,
    sio_event: 'chat_predict',
    response_metadata: { blocked_notice: frameNotice },
  };
  return `id: 1\nevent: execution.node_event\ndata: ${JSON.stringify(data)}\n\n`;
}

/** The notices route: the typed notice with its reference, and an old notice holding the markers. */
function noticesAnswer(notice: Readonly<Record<string, unknown>>) {
  return {
    run_id: EXECUTION_ID,
    notices: [{
      kind: 'blocked', stage: 'input', action: 'block', guardrail: MARKERS.entry, detector: MARKERS.detector,
      labels: [MARKERS.label, `score:${MARKERS.score}`], requests: 1, first_seen_at: '2026-12-06T10:00:01Z',
    }],
    blocked_notices: [notice],
  };
}

async function serve(page: Page, projectId: string, conversationId: string, notice: Readonly<Record<string, unknown>>): Promise<void> {
  await page.route(chatPath(await chatIds(page.request, conversationId, projectId), 'messages'), (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(transcript(conversationId)) }),
  );
  await page.route(/\/elitea_core\/message_traces\/prompt_lib\//, (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ rows: [], total: 0 }) }),
  );
  await page.route(/\/elitea_core\/guardrail_notices\/prompt_lib\//, (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(noticesAnswer(notice)) }),
  );
  await page.route(EVENTS_URL, (route) =>
    route.fulfill({ status: 200, contentType: 'text/event-stream', body: failureEvents(conversationId, notice) }),
  );
}

test.describe('blocked notice in the chat (fixture)', () => {
  // The chat-stream persona works in its own project, as every journey of
  // this lane does (chat.artifacts-image-read, chat.agent-turns): the
  // default project grants it no conversation create.
  let projectId = '';
  let conversationId = '';

  test.beforeEach(async ({ request }) => {
    projectId = await readCallerPersonalProjectId(request);
    expect(projectId, 'this persona works in its own project').not.toBe('');
    conversationId = await createConversation(request, `${AUTOTEST_PREFIX}blocked-notice-${Date.now()}`, projectId);
  });

  test.afterEach(async ({ request }) => {
    if (conversationId !== '') await deleteConversation(request, conversationId, projectId).catch(() => {});
    conversationId = '';
  });

  for (const { example, text } of JOURNEYS) {
    const notice = BLOCKED_NOTICE_EXAMPLES[example] ?? {};
    test(`${String(notice['kind'])}: the kind's text, the reference and nothing of the detector`, async ({ page }) => {
      await serve(page, projectId, conversationId, notice);
      // The explicit signal that the page reattached to the answer's stream:
      // the faked events request. Asserting on the card before it raced the
      // reattach, which a page whose project resolved after the transcript
      // used to skip for good (issue 2423 follow-up).
      await Promise.all([page.waitForRequest(EVENTS_URL), page.goto(`${BASE_URL}/app/chat/${conversationId}`)]);

      const card = page.getByTestId('blocked-notice').first();
      await expect(card).toContainText(text, { timeout: 20_000 });
      await expect(card).toHaveAttribute('data-kind', String(notice['kind']));
      const reference = notice['reference'];
      if (typeof reference === 'string') {
        // The route's answer replaces the frame's notice and adds the reference.
        await expect(card.getByTestId('blocked-notice-reference')).toHaveText(`Reference for your administrator: ${reference}`, { timeout: 20_000 });
        await expect(card.getByTestId('blocked-notice-copy')).toBeEnabled();
      } else {
        await expect(card.getByTestId('blocked-notice-copy')).toHaveCount(0);
      }
      if (typeof notice['retry_after'] === 'number') {
        await expect(card).toContainText(`Try again in ${String(notice['retry_after'])} seconds.`);
      }
      if (typeof notice['policy'] === 'string') await expect(card).toContainText(`Control: ${notice['policy']}`);
      await expect(page.getByTestId('blocked-notice')).toHaveCount(1);

      const body = (await page.locator('body').textContent()) ?? '';
      for (const marker of Object.values(MARKERS)) expect(body, `the page shows ${marker}`).not.toContain(marker);
    });
  }
});
