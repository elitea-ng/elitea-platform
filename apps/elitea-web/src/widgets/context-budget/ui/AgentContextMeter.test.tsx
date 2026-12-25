import type { ReactElement } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import { AgentContextMeter } from './AgentContextMeter';

const BASE = '/api/v2';
const STATUS_URL = `${BASE}/elitea_core/context_analytics/prompt_lib/00000007-0000-4000-8001-000000000000/00000042-0000-4000-8001-000000000000`;

function wrap(ui: ReactElement): ReactElement {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return <QueryClientProvider client={client}>{ui}</QueryClientProvider>;
}

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('AgentContextMeter', () => {
  it("shows each agent's own occupancy, and says when it was summarised while idle", async () => {
    server.use(http.get(STATUS_URL, () => HttpResponse.json({
      current_tokens: 1, max_tokens: 2,
      agent_contexts: [
        { participant_id: '00000005-0000-4000-8001-000000000000', current_tokens: 116000, max_tokens: 128000, idle_compacted: false, active: false },
        { participant_id: '00000006-0000-4000-8001-000000000000', current_tokens: 8000, max_tokens: 200000, idle_compacted: true, active: false },
      ],
    })));
    const { findByTestId } = renderWithTheme(wrap(
      <>
        <AgentContextMeter projectId={'00000007-0000-4000-8001-000000000000'} conversationId={'00000042-0000-4000-8001-000000000000'} participantId={'00000005-0000-4000-8001-000000000000'} />
        <AgentContextMeter projectId={'00000007-0000-4000-8001-000000000000'} conversationId={'00000042-0000-4000-8001-000000000000'} participantId={'00000006-0000-4000-8001-000000000000'} />
      </>,
    ));
    const first = await findByTestId('agent-context-meter-00000005-0000-4000-8001-000000000000');
    expect(first.dataset.percentage).toBe('91');
    expect(first.textContent).toContain('91%');
    const second = await findByTestId('agent-context-meter-00000006-0000-4000-8001-000000000000');
    expect(second.dataset.idleCompacted).toBe('true');
    expect(second.textContent).toContain('Summarised while idle');
  });

  it('renders nothing for an agent that has not answered', async () => {
    server.use(http.get(STATUS_URL, () => HttpResponse.json({ agent_contexts: [] })));
    const { container } = renderWithTheme(wrap(<AgentContextMeter projectId={'00000007-0000-4000-8001-000000000000'} conversationId={'00000042-0000-4000-8001-000000000000'} participantId={'00000005-0000-4000-8001-000000000000'} />));
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(container.querySelector('[data-testid^="agent-context-meter"]')).toBeNull();
  });
});
