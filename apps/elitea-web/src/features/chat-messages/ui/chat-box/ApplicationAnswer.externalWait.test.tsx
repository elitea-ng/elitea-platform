/**
 * The "wait for CI" card inside an answer (ADR-0045 Amendment 1, story C3, issue 4122): placement (coordinator, a
 * nested agent's accordion), no generic answer button for it or for an unknown kind, Stop, Check now, Continue now,
 * the live poll event, a re-opened stream, and the card leaving when the ledger resolves it. msw answers the routes;
 * the `shared/api/sse` double stands in for the browser `EventSource`.
 */
import type { ReactNode } from 'react';
import { useState } from 'react';

import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { resetConfigForTests } from '@/shared/config/get-config';
import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';
import { server } from '@/test/setup';

import { CARD_KEY, WAIT_ID, WAIT_RESPONSE, waitCardWire, waitFixture } from '../../__tests__/externalWaitFixtures';
import { cardToInterrupt, readInterruptCard } from '../../lib/fanoutFrames';
import { dropLedgerCardFromMessage } from '../../lib/interruptLedger';
import type { ChatMessage } from '../../lib/convertMessagesToChatHistory';
import { EXTERNAL_WAIT_UPDATED_EVENT } from '../../model/useExternalWaits';
import { ApplicationAnswer } from './ApplicationAnswer';

const globals = globalThis as unknown as Record<string, unknown>;
const PREFIX = `/api/v2/elitea_core/task/prompt_lib/00000007-0000-4000-8001-000000000000/${WAIT_RESPONSE}/external-waits`;
const CONVERSATION = 'c0000000-0000-4000-8000-000000000001';
let registry: TestEventSourceRegistry;

function interruptOf(wire: Record<string, unknown>) {
  const card = readInterruptCard(wire);
  if (!card) throw new Error('fixture card not read');
  return cardToInterrupt(card);
}

function answerWith(interrupts: readonly object[], toolActions: readonly object[] = []): ChatMessage {
  return { id: WAIT_RESPONSE, role: 'assistant', content: '', toolActions, hitlInterrupts: interrupts } as unknown as ChatMessage;
}

const stepIn = (name: string, callId: string) => ({
  id: `s-${callId}`, type: 'tool', name: 'wait_for_ci', status: 'complete', created_at: '2026-12-20T10:00:00Z', timestamp: '2026-12-20T10:00:00Z', toolOutputs: 'paused',
  parent_agent_name: name, parent_agent_call_id: callId, parent_agent_path: [{ name, call_id: callId }],
});

function renderAnswer(answer: ChatMessage, onStopRun: (id: string) => void = vi.fn()) {
  return renderWithQueryAndTheme(
    <ApplicationAnswer
      answer={answer}
      messageId={answer.id}
      toolActions={answer.toolActions}
      hitl={{ hitlInterrupts: answer.hitlInterrupts, onHitlResume: vi.fn(), onStopRun }}
      feedback={{ projectId: '00000007-0000-4000-8001-000000000000', enabled: true }}
    />,
  );
}

function listing(waits = [waitFixture()]): { readonly calls: () => number } {
  let calls = 0;
  server.use(http.get(PREFIX, () => { calls += 1; return HttpResponse.json({ waits }); }));
  return { calls: () => calls };
}

beforeEach(() => {
  registry = installTestEventSource();
  globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: 'public-1' };
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  registry.restore();
  delete globals['elitea_ui_config'];
  resetConfigForTests();
  resetGeneratedClient();
});

describe('the wait for CI card in an answer', () => {
  it('shows the wait read from the list, with Stop, Check now and Continue now and no generic answer button', async () => {
    listing();
    const onStopRun = vi.fn();
    renderAnswer(answerWith([interruptOf(waitCardWire())]), onStopRun);
    expect(await screen.findByText('Waiting for CI on #123 (0123abc)')).toBeInTheDocument();
    expect(screen.queryByTestId('chat-hitl-actions')).toBeNull();
    expect(screen.queryByTestId('chat-static-pause-continue-button')).toBeNull();
    fireEvent.click(screen.getByTestId('chat-external-wait-stop'));
    expect(onStopRun).toHaveBeenCalledWith(WAIT_RESPONSE);
  });

  it('renders the plain waiting card, Stop only, for a kind this build does not know', () => {
    listing([]);
    renderAnswer(answerWith([interruptOf(waitCardWire({ kind: 'approval_from_the_future', available_actions: ['wish'], display: { message: 'Waiting for the deploy window.' } }))]));
    expect(screen.getByText('Waiting for the deploy window.')).toBeInTheDocument();
    expect(screen.getByTestId('chat-external-wait-stop')).toBeInTheDocument();
    expect(screen.queryByTestId('chat-external-wait-continue')).toBeNull();
    expect(screen.queryByTestId('chat-hitl-actions')).toBeNull();
  });

  it('puts a nested agent\'s wait inside that agent\'s accordion', async () => {
    listing([waitFixture({ agent_path: ['Builder'] })]);
    renderAnswer(answerWith([interruptOf(waitCardWire({}, [{ name: 'Builder', call_id: 'call-b' }]))], [stepIn('Builder', 'call-b')]));
    const bucket = screen.getAllByTestId('chat-answer-nested-agent-accordion-details-Builder').at(-1) as HTMLElement;
    expect(within(bucket).getByTestId('chat-external-wait-card')).toBeInTheDocument();
    expect(await within(bucket).findByText('Waiting for CI on #123 (0123abc)')).toBeInTheDocument();
  });

  it('reads the list when the card appears, and listens on the project plane for polls', async () => {
    const { calls } = listing();
    renderAnswer(answerWith([interruptOf(waitCardWire())]));
    await waitFor(() => expect(calls()).toBe(1));
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    expect(registry.getSources()[0]?.url).toBe('/api/v2/events/prompt_lib/00000007-0000-4000-8001-000000000000');
  });

  it('updates the counts from the poll event without a refetch, for this response only', async () => {
    const { calls } = listing();
    renderAnswer(answerWith([interruptOf(waitCardWire())]));
    await screen.findByText('Waiting for CI on #123 (0123abc)');
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    const data = { conversation_id: CONVERSATION, root_response_id: WAIT_RESPONSE, wait_id: WAIT_ID, last_checked_at: '2026-12-20T14:10:00Z', checks: { total: 18, running: 1, passed: 17, failed: 0 } };
    act(() => { registry.emit(EXTERNAL_WAIT_UPDATED_EVENT, JSON.stringify({ ...data, root_response_id: '30000000-0000-4000-8000-000000000009', checks: { total: 18, running: 0, passed: 18, failed: 0 } })); });
    expect(screen.getByTestId('chat-external-wait-detail')).toHaveTextContent('3 of 18 checks running');
    act(() => { registry.emit(EXTERNAL_WAIT_UPDATED_EVENT, 'not json'); });
    act(() => { registry.emit(EXTERNAL_WAIT_UPDATED_EVENT, JSON.stringify(data)); });
    expect(screen.getByTestId('chat-external-wait-detail')).toHaveTextContent('1 of 18 checks running');
    expect(calls()).toBe(1);
  });

  it('reads the list again when the project stream re-opens, never on its first open', async () => {
    const { calls } = listing();
    renderAnswer(answerWith([interruptOf(waitCardWire())]));
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    act(() => { registry.emit('open'); });
    expect(calls()).toBe(1);
    act(() => { registry.emit('open'); });
    await waitFor(() => expect(calls()).toBe(2));
  });

  it('Check now posts the check and shows the new counts', async () => {
    listing();
    server.use(http.post(`${PREFIX}/${WAIT_ID}/check`, () => HttpResponse.json({ wait_id: WAIT_ID, state: 'waiting', last_checked_at: '2026-12-20T14:20:00Z', checks: { total: 18, running: 0, passed: 18, failed: 0 } })));
    renderAnswer(answerWith([interruptOf(waitCardWire())]));
    await screen.findByText('Waiting for CI on #123 (0123abc)');
    fireEvent.click(screen.getByTestId('chat-external-wait-check'));
    await waitFor(() => expect(screen.getByTestId('chat-external-wait-detail').textContent).toMatch(/18 checks finished$/u));
  });

  it('a check that came too soon shows the seconds and disables Check now', async () => {
    listing();
    server.use(http.post(`${PREFIX}/${WAIT_ID}/check`, () => HttpResponse.json({ error: 'external_wait_check_too_soon', message: 'm' }, { status: 429, headers: { 'Retry-After': '30' } })));
    renderAnswer(answerWith([interruptOf(waitCardWire())]));
    await screen.findByText('Waiting for CI on #123 (0123abc)');
    fireEvent.click(screen.getByTestId('chat-external-wait-check'));
    expect(await screen.findByTestId('chat-external-wait-notice')).toHaveTextContent(/You can check again in (29|30) s/u);
    expect(screen.getByTestId('chat-external-wait-check')).toBeDisabled();
  });

  it('Continue now posts the continue; a 403 says why, and the card stays', async () => {
    listing([waitFixture()]);
    let continued = 0;
    server.use(http.post(`${PREFIX}/${WAIT_ID}/continue`, () => { continued += 1; return HttpResponse.json({ error: 'forbidden', message: 'm' }, { status: 403 }); }));
    renderAnswer(answerWith([interruptOf(waitCardWire())]));
    await screen.findByText('Waiting for CI on #123 (0123abc)');
    fireEvent.click(screen.getByTestId('chat-external-wait-continue'));
    expect(await screen.findByTestId('chat-external-wait-notice')).toHaveTextContent('You are not allowed to do that for this run.');
    expect(continued).toBe(1);
    expect(screen.getByTestId('chat-external-wait-card')).toBeInTheDocument();
  });

  it('Continue now accepted shows "Continuing…"', async () => {
    listing();
    server.use(http.post(`${PREFIX}/${WAIT_ID}/continue`, () => HttpResponse.json({ wait_id: WAIT_ID, state: 'decided', replay: false })));
    renderAnswer(answerWith([interruptOf(waitCardWire())]));
    await screen.findByText('Waiting for CI on #123 (0123abc)');
    fireEvent.click(screen.getByTestId('chat-external-wait-continue'));
    await waitFor(() => expect(screen.getByTestId('chat-external-wait-detail')).toHaveTextContent('Continuing…'));
  });

  it('a 409 on Check now is quiet: no notice, the list is read again', async () => {
    const { calls } = listing();
    server.use(http.post(`${PREFIX}/${WAIT_ID}/check`, () => HttpResponse.json({ error: 'external_wait_not_open', message: 'm' }, { status: 409 })));
    renderAnswer(answerWith([interruptOf(waitCardWire())]));
    await screen.findByText('Waiting for CI on #123 (0123abc)');
    fireEvent.click(screen.getByTestId('chat-external-wait-check'));
    await waitFor(() => expect(calls()).toBe(2));
    expect(screen.queryByTestId('chat-external-wait-notice')).toBeNull();
  });

  it('leaves with the ledger\'s resolved frame', () => {
    function Resolvable(): ReactNode {
      const [history, setHistory] = useState<readonly ChatMessage[]>([answerWith([interruptOf(waitCardWire())])]);
      const [message] = history;
      return (
        <>
          <button type="button" data-testid="resolve" onClick={() => setHistory((previous) => dropLedgerCardFromMessage(previous, WAIT_RESPONSE, CARD_KEY))}>resolve</button>
          {message && <ApplicationAnswer answer={message} messageId={message.id} toolActions={message.toolActions} hitl={{ hitlInterrupts: message.hitlInterrupts }} feedback={{ projectId: '00000007-0000-4000-8001-000000000000', enabled: true }} />}
        </>
      );
    }
    renderWithQueryAndTheme(<Resolvable />);
    expect(screen.getByTestId('chat-external-wait-card')).toBeInTheDocument();
    fireEvent.click(screen.getByTestId('resolve'));
    expect(screen.queryByTestId('chat-external-wait-card')).toBeNull();
  });

  it('says how each wait ended, one line per wait in order, and marks the ones the platform ended itself', () => {
    const entry = { wait_id: WAIT_ID, outcome: null, resumed_by: 'condition', person_id: null, person_name: null, counts: null, waited_minutes: 360 };
    const answer = { id: WAIT_RESPONSE, role: 'assistant', content: 'Merged.', toolActions: [], externalWaitResumes: [
      { ...entry, status: 'timed_out', resumed_by: 'timeout', continued_automatically: true },
      { ...entry, status: 'resumed_early', resumed_by: 'person', person_name: 'Ada', counts: { pending: 3 }, continued_automatically: false },
    ] } as unknown as ChatMessage;
    renderAnswer(answer);
    const lines = screen.getAllByTestId('chat-message-external-wait-resume');
    expect(lines.map((line) => line.textContent)).toEqual([
      'Stopped waiting after 6 h (timed out). Continuing.',
      'Continued by Ada before CI finished: 3 checks still running.',
    ]);
    expect(lines.map((line) => line.getAttribute('data-automatic'))).toEqual(['true', 'false']);
  });
});
