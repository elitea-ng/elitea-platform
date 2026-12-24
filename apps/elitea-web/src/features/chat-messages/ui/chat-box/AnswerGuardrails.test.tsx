/**
 * Issue 2012: a message the gateway redacted or warned about says so in the
 * chat, with the guardrail's name and what it found, never the value.
 * ADR-0058 E6.3: a refusal is a blocked notice that names the kind and the
 * reference, never the entry, the detector or the labels; the frame's notice
 * shows at once and the route's notice, with the reference, replaces it. A
 * blocked notice replaces the generic runtime error.
 */
import { screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { parseBlockedNotice } from '@elitea/client-core/stream';

import { blockedNoticeExampleValues } from '@/test/blockedNoticeExamples';

import { resetGuardrailNoticeCache, mayHaveGuardrailNotice } from '../../model/useGuardrailNotices';
import { AnswerGuardrails } from './AnswerGuardrails';
import { testTimeout } from '@/test/timeouts';

const URL = '/api/v2/elitea_core/guardrail_notices/prompt_lib/00000003-0000-4000-8001-000000000000/run-1';
/** The turn's verdicts are read this long after it settles, so a test waits past it. */
const SETTLE = { timeout: 5000 };

const notice = (over: Record<string, unknown>) => ({
  kind: 'redacted', stage: 'input', action: 'mask', guardrail: 'pii', detector: 'personal_data',
  labels: ['email'], requests: 1, first_seen_at: '2026-11-13T10:00:00Z', ...over,
});

let asked = 0;
function serve(notices: unknown[], blockedNotices?: unknown[]): void {
  server.use(http.get(URL, () => {
    asked += 1;
    return HttpResponse.json({ run_id: 'run-1', notices, ...(blockedNotices === undefined ? {} : { blocked_notices: blockedNotices }) });
  }));
}

const examples = blockedNoticeExampleValues();
/** Unique strings a refusal notice must never show: an entry, a detector, a label. */
const MARKERS = ['entry-marker-q7', 'detector-marker-z3', 'label-marker-w4'];
const marked = (over: Record<string, unknown>) => notice({ guardrail: MARKERS[0], detector: MARKERS[1], labels: [MARKERS[2]], ...over });

function expectNoMarker(): void {
  for (const marker of MARKERS) expect(document.body.textContent).not.toContain(marker);
}

const live = { executionId: 'run-1' } as const;
const failedBlock = { taskId: 'run-1', exception: 'The model service rejected this request.', failureCode: 'MODEL_REQUEST_REJECTED' } as const;

describe('AnswerGuardrails', () => {
  beforeEach(() => {
    asked = 0;
    configureGeneratedClient({ baseUrl: '/api/v2' });
    resetGuardrailNoticeCache();
  });
  afterEach(() => { resetGeneratedClient(); });

  it('says a message was redacted, naming the guardrail and never a value', async () => {
    serve([notice({})]);
    renderWithTheme(<AnswerGuardrails answer={live} projectId={'00000003-0000-4000-8001-000000000000'} settled />);
    const el = await screen.findByTestId('guardrail-notice-redacted', {}, SETTLE);
    expect(el).toHaveTextContent('Parts of your message were redacted by the guardrail "pii" before they reached the model.');
    expect(asked).toBe(1);
  });

  it('warns without hiding the answer error trace', async () => {
    serve([notice({ kind: 'warned', action: 'warn', guardrail: 'heads-up', labels: ['email', 'iban'] })]);
    renderWithTheme(<AnswerGuardrails answer={live} projectId={'00000003-0000-4000-8001-000000000000'} settled><p>kept</p></AnswerGuardrails>);
    expect(await screen.findByTestId('guardrail-notice-warned', {}, SETTLE)).toHaveTextContent(
      'The guardrail "heads-up" warns that your message holds sensitive content (email, iban). It was sent unchanged.');
    expect(screen.getByText('kept')).toBeInTheDocument();
  });

  it('says nothing of what was found when it has no labels, and prints no empty parentheses', async () => {
    serve([notice({ kind: 'warned', action: 'warn', guardrail: 'heads-up', labels: [] })]);
    renderWithTheme(<AnswerGuardrails answer={live} projectId={'00000003-0000-4000-8001-000000000000'} settled />);
    const el = await screen.findByTestId('guardrail-notice-warned', {}, SETTLE);
    expect(el).toHaveTextContent('The guardrail "heads-up" warns that your message holds sensitive content. It was sent unchanged.');
    expect(el.textContent).not.toContain('()');
  });

  it('asks once more when the first read is empty (the verdict was not written yet)', async () => {
    server.use(http.get(URL, () => {
      asked += 1;
      return HttpResponse.json({ run_id: 'run-1', notices: asked === 1 ? [] : [notice({ kind: 'warned', action: 'warn' })] });
    }));
    renderWithTheme(<AnswerGuardrails answer={live} projectId={'00000003-0000-4000-8001-000000000000'} settled />);
    expect(await screen.findByTestId('guardrail-notice-warned', {}, { timeout: 8000 })).toBeInTheDocument();
    expect(asked).toBe(2);
  }, testTimeout(12000));

  it('asks again after a failed read, and does not keep the failure for good', async () => {
    server.use(http.get(URL, () => {
      asked += 1;
      return asked === 1
        ? HttpResponse.json({ error: 'boom' }, { status: 500 })
        : HttpResponse.json({ run_id: 'run-1', notices: [notice({})] });
    }));
    const first = renderWithTheme(<AnswerGuardrails answer={live} projectId={'00000003-0000-4000-8001-000000000000'} settled />);
    expect(await screen.findByTestId('guardrail-notice-redacted', {}, { timeout: 8000 })).toBeInTheDocument();
    first.unmount();
    // Found notices are remembered: a remount does not ask a third time.
    renderWithTheme(<AnswerGuardrails answer={live} projectId={'00000003-0000-4000-8001-000000000000'} settled />);
    expect(screen.getByTestId('guardrail-notice-redacted')).toBeInTheDocument();
    expect(asked).toBe(2);
  }, testTimeout(12000));

  it('replaces the generic runtime error of a blocked message, naming no entry, detector or label', async () => {
    serve([marked({ kind: 'blocked', action: 'block' })]);
    renderWithTheme(<AnswerGuardrails answer={failedBlock} projectId={'00000003-0000-4000-8001-000000000000'} settled><p>generic runtime error</p></AnswerGuardrails>);
    expect(screen.getByText('generic runtime error')).toBeInTheDocument();
    const card = await screen.findByTestId('blocked-notice', {}, SETTLE);
    expect(card).toHaveTextContent('Your message was blocked by a content guardrail.');
    await waitFor(() => { expect(screen.queryByText('generic runtime error')).not.toBeInTheDocument(); });
    expectNoMarker();
  });

  it('words a blocked answer by its stage', async () => {
    serve([marked({ kind: 'blocked', stage: 'output', action: 'block' })]);
    renderWithTheme(<AnswerGuardrails answer={failedBlock} projectId={'00000003-0000-4000-8001-000000000000'} settled />);
    expect(await screen.findByTestId('blocked-notice', {}, SETTLE)).toHaveTextContent('The answer was blocked by a content guardrail.');
    expectNoMarker();
  });

  it('shows a closed guardrail that could not run as a guardrail refusal', async () => {
    serve([marked({ kind: 'unavailable', action: 'block', labels: [] })]);
    renderWithTheme(<AnswerGuardrails answer={{ ...failedBlock, failureCode: 'MODEL_UNAVAILABLE' }} projectId={'00000003-0000-4000-8001-000000000000'} settled><p>generic runtime error</p></AnswerGuardrails>);
    expect(await screen.findByTestId('blocked-notice', {}, SETTLE)).toHaveTextContent('Your message was blocked by a content guardrail.');
    expect(screen.queryByText('generic runtime error')).not.toBeInTheDocument();
    expectNoMarker();
  });

  it('shows the route notice with its reference, and never the old notice beside it', async () => {
    serve([marked({ kind: 'blocked', action: 'block' })], [examples.BlockedNoticeGuardrailInput]);
    renderWithTheme(<AnswerGuardrails answer={failedBlock} projectId={'00000003-0000-4000-8001-000000000000'} settled />);
    const card = await screen.findByTestId('blocked-notice', {}, SETTLE);
    expect(card).toHaveTextContent(`Reference for your administrator: ${String(examples.BlockedNoticeGuardrailInput?.reference)}`);
    expect(screen.getAllByTestId('blocked-notice')).toHaveLength(1);
    expectNoMarker();
  });

  it('shows the frame notice at once and replaces it with the route notice that adds the reference', async () => {
    const { reference, ...withoutReference } = examples.BlockedNoticeRateLimited ?? {};
    serve([], [examples.BlockedNoticeRateLimited]);
    const frameNotice = parseBlockedNotice(withoutReference);
    const answer = { ...failedBlock, failureCode: 'MODEL_RATE_LIMITED', blockedNotice: frameNotice };
    renderWithTheme(<AnswerGuardrails answer={answer} projectId={'00000003-0000-4000-8001-000000000000'} settled><p>generic runtime error</p></AnswerGuardrails>);
    // At once: the frame's notice, with the wait and no reference yet; the generic error is gone.
    const first = screen.getByTestId('blocked-notice');
    expect(first).toHaveTextContent('Too many requests right now.');
    expect(first).toHaveTextContent('Try again in 30 seconds.');
    expect(screen.queryByTestId('blocked-notice-reference')).toBeNull();
    expect(screen.queryByText('generic runtime error')).not.toBeInTheDocument();
    // Then: the route's notice replaces it, with the reference.
    expect(await screen.findByTestId('blocked-notice-reference', {}, SETTLE)).toHaveTextContent(String(reference));
    expect(screen.getAllByTestId('blocked-notice')).toHaveLength(1);
    expect(asked).toBe(1);
  });

  // ADR-0058 E6.9 (issue 3510): a start an active suspension refused (409)
  // never ran, so the answer has no run to ask about: the body's notice is
  // shown instead of its error text, and nothing of the scope.
  it("shows a refused start's 409 notice in place of its error text", () => {
    const blockedNotice = parseBlockedNotice({ kind: 'suspended', reported: true, scope: 'agent', scope_key: '31' });
    const answer = { exception: 'An administrator stopped this agent.', blockedNotice };
    renderWithTheme(<AnswerGuardrails answer={answer} projectId={'00000003-0000-4000-8001-000000000000'} settled><p>An administrator stopped this agent.</p></AnswerGuardrails>);
    const shown = screen.getByTestId('blocked-notice');
    expect(shown).toHaveTextContent('This agent is suspended.');
    expect(shown).toHaveTextContent('Refusals are reported to your administrators.');
    expect(shown).not.toHaveTextContent('31');
    expect(screen.queryByText('An administrator stopped this agent.')).not.toBeInTheDocument();
    expect(asked).toBe(0);
  });

  it('keeps the generic error when the failure was not a guardrail', async () => {
    serve([]);
    renderWithTheme(<AnswerGuardrails answer={failedBlock} projectId={'00000003-0000-4000-8001-000000000000'} settled><p>generic runtime error</p></AnswerGuardrails>);
    await waitFor(() => { expect(asked).toBe(1); }, SETTLE);
    expect(screen.getByText('generic runtime error')).toBeInTheDocument();
    expect(screen.queryByTestId('guardrail-notices')).not.toBeInTheDocument();
  });

  it('does not ask while streaming, for a stored answer, or for another failure', () => {
    const base = { projectId: '00000003-0000-4000-8001-000000000000', runId: 'run-1', settled: true, failed: false, failureCode: undefined, live: true };
    expect(mayHaveGuardrailNotice(base)).toBe(true);
    expect(mayHaveGuardrailNotice({ ...base, settled: false })).toBe(false);
    expect(mayHaveGuardrailNotice({ ...base, live: false })).toBe(false);
    expect(mayHaveGuardrailNotice({ ...base, failed: true, failureCode: 'MODEL_TIMEOUT' })).toBe(false);
    expect(mayHaveGuardrailNotice({ ...base, failed: true, live: false, failureCode: 'MODEL_REQUEST_REJECTED' })).toBe(true);
    expect(mayHaveGuardrailNotice({ ...base, runId: undefined })).toBe(false);
  });

  it('never breaks the answer when the read fails', async () => {
    server.use(http.get(URL, () => { asked += 1; return HttpResponse.json({ error: 'boom' }, { status: 500 }); }));
    renderWithTheme(<AnswerGuardrails answer={failedBlock} projectId={'00000003-0000-4000-8001-000000000000'} settled><p>generic runtime error</p></AnswerGuardrails>);
    await waitFor(() => { expect(asked).toBe(1); }, SETTLE);
    expect(screen.getByText('generic runtime error')).toBeInTheDocument();
  });
});
