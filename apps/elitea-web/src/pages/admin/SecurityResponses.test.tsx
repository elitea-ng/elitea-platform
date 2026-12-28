/**
 * The security signal responses in the console (ADR-0058 E5.14c, issue
 * 2677): Throttle user in a signal's drawer (disabled for an affected
 * actor, calling the route otherwise), a rule's response bindings sending
 * the rule update, and the Responses tab's End now calling the end route.
 */
import { HttpResponse, http } from 'msw';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import {
  getActOnSecuritySignalResponseMock,
  getGetSecuritySignalResponseMock,
  getListSecuritySignalResponsesResponseMock,
  getUpdateSecuritySignalRuleResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import type {
  SecuritySignalDetail,
  SecuritySignalResponse,
  SecuritySignalResponseBindings,
  SecuritySignalReview,
  SecuritySignalRule,
} from '@/shared/api/generated/model';
import { resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { SECURITY_RESPONSES_EXAMPLE } from '../../../e2e/fixtures/securityResponsesExample';
import { mountAdmin, setActions, setUpAccess } from './__tests__/accessHarness';
import { renderAdminRoute } from './__tests__/testRouter';
import { SIGNAL_ACTION } from './securitySignalAccess';
import { SecuritySignalTriage } from './SecuritySignalTriage';

const [ACTIVE] = getListSecuritySignalResponsesResponseMock().responses as [SecuritySignalResponse];
const TUNED = getUpdateSecuritySignalRuleResponseMock();
const SUBJECT = { type: 'user', id: '3f2b8c1e-5a7d-4e2f-9b1c-6d0e4a8f2c31', role: 'subject' };
const SIGNAL: SecuritySignalDetail = { ...getGetSecuritySignalResponseMock(), derived: false, triage_state: 'new', actor: SUBJECT };

/**
 * Picks `name` in the MUI select whose hidden input carries the test id: a
 * change event on that input does not reach a select with a numeric value,
 * so the test opens the list and clicks the option, as a person does.
 */
async function pickOption(input: HTMLElement, name: string): Promise<void> {
  fireEvent.mouseDown(within(input.parentElement!).getByRole('combobox'));
  fireEvent.click(await screen.findByRole('option', { name }));
}

interface Sent {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

/** What a recorded route answers: the generated contract type of that route. */
type RecordedAnswer = SecuritySignalReview | SecuritySignalRule | SecuritySignalResponse;

function recorder(sent: Sent[], answer: RecordedAnswer) {
  return async ({ request }: { request: Request }) => {
    const text = await request.text();
    sent.push({ method: request.method, path: new URL(request.url).pathname, body: text === '' ? undefined : JSON.parse(text) });
    return HttpResponse.json(answer);
  };
}

beforeEach(() => {
  setUpAccess();
});

afterEach(() => {
  resetGeneratedClient();
  window.localStorage.clear();
});

describe('Throttle user in the signal drawer', () => {
  it('is disabled for a signal that names its person as affected', async () => {
    setActions([SIGNAL_ACTION.review, SIGNAL_ACTION.throttle]);
    renderAdminRoute(<SecuritySignalTriage detail={{ ...SIGNAL, actor: { ...SUBJECT, role: 'affected' } }} />);
    const button = await screen.findByTestId('security-signal-action-throttle-user');
    await waitFor(() => expect(button).toBeDisabled());
    expect(button).toHaveAttribute('data-disabled-reason', expect.stringContaining('affected'));
  });

  it('is disabled, with its reason, for a signal that names no person', async () => {
    setActions([SIGNAL_ACTION.review, SIGNAL_ACTION.throttle]);
    renderAdminRoute(<SecuritySignalTriage detail={{ ...SIGNAL, actor: { type: 'agent', id: '00000031-0000-4000-8001-000000000000', role: 'subject' } }} />);
    const button = await screen.findByTestId('security-signal-action-throttle-user');
    await waitFor(() => expect(button).toBeDisabled());
    expect(button).toHaveAttribute('data-disabled-reason', 'The signal names no person.');
    expect(screen.getByTestId('security-signal-action-throttle-user-reason')).toHaveTextContent('The signal names no person.');
  });

  it('is disabled without llm.policy.manage', async () => {
    setActions([SIGNAL_ACTION.review]);
    renderAdminRoute(<SecuritySignalTriage detail={SIGNAL} />);
    const button = await screen.findByTestId('security-signal-action-throttle-user');
    await waitFor(() => expect(button).toBeDisabled());
  });

  it('calls the throttle route with the reason, the duration and the ceiling', async () => {
    setActions([SIGNAL_ACTION.review, SIGNAL_ACTION.throttle]);
    const sent: Sent[] = [];
    server.use(http.post('*/console/security_signals/:id/actions/:action', recorder(sent, { ...getActOnSecuritySignalResponseMock(), signal_id: SIGNAL.signal_id })));
    renderAdminRoute(<SecuritySignalTriage detail={SIGNAL} />);
    const button = await screen.findByTestId('security-signal-action-throttle-user');
    await waitFor(() => expect(button).toBeEnabled());
    fireEvent.click(button);
    const dialog = await screen.findByTestId('security-signal-throttle-dialog');
    const confirm = within(dialog).getByRole('button', { name: 'Throttle user' });
    expect(confirm).toBeDisabled();
    fireEvent.change(screen.getByTestId('security-signal-throttle-reason'), { target: { value: 'confirmed_abuse' } });
    await pickOption(screen.getByTestId('security-signal-throttle-duration'), '4 h');
    await pickOption(screen.getByTestId('security-signal-throttle-rate'), '2');
    fireEvent.click(confirm);
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toEqual({
      method: 'POST',
      path: `/console/security_signals/${SIGNAL.signal_id}/actions/throttle_user`,
      body: { reason_code: 'confirmed_abuse', duration_seconds: 14400, requests_per_min: 2 },
    });
    expect(await screen.findByTestId('security-signal-throttle-done')).toBeInTheDocument();
  });
});

describe('a rule’s response bindings', () => {
  it('binds a response by sending the rule update with every other value as stored', async () => {
    const sent: Sent[] = [];
    server.use(
      http.get('*/console/security_signal_rules', () => HttpResponse.json({ rules: [TUNED] })),
      http.put('*/console/security_signal_rules/:ruleId', recorder(sent, TUNED)),
    );
    await mountAdmin('/security/signals/rules', 0, 'security-rules');
    fireEvent.click(await screen.findByTestId(`security-rule-row-${TUNED.rule_id}`, undefined, { timeout: 15_000 }));
    const drawer = await screen.findByTestId('security-rule-drawer', undefined, { timeout: 15_000 });
    expect(within(drawer).getByTestId('security-rule-responses-limits')).toHaveTextContent('never on a person named as affected');
    fireEvent.click(within(drawer).getByTestId('security-rule-response-require-approval-on'));
    await pickOption(within(drawer).getByTestId('security-rule-response-require-approval-duration'), '12 h');
    fireEvent.click(within(drawer).getByTestId('security-rule-responses-save'));
    await waitFor(() => expect(sent).toHaveLength(1));
    const stored = TUNED.override!;
    expect(sent[0]).toEqual({
      method: 'PUT',
      path: `/console/security_signal_rules/${TUNED.rule_id}`,
      body: {
        enabled: stored.enabled,
        threshold: stored.threshold,
        window_seconds: stored.window_seconds,
        min_confidence: stored.min_confidence,
        params: null,
        notify_route_id: stored.notify_route_id,
        responses: { ...stored.responses, require_approval: { duration_seconds: 43200 } },
      },
    });
  }, testTimeout(30_000));
});

describe('a rule’s response bindings after a save', () => {
  it('keeps the Saved line through the refetch and shows the saved bindings', async () => {
    let rule: SecuritySignalRule = TUNED;
    let reads = 0;
    server.use(
      http.get('*/console/security_signal_rules', () => {
        reads += 1;
        return HttpResponse.json({ rules: [rule] });
      }),
      http.put('*/console/security_signal_rules/:ruleId', async ({ request }) => {
        const body = (await request.json()) as { responses: SecuritySignalResponseBindings | null };
        rule = { ...TUNED, override: { ...TUNED.override!, responses: body.responses ?? {}, updated_at: '2026-12-14T09:00:00Z' } };
        return HttpResponse.json(rule);
      }),
    );
    await mountAdmin('/security/signals/rules', 0, 'security-rules');
    // Wait for this test's own read: before it lands, the table can still
    // render the previous test's save, and a click on that row is lost when
    // the table re-renders with this test's list.
    await waitFor(() => expect(reads).toBe(1), { timeout: 15_000 });
    fireEvent.click(await screen.findByTestId(`security-rule-row-${TUNED.rule_id}`, undefined, { timeout: 15_000 }));
    const drawer = await screen.findByTestId('security-rule-drawer', undefined, { timeout: 15_000 });
    fireEvent.click(within(drawer).getByTestId('security-rule-response-throttle-user-on'));
    fireEvent.click(within(drawer).getByTestId('security-rule-responses-save'));
    expect(await within(drawer).findByTestId('security-rule-responses-saved')).toBeInTheDocument();
    // The save refreshes the rules list; the section must survive it.
    await waitFor(() => expect(reads).toBeGreaterThan(1), { timeout: 15_000 });
    await waitFor(() => expect(screen.getByTestId('security-rule-drawer')).toBeInTheDocument(), { timeout: 15_000 });
    const after = screen.getByTestId('security-rule-drawer');
    expect(within(after).getByTestId('security-rule-responses-saved')).toBeInTheDocument();
    expect(within(after).getByTestId('security-rule-response-throttle-user-on')).toBeChecked();
  }, testTimeout(30_000));
});

describe('the Responses tab', () => {
  it('serves the visual spec fixture that matches the contract example', () => {
    expect(SECURITY_RESPONSES_EXAMPLE.responses).toEqual([ACTIVE]);
  });

  it('lists an active response and ends it now through the end route', async () => {
    const sent: Sent[] = [];
    server.use(
      http.get('*/console/security_signal_responses', () => HttpResponse.json({ responses: [ACTIVE] })),
      http.post('*/console/security_signal_responses/:end', recorder(sent, { ...ACTIVE, state: 'ended', ended_by: 'operator' })),
    );
    await mountAdmin('/security/signals/responses', 0, 'security-responses');
    const row = await screen.findByTestId(`security-response-row-${ACTIVE.id}`, undefined, { timeout: 15_000 });
    expect(row).toHaveTextContent(ACTIVE.subject ?? '');
    expect(screen.getByTestId('admin-security-signals-tab-responses')).toHaveAttribute('aria-selected', 'true');
    fireEvent.click(within(row).getByTestId(`security-response-end-${ACTIVE.id}`));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ method: 'POST', path: `/console/security_signal_responses/${ACTIVE.id}:end` });
  }, testTimeout(30_000));

  it('shows a caller without the review action no End now', async () => {
    setActions(['audit_trail_view']);
    server.use(http.get('*/console/security_signal_responses', () => HttpResponse.json({ responses: [ACTIVE] })));
    await mountAdmin('/security/signals/responses', 0, 'security-responses');
    await screen.findByTestId(`security-response-row-${ACTIVE.id}`, undefined, { timeout: 15_000 });
    await waitFor(() => expect(screen.queryByTestId(`security-response-end-${ACTIVE.id}`)).toBeNull());
  }, testTimeout(30_000));

  it('offers no Responses tab to a caller without the review action, whose list read would be refused', async () => {
    setActions(['audit_trail_view']);
    server.use(http.get('*/console/security_signal_rules', () => HttpResponse.json({ rules: [TUNED] })));
    await mountAdmin('/security/signals/rules', 0, 'security-rules');
    await screen.findByTestId('admin-security-signals-tab-rules', undefined, { timeout: 15_000 });
    await waitFor(() => expect(screen.queryByTestId('admin-security-signals-tab-responses')).toBeNull());
  }, testTimeout(30_000));

  it('offers the Responses tab to a caller with the review action', async () => {
    setActions([SIGNAL_ACTION.review]);
    server.use(http.get('*/console/security_signal_rules', () => HttpResponse.json({ rules: [TUNED] })));
    await mountAdmin('/security/signals/rules', 0, 'security-rules');
    await screen.findByTestId('security-rules-table', undefined, { timeout: 15_000 });
    await waitFor(() => expect(screen.getByTestId('admin-security-signals-tab-responses')).toBeInTheDocument());
  }, testTimeout(30_000));
});
