/**
 * ONE BLOCKED NOTICE ON THE DESKTOP (ADR-0058 decision 10; E6.4 issue 2424, E6.5 issue 2425), on the desktop shell's
 * dev harness (`src/entries/desktop/devHarness.tsx`).
 *
 * Cloud threads (E6.4): the web journeys of E6.3 (`e2e/streaming/chat.blocked-notice.spec.ts`) again, once per kind,
 * in a Local work thread whose cloud copy runs the turn. The cloud copy's turn fails with the failure frame a worker
 * sends (`error`, with `response_metadata.blocked_notice`, without its reference), and the guardrail notices route
 * answers the notice with its reference. Every notice is a `v2.yaml` example (`e2e/fixtures/blockedNoticeExamples.ts`,
 * held equal to the contract by a unit test), handed to the harness from here: the harness copies none.
 *
 * Local turns (E6.5): the host's `error` event of a local turn the gateway refused carries the code, the stage and the
 * reference, and the page builds the notice from them. The notices route is asked with the turn's execution id: the
 * journey runs twice, with the route answering with and without `policy`, and the control's name shows only in the
 * first.
 *
 * Every refusal code a local turn can fail with gets a journey too: the codes of the `notice_kinds` table of
 * `conformance/llm-caller/contract.json`, read here, so a code added to the table without a text below fails. Those
 * are the only kinds a local turn can show (guardrail, rate_limited, budget_exceeded, access_denied): the other five
 * have no source on a local turn. The route answers nothing, so the kind, the reference and the wait shown are the
 * host's own.
 *
 * Each journey asserts the kind's text, the reference and that its copy button writes it to the clipboard (a stub of
 * `navigator.clipboard`, the path the desktop webview takes), and that nothing of the failure text or of the old
 * notice fields (the guardrail entry, the detector, the labels) reaches the page.
 */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

import { expect, test, type Page } from '@playwright/test';

import { BLOCKED_NOTICE_EXAMPLES } from '../fixtures/blockedNoticeExamples';

interface HarnessWindow {
  __harness: {
    setGuardrailNotices: (answer: unknown) => void;
    guardrailNoticeReads: string[];
    /** Resolves once the frames reached the turn's stream (it waits for the send to open it). */
    playCloudRefusal: (notice: Record<string, unknown>, content?: string) => Promise<void>;
    playLocalRefusal: (payload: Record<string, unknown>) => void;
    ipc: { calls: { started: unknown[] } };
  };
  __copied: string[];
}

/** Strings a refusal notice must never show. */
const MARKERS = { entry: 'entry-marker-q7x2', detector: 'detector-marker-z3k9', label: 'label-marker-w4n8', score: '0.123456789' };
const FAILURE_TEXT = `refused by ${MARKERS.entry} / ${MARKERS.detector} (${MARKERS.label}, score ${MARKERS.score})`;

/** The kinds, each with its example and the headline client-core words it with (as the web journey). */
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

/** The kinds' headlines, by kind. */
const KIND_TEXT: Readonly<Record<string, string>> = Object.fromEntries(
  JOURNEYS.map(({ example, text }) => [String(BLOCKED_NOTICE_EXAMPLES[example]?.['kind']), text]),
);

const CONTRACT_PATH = fileURLToPath(new URL('../../../../conformance/llm-caller/contract.json', import.meta.url));

/**
 * The caller contract's `notice_kinds` table: each gateway refusal code a local turn fails with, and its kind. A
 * contract without the table (renamed, moved) yields none, and the journey "the contract's notice_kinds table has
 * codes" fails naming it, instead of the whole file failing to load.
 */
function noticeKindCodes(): Readonly<Record<string, string>> {
  const contract: unknown = JSON.parse(readFileSync(CONTRACT_PATH, 'utf8'));
  const table: unknown = (contract as { notice_kinds?: { codes?: unknown } } | null)?.notice_kinds?.codes;
  if (typeof table !== 'object' || table === null || Array.isArray(table)) return {};
  return Object.fromEntries(Object.entries(table).filter((entry): entry is [string, string] => typeof entry[1] === 'string'));
}
const NOTICE_KIND_CODES = noticeKindCodes();

/** The notices route: the typed notice with its reference, and an old notice holding the markers. */
function noticesAnswer(runId: string, notices: readonly Readonly<Record<string, unknown>>[]) {
  return {
    run_id: runId,
    notices: [{
      kind: 'blocked', stage: 'input', action: 'block', guardrail: MARKERS.entry, detector: MARKERS.detector,
      labels: [MARKERS.label, `score:${MARKERS.score}`], requests: 1, first_seen_at: '2026-12-06T10:00:01Z',
    }],
    blocked_notices: notices,
  };
}

const harness = (page: Page) => ({
  setNotices: (answer: unknown) => page.evaluate((value) => { (window as unknown as HarnessWindow).__harness.setGuardrailNotices(value); }, answer),
  reads: () => page.evaluate(() => (window as unknown as HarnessWindow).__harness.guardrailNoticeReads),
  playCloudRefusal: (notice: Readonly<Record<string, unknown>>) =>
    page.evaluate(([value, text]) => (window as unknown as HarnessWindow).__harness.playCloudRefusal(value, text), [notice, FAILURE_TEXT] as const),
  playLocalRefusal: (payload: Record<string, unknown>) => page.evaluate((value) => { (window as unknown as HarnessWindow).__harness.playLocalRefusal(value); }, payload),
  copied: () => page.evaluate(() => (window as unknown as HarnessWindow).__copied),
  started: () => page.evaluate(() => (window as unknown as HarnessWindow).__harness.ipc.calls.started.length),
});

/** The desktop webview's clipboard, stubbed: what the copy button wrote. */
async function stubClipboard(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const w = window as unknown as HarnessWindow;
    w.__copied = [];
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: (text: string) => { w.__copied.push(text); return Promise.resolve(); } },
    });
  });
}

/** The notice shows its reference, and its copy button puts exactly that on the clipboard. */
async function expectReferenceCopied(page: Page, reference: string): Promise<void> {
  const card = page.getByTestId('blocked-notice').first();
  await expect(card.getByTestId('blocked-notice-reference')).toHaveText(`Reference for your administrator: ${reference}`);
  await card.getByTestId('blocked-notice-copy').click();
  await expect.poll(() => harness(page).copied()).toEqual([reference]);
}

async function expectNoMarkers(page: Page): Promise<void> {
  const body = (await page.locator('body').textContent()) ?? '';
  for (const marker of Object.values(MARKERS)) expect(body, `the page shows ${marker}`).not.toContain(marker);
}

// A cold Vite server compiles the whole shell on the first load.
test.setTimeout(180_000);

test.describe('blocked notice in a cloud thread (E6.4)', () => {
  for (const { example, text } of JOURNEYS) {
    const notice = BLOCKED_NOTICE_EXAMPLES[example] ?? {};
    test(`${String(notice['kind'])}: the kind's text, the reference and nothing of the detector`, async ({ page }) => {
      const h = harness(page);
      await stubClipboard(page);
      // Thread 72 runs in the cloud (`&cloud`): its transcript is the cloud copy's.
      await page.goto(`/?harness&cloud&at=${encodeURIComponent('/workspaces/w1?conversation=00000072-0000-4000-8001-000000000000')}`);
      await expect(page.getByTestId('cloud-transcript')).toBeVisible({ timeout: 150_000 });
      await h.setNotices(noticesAnswer('exec-1', [notice]));

      await page.getByRole('textbox').fill('Do the thing');
      await page.getByTestId('workspace-send-button').click();
      await h.playCloudRefusal(notice);

      const card = page.getByTestId('blocked-notice').first();
      await expect(card).toContainText(text);
      await expect(card).toHaveAttribute('data-kind', String(notice['kind']));
      const reference = notice['reference'];
      if (typeof reference === 'string') {
        // The route's answer replaces the frame's notice and adds the reference.
        await expectReferenceCopied(page, reference);
        expect(await h.reads()).toContain('exec-1');
      } else {
        await expect(card.getByTestId('blocked-notice-copy')).toHaveCount(0);
      }
      if (typeof notice['retry_after'] === 'number') await expect(card).toContainText(`Try again in ${String(notice['retry_after'])} seconds.`);
      if (typeof notice['policy'] === 'string') await expect(card).toContainText(`Control: ${notice['policy']}`);
      await expect(page.getByTestId('blocked-notice')).toHaveCount(1);
      await expectNoMarkers(page);
    });
  }
});

test.describe('blocked notice on a local turn (E6.5)', () => {
  const EXECUTION_ID = 'local0blocked0notice000000000001';
  const input = BLOCKED_NOTICE_EXAMPLES['BlockedNoticeGuardrailInput'] ?? {};
  const reference = String(input['reference']);
  const POLICY = 'Customer data';

  for (const allowed of [true, false]) {
    test(`a guardrail block shows the kind, the stage and the reference${allowed ? ', and the control the tenant names' : ', and no control name'}`, async ({ page }) => {
      const h = harness(page);
      await stubClipboard(page);
      await page.goto('/?harness&at=/workspaces/w1');
      await expect(page.getByTestId('agent-chip')).toContainText('Coder', { timeout: 150_000 });
      // The route sends `policy` only when the tenant setting allows it (E6.1b).
      await h.setNotices(noticesAnswer(EXECUTION_ID, [allowed ? { ...input, policy: POLICY } : input]));

      await page.getByRole('textbox').fill('Do the thing');
      await page.getByTestId('workspace-send-button').click();
      // The send reached the host: the refusal below is the started turn's (`turn-1`), not a turn nobody follows.
      await expect.poll(() => h.started()).toBe(1);
      // The host's `error` event: the code, the gateway's stage and reference, a neutral line, the execution id.
      await h.playLocalRefusal({
        code: 'model_gateway.guardrail_blocked', message: 'the model gateway refused the request',
        stage: 'input', reference, execution_id: EXECUTION_ID,
      });

      const card = page.getByTestId('blocked-notice').first();
      await expect(card).toHaveAttribute('data-kind', 'guardrail');
      await expect(card).toContainText('Your message was blocked by a content guardrail.');
      await expectReferenceCopied(page, reference);
      await expect.poll(() => h.reads()).toContain(EXECUTION_ID);
      if (allowed) {
        await expect(card).toContainText(`Control: ${POLICY}`);
      } else {
        // The route answered (it was read), and still no control name.
        await expect(card).toContainText('Refusals are reported to your administrators.');
        await expect(card).not.toContainText('Control:');
      }
      await expect(page.getByTestId('blocked-notice')).toHaveCount(1);
      await expect(page.getByText('the model gateway refused the request')).toHaveCount(0);
      await expectNoMarkers(page);
    });
  }

  test("the contract's notice_kinds table has codes", () => {
    expect(Object.keys(NOTICE_KIND_CODES).length, `no notice_kinds.codes in ${CONTRACT_PATH}`).toBeGreaterThan(0);
  });

  // One journey per code of the contract's table; the route answers nothing, so all the notice shows is the host's.
  for (const [code, kind] of Object.entries(NOTICE_KIND_CODES)) {
    test(`${code}: the ${kind} notice from the host's code, reference and wait alone`, async ({ page }) => {
      const text = KIND_TEXT[kind];
      expect(text, `no headline for the kind ${kind} of ${code}`).toBeDefined();
      const kindReference = Object.values(BLOCKED_NOTICE_EXAMPLES).find((notice) => notice['kind'] === kind)?.['reference'];
      if (typeof kindReference !== 'string') throw new Error(`no BlockedNotice example of the kind ${kind} (of ${code}) with a reference`);
      const retryAfter = kind === 'rate_limited' ? 30 : undefined;
      const h = harness(page);
      await stubClipboard(page);
      await page.goto('/?harness&at=/workspaces/w1');
      await expect(page.getByTestId('agent-chip')).toContainText('Coder', { timeout: 150_000 });
      await h.setNotices({ run_id: EXECUTION_ID, notices: [], blocked_notices: [] });

      await page.getByRole('textbox').fill('Do the thing');
      await page.getByTestId('workspace-send-button').click();
      await expect.poll(() => h.started()).toBe(1);
      await h.playLocalRefusal({
        code, message: 'the model gateway refused the request', reference: kindReference, execution_id: EXECUTION_ID,
        ...(kind === 'guardrail' ? { stage: 'input' } : {}),
        ...(retryAfter === undefined ? {} : { retry_after: retryAfter }),
      });

      const card = page.getByTestId('blocked-notice').first();
      await expect(card).toHaveAttribute('data-kind', kind);
      await expect(card).toContainText(String(text));
      await expectReferenceCopied(page, kindReference);
      if (retryAfter === undefined) await expect(card).not.toContainText('Try again in');
      else await expect(card).toContainText(`Try again in ${String(retryAfter)} seconds.`);
      // The host's refusal is not a reported one (`gatewayRefusalNotice`: `reported: false`), and the route said nothing.
      await expect(card).not.toContainText('Refusals are reported to your administrators.');
      await expect(card).not.toContainText('Control:');
      await expect.poll(() => h.reads()).toContain(EXECUTION_ID);
      await expect(page.getByTestId('blocked-notice')).toHaveCount(1);
      await expect(page.getByText('the model gateway refused the request')).toHaveCount(0);
      await expectNoMarkers(page);
    });
  }
});
