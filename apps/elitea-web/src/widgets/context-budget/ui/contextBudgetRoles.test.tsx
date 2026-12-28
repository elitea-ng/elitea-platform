/**
 * The context budget takes its colours from the theme roles (ADR-0062 stage 4):
 * the card in the chat's right rail, its form in the collapsed rail, and the
 * meter in an agent's row.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { guid } from '@/test/guid';
import { rulesOf } from '@/test/rulesOf';
import { server } from '@/test/setup';

import { toContextBudgetStats, type ContextBudgetStats } from '../lib/contextStatus';
import { AgentContextMeter } from './AgentContextMeter';
import { ContextBudgetCollapsed, ContextBudgetPanel } from './ContextBudgetPanel';

const role = (name: string): string => `var(--el-palette-role-${name})`;
/** `color` itself, at any place in the rule: not `background-color`. */
const expectText = (element: Element): void => expect(rulesOf(element)).toMatch(/[{;]\s*color: var\(--el-palette-role-text\)/);
const expectFill = (element: Element | null | undefined, name: string): void => {
  if (!element) throw new Error('no element to read');
  expect(rulesOf(element)).toContain(`background-color: ${role(name)}`);
};

function stats(): ContextBudgetStats {
  const read = toContextBudgetStats({
    current_tokens: 12000,
    max_tokens: 128000,
    message_groups_in_context: 9,
    strategy_name: 'sliding_window',
    context_analytics: { summaries_generated: 3 },
  });
  if (!read) throw new Error('fixture did not narrow');
  return read;
}

describe('the card in the rail', () => {
  beforeEach(() => {
    renderWithTheme(<ContextBudgetPanel stats={stats()} />);
  });

  it('has the border role around it', () => {
    expect(rulesOf(screen.getByTestId('context-budget-panel'))).toContain(`border: 0.0625rem solid ${role('border')}`);
  });

  it.each([
    ['the title', () => screen.getByText('Context Budget')],
    ['the token count', () => screen.getByTestId('context-budget-tokens')],
    ['the percentage', () => screen.getByTestId('context-budget-utilization')],
    ['the value of a row', () => screen.getByText('sliding window')],
  ])('has %s in the text role', (_name, find) => {
    expectText(find());
  });

  it('fills the bar with the success role, on a track in the border role', () => {
    const bar = screen.getByTestId('context-budget-progress');
    expectFill(bar, 'success');
    expectFill(bar.previousElementSibling, 'border');
  });
});

describe('the collapsed rail', () => {
  it('has its line in the success role', () => {
    renderWithTheme(<ContextBudgetCollapsed stats={stats()} />);
    expectFill(screen.getByTestId('context-budget-progress'), 'success');
  });
});

describe("the meter in an agent's row", () => {
  beforeEach(() => configureGeneratedClient({ baseUrl: '/api/v2' }));
  afterEach(() => resetGeneratedClient());

  it('fills with the success role, on a track in the border role', async () => {
    const [project, conversation, agent] = [guid(1), guid(2), guid(3)];
    server.use(
      http.get(`/api/v2/elitea_core/context_analytics/prompt_lib/${project}/${conversation}`, () =>
        HttpResponse.json({ agent_contexts: [{ participant_id: agent, current_tokens: 8000, max_tokens: 200000 }] }),
      ),
    );
    renderWithTheme(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <AgentContextMeter projectId={project} conversationId={conversation} participantId={agent} />
      </QueryClientProvider>,
    );
    const [track, fill] = (await screen.findByTestId(`agent-context-meter-${agent}`)).firstElementChild?.children ?? [];
    expectFill(track, 'border');
    expectFill(fill, 'success');
  });
});
