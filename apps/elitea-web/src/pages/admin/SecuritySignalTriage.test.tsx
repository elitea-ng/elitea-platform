/**
 * The triage of a signal in its drawer (ADR-0058 E5.5b, issue 2670): the
 * note's limit and its personal-data rule, each action calling its route of
 * E5.5a, and the controls the capability document's actions disable
 * (presentation only: the server stays the gate, and its refusal is shown).
 */
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { useQuery } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getGetSecuritySignalResponseMock } from '@/shared/api/generated/admin/admin.msw';
import type { SecuritySignalDetail } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { setActions } from './__tests__/accessHarness';
import { renderAdminRoute } from './__tests__/testRouter';
import { SecuritySignalTriage } from './SecuritySignalTriage';
import { SIGNAL_ACTION } from './securitySignalAccess';

const ALL = [SIGNAL_ACTION.review, SIGNAL_ACTION.suspend, SIGNAL_ACTION.reidentify];

/** A signal about a person, whose target is agent 31. */
const SIGNAL: SecuritySignalDetail = {
  ...getGetSecuritySignalResponseMock(),
  derived: false,
  triage_state: 'new',
  actor: { type: 'user', id: '3f2b8c1e-5a7d-4e2f-9b1c-6d0e4a8f2c31', role: 'subject' },
  target: { type: 'application', id: '00000031-0000-4000-8001-000000000000' },
};

const REVIEW = {
  signal_id: SIGNAL.signal_id,
  state: 'acknowledged',
  reason_code: 'confirmed_abuse',
  note: null,
  action: null,
  suspension_id: null,
  response_id: null,
  created_at: '2026-12-13T10:00:00Z',
};

interface Call {
  readonly url: string;
  readonly body: unknown;
}

function serveTriage(status = 200): Call[] {
  const calls: Call[] = [];
  const answer = async ({ request }: { request: Request }) => {
    const text = await request.text();
    calls.push({ url: new URL(request.url).pathname, body: text === '' ? undefined : JSON.parse(text) });
    return status === 200 ? HttpResponse.json(REVIEW) : HttpResponse.json({ error: 'suspending an agent also needs the safety.suspend permission' }, { status });
  };
  server.use(
    http.put('*/console/security_signals/:id/review', answer),
    http.post('*/console/security_signals/:id/actions/:action', answer),
  );
  return calls;
}

function render(detail: SecuritySignalDetail = SIGNAL) {
  return renderAdminRoute(<SecuritySignalTriage detail={detail} />);
}

function choose(testId: string, value: string): void {
  fireEvent.change(screen.getByTestId(testId), { target: { value } });
}

async function confirmAction(action: string, reason: string): Promise<void> {
  const button = await screen.findByTestId(`security-signal-action-${action}`);
  await waitFor(() => expect(button).toBeEnabled());
  fireEvent.click(button);
  const dialog = await screen.findByTestId('security-signal-action-dialog');
  const confirm = within(dialog).getByRole('button', { name: button.textContent ?? '' });
  expect(confirm).toBeDisabled();
  choose('security-signal-action-dialog-reason', reason);
  await waitFor(() => expect(confirm).toBeEnabled());
  fireEvent.click(confirm);
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  setActions(ALL);
});

afterEach(() => {
  resetGeneratedClient();
  vi.restoreAllMocks();
});

describe('the triage form', () => {
  it('shows the personal-data rule at the note and counts to 500', async () => {
    render();
    expect(await screen.findByText('Do not enter names, e-mail addresses or other personal data.')).toBeInTheDocument();
    fireEvent.change(screen.getByTestId('security-signal-review-note'), { target: { value: 'x'.repeat(500) } });
    expect(screen.getByTestId('security-signal-review-note-counter')).toHaveTextContent('0 characters left');
  });

  it('refuses to send a note over 500 characters', async () => {
    const calls = serveTriage();
    render();
    choose('security-signal-review-reason', 'test_traffic');
    fireEvent.change(screen.getByTestId('security-signal-review-note'), { target: { value: 'x'.repeat(501) } });
    expect(screen.getByTestId('security-signal-review-note-counter')).toHaveTextContent('1 characters over the limit');
    const save = screen.getByTestId('security-signal-review-save');
    expect(save).toBeDisabled();
    fireEvent.submit(screen.getByTestId('security-signal-review-form'));
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(calls).toEqual([]);
  });

  it('sets the state with its reason and the note in the body', async () => {
    const calls = serveTriage();
    render();
    choose('security-signal-review-state', 'resolved');
    choose('security-signal-review-reason', 'expected_activity');
    fireEvent.change(screen.getByTestId('security-signal-review-note'), { target: { value: 'weekly load test' } });
    await waitFor(() => expect(screen.getByTestId('security-signal-review-save')).toBeEnabled());
    fireEvent.click(screen.getByTestId('security-signal-review-save'));
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0]).toEqual({
      url: `/console/security_signals/${SIGNAL.signal_id}/review`,
      body: { state: 'resolved', reason_code: 'expected_activity', note: 'weekly load test' },
    });
  });

  it('starts at the signal state and clears the reason and note after a save', async () => {
    const calls = serveTriage();
    render({ ...SIGNAL, triage_state: 'resolved' });
    expect(await screen.findByTestId('security-signal-review-state')).toHaveValue('resolved');
    choose('security-signal-review-reason', 'test_traffic');
    fireEvent.change(screen.getByTestId('security-signal-review-note'), { target: { value: 'replayed fixture' } });
    await waitFor(() => expect(screen.getByTestId('security-signal-review-save')).toBeEnabled());
    fireEvent.click(screen.getByTestId('security-signal-review-save'));
    await waitFor(() => expect(calls).toHaveLength(1));
    await waitFor(() => expect(screen.getByTestId('security-signal-review-note')).toHaveValue(''));
    expect(screen.getByTestId('security-signal-review-reason')).toHaveValue('');
    expect(screen.getByTestId('security-signal-review-save')).toBeDisabled();
  });

  it('is disabled with a reason without the review action', async () => {
    setActions([]);
    render();
    expect(await screen.findByTestId('security-signal-review-disabled')).toHaveTextContent('not triage them');
    expect(screen.getByTestId('security-signal-review-save')).toBeDisabled();
    expect(screen.getByTestId('security-signal-action-false_positive')).toBeDisabled();
  });
});

describe('the actions', () => {
  it.each([
    ['suspend_agent', 'confirmed_abuse'],
    ['open_user', 'other'],
    ['false_positive', 'test_traffic'],
  ])('%s confirms with a reason, then calls its route', async (action, reason) => {
    const calls = serveTriage();
    render();
    await confirmAction(action, reason);
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0]).toEqual({ url: `/console/security_signals/${SIGNAL.signal_id}/actions/${action}`, body: { reason_code: reason } });
  });

  it('closes the dialog when the server records the action, while the signal reads still refresh', async () => {
    const calls = serveTriage();
    // An active signal read whose refetch does not settle: the dialog must
    // not wait for the list, the detail and the overview to be read again.
    let reads = 0;
    function SignalRead(): ReactNode {
      useQuery({
        queryKey: ['/console/security_signals/aggregates'],
        queryFn: () => {
          reads += 1;
          return reads === 1 ? Promise.resolve({}) : new Promise<never>(() => undefined);
        },
      });
      return null;
    }
    renderAdminRoute(<><SignalRead /><SecuritySignalTriage detail={SIGNAL} /></>);
    await waitFor(() => expect(reads).toBe(1));
    await confirmAction('false_positive', 'test_traffic');
    await waitFor(() => expect(calls).toHaveLength(1));
    await waitFor(() => expect(screen.queryByTestId('security-signal-action-dialog')).not.toBeInTheDocument());
    expect(reads).toBe(2);
  });

  it('asks for the reason again on the next action', async () => {
    const calls = serveTriage();
    render();
    await confirmAction('false_positive', 'test_traffic');
    await waitFor(() => expect(calls).toHaveLength(1));
    await waitFor(() => expect(screen.queryByTestId('security-signal-action-dialog')).not.toBeInTheDocument());
    fireEvent.click(screen.getByTestId('security-signal-action-open_user'));
    const dialog = await screen.findByTestId('security-signal-action-dialog');
    expect(screen.getByTestId('security-signal-action-dialog-reason')).toHaveValue('');
    expect(within(dialog).getByRole('button', { name: screen.getByTestId('security-signal-action-open_user').textContent ?? '' })).toBeDisabled();
  });

  it('suspend_agent is disabled without safety.suspend', async () => {
    setActions([SIGNAL_ACTION.review, SIGNAL_ACTION.reidentify]);
    render();
    await waitFor(() => expect(screen.getByTestId('security-signal-action-suspend_agent')).toBeDisabled());
    expect(screen.getByTestId('security-signal-action-suspend_agent-reason')).toHaveTextContent('kill switch permission');
    expect(screen.getByTestId('security-signal-action-false_positive')).toBeEnabled();
  });

  it('suspend_agent is disabled when the signal names no agent', async () => {
    render({ ...SIGNAL, target: null });
    await waitFor(() => expect(screen.getByTestId('security-signal-action-suspend_agent')).toBeDisabled());
    expect(screen.getByTestId('security-signal-action-suspend_agent-reason')).toHaveTextContent('names no agent');
  });

  it('open user is disabled without security.signals.reidentify', async () => {
    setActions([SIGNAL_ACTION.review, SIGNAL_ACTION.suspend]);
    render();
    await waitFor(() => expect(screen.getByTestId('security-signal-action-open_user')).toBeDisabled());
    expect(screen.getByTestId('security-signal-action-open_user-reason')).toHaveTextContent('re-identification permission');
  });

  it('open user records the action and links to the Users page', async () => {
    serveTriage();
    render();
    await confirmAction('open_user', 'other');
    expect(await screen.findByTestId('security-signal-open-user-link')).toHaveAttribute('href', '/console/users');
  });

  it('shows the server refusal as a message and does not retry', async () => {
    const calls = serveTriage(403);
    render();
    await confirmAction('suspend_agent', 'confirmed_abuse');
    expect(await screen.findByTestId('security-signal-action-dialog-error')).toHaveTextContent('safety.suspend');
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(calls).toHaveLength(1);
  });
});
