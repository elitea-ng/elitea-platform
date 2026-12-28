/**
 * The run history takes its spacing from the scale, and the notice of a partial
 * output its colour from the theme roles (ADR-0062 stage 4): the history of
 * conversations, the history of editor tests, and the trace of a run.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { delay, http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';
import { guid } from '@/test/guid';
import { rulesOf } from '@/test/rulesOf';
import { server } from '@/test/setup';

import { PageControls } from './EditorTestRunHistoryControls';
import { RunHistoryExchange } from './RunHistoryExchange';
import { RunHistoryPanel } from './RunHistoryPanel';
import { RunHistoryTrace } from './RunHistoryTrace';

const [PROJECT, AGENT, CHAT, GROUP, STEP] = [guid(1), guid(9), guid(42), guid(100), guid(7)];
const API = '/api/v2/elitea_core';
const identity = { revision: 1, actor_id: guid(1), project_id: PROJECT, application_id: AGENT, application_version_id: guid(12) };
const chat = { id: CHAT, name: 'Invoices', created_at: '2026-10-02T15:00:00Z', updated_at: '2026-10-02T15:01:00Z', duration: 0, message_groups_count: 2, is_pinned: false, is_archived: false, meta: { is_hidden: true, editor_test: identity } };
const step = { id: STEP, message_group_id: GROUP, kind: 'tool_call', tool_name: 'get_issue', is_error: false, started_at: '2026-10-02T15:00:10Z', finished_at: '2026-10-02T15:00:12Z' };

const gapOf = (element: Element | null | undefined): string => getComputedStyle(element as Element).gap;
/** Read from the rule: jsdom does not give the sides of a `padding` that is a `calc()`. */
const expectPadding = (element: Element, value: number): void => expect(rulesOf(element)).toContain(`padding: ${spacingStep(value)};`);

function show(ui: React.ReactElement): void {
  renderWithTheme(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{ui}</QueryClientProvider>);
}
const panel = (editorTest: boolean): React.ReactElement => (
  <RunHistoryPanel projectId={PROJECT} entityName="application" entityId={AGENT} editorTest={editorTest} onClose={vi.fn()} />
);
const chats = (): void => server.use(http.get(`${API}/conversations/prompt_lib/${PROJECT}`, () => HttpResponse.json({ total: 1, rows: [chat] })));
const waits = (path: string): void => server.use(http.get(`${API}/${path}`, () => delay('infinite')));

beforeEach(() => configureGeneratedClient({ baseUrl: '/api/v2' }));
afterEach(() => resetGeneratedClient());

describe('the history of conversations', () => {
  it('has the scale between its parts, and between the list and the trace', async () => {
    chats();
    show(panel(false));
    await screen.findByTestId('run-history-no-selection');
    expect(gapOf(screen.getByTestId('run-history-body'))).toBe(spacingStep(3));
    expect(gapOf(screen.getByTestId('run-history-panel'))).toBe(spacingStep(1.5));
  });
});

describe('the history of editor tests', () => {
  it('has the scale between its parts, and between the runs and the trace', async () => {
    chats();
    server.use(
      http.get(`${API}/conversation/prompt_lib/${PROJECT}/${CHAT}`, () =>
        HttpResponse.json({ id: CHAT, source: 'editor_test', is_private: true, name: 'Invoices', meta: chat.meta, editor_test_runs: { rows: [], limit: 50, offset: 0, has_more: false } }),
      ),
    );
    show(panel(true));
    await screen.findByTestId('run-history-no-selection');
    expect(gapOf(screen.getByTestId('editor-test-run-history-columns'))).toBe(spacingStep(3));
    expect(gapOf(screen.getByTestId('editor-test-run-history-body'))).toBe(spacingStep(1.5));
    expect(gapOf(screen.getByTestId('run-history-panel'))).toBe(spacingStep(1.5));
  });

  it('has the scale between the buttons of its pages', () => {
    show(<PageControls offset={0} hasMore onPage={vi.fn()} />);
    expect(gapOf(screen.getByTestId('editor-test-context-pages'))).toBe(spacingStep(1.5));
  });
});

describe('while it loads', () => {
  it.each([
    ['the history of conversations', false],
    ['the history of editor tests', true],
  ])('has the scale around the ring of %s', async (_name, editorTest) => {
    waits(`conversations/prompt_lib/${PROJECT}`);
    show(panel(editorTest));
    expectPadding(await screen.findByTestId('run-history-loading'), 4);
  });

  it('has the scale around the ring of the trace', async () => {
    waits(`message_traces/prompt_lib/${PROJECT}/${CHAT}`);
    show(<RunHistoryTrace projectId={PROJECT} conversationId={CHAT} />);
    expectPadding(await screen.findByTestId('run-history-trace-loading'), 2);
  });
});

describe('a selected run', () => {
  it('has the scale between its messages and under them', async () => {
    server.use(
      http.get(`${API}/conversation/prompt_lib/${PROJECT}/${CHAT}`, () =>
        HttpResponse.json({ ...chat, message_groups: [{ id: GROUP, role: 'user', message_items: [{ item_type: 'text_message', item_details: { content: 'Check the totals.' } }] }] }),
      ),
    );
    show(<RunHistoryExchange projectId={PROJECT} conversationId={CHAT} />);
    const exchange = await screen.findByTestId('run-history-exchange');
    expect(gapOf(exchange)).toBe(spacingStep(1));
    expect(getComputedStyle(exchange).marginBottom).toBe(spacingStep(2));
  });

  it('has the scale in its trace, and a partial output in the warning role', async () => {
    const attrs = { tool_output_chunks: { received: 2, total: 5, complete: false } };
    server.use(
      http.get(`${API}/message_traces/prompt_lib/${PROJECT}/${CHAT}`, () => HttpResponse.json({ total: 1, rows: [step] })),
      http.get(`${API}/message_trace/prompt_lib/${PROJECT}/${STEP}`, () => HttpResponse.json({ ...step, attrs, tool_output: 'the first part' })),
    );
    show(<RunHistoryTrace projectId={PROJECT} conversationId={CHAT} />);
    await userEvent.setup().click(await screen.findByTestId('run-history-trace-step'));
    const partial = await screen.findByTestId('run-history-trace-output-partial');
    expect(rulesOf(partial)).toMatch(/[{;]\s*color: var\(--el-palette-role-warning\)/);
    expect(getComputedStyle(screen.getByTestId('run-history-trace-detail')).paddingTop).toBe(spacingStep(1.5));
    expect(gapOf(screen.getByTestId('run-history-trace'))).toBe(spacingStep(1.5));
  });
});
