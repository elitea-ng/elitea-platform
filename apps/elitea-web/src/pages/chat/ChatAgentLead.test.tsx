/**
 * The lead agent (ADR-0050 decision 7d, issue 1612): the "Lead" badge and the
 * row menu that makes an agent the lead or clears it. Updating a
 * conversation replaces its whole meta, so the write must keep every other
 * key (`metaWithLead`).
 */
import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ThemeProvider } from '@mui/material/styles';
import { act, fireEvent, render, renderHook, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AgentLeadControl, hasSeveralAgents, useConversationLead } from './ChatAgentLead';

const BASE = '/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function wrapper({ children }: { readonly children: ReactNode }): ReactNode {
  return <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>;
}

beforeEach(() => { configureGeneratedClient({ baseUrl: BASE }); });
afterEach(() => { resetGeneratedClient(); });

describe('useConversationLead', () => {
  it('writes the lead into the meta it was given, keeping its other keys, and clears it with no id', async () => {
    const bodies: unknown[] = [];
    server.use(
      http.put(`${BASE}/elitea_core/conversation/prompt_lib/00000077-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000`, async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        return HttpResponse.json({ id: '00000005-0000-4000-8001-000000000000', name: 'Conversation', meta: (body as { meta?: unknown }).meta });
      }),
    );
    const meta = { steps_limit: 25, internal_tools: ['planner'] };
    const { result, rerender } = renderHook(
      ({ current }: { current: Record<string, unknown> }) => useConversationLead({ projectId: '00000077-0000-4000-8001-000000000000', conversationId: '00000005-0000-4000-8001-000000000000', meta: current }),
      { wrapper, initialProps: { current: meta } },
    );
    expect(result.current.leadParticipantId).toBeUndefined();

    await act(async () => { await result.current.setLead('00000013-0000-4000-8001-000000000000'); });
    expect(bodies[0]).toEqual({ meta: { steps_limit: 25, internal_tools: ['planner'], floor: { policy: 'lead', lead_participant_id: '00000013-0000-4000-8001-000000000000' } } });
    expect(result.current.leadParticipantId).toBe('00000013-0000-4000-8001-000000000000');

    const withLead = { ...meta, floor: { policy: 'lead', lead_participant_id: '00000013-0000-4000-8001-000000000000' } };
    rerender({ current: withLead });
    expect(result.current.leadParticipantId).toBe('00000013-0000-4000-8001-000000000000');

    await act(async () => { await result.current.setLead(undefined); });
    expect(bodies[1]).toEqual({ meta: { steps_limit: 25, internal_tools: ['planner'] } });
    await waitFor(() => { expect(result.current.leadParticipantId).toBeUndefined(); });
  });
});

describe('AgentLeadControl', () => {
  function renderControl(participantId: string, leadParticipantId: string, onSetLead = vi.fn()) {
    render(
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <AgentLeadControl participantId={participantId} leadParticipantId={leadParticipantId} onSetLead={onSetLead} />
      </ThemeProvider>,
    );
    return onSetLead;
  }

  it('makes a non-lead agent the lead', () => {
    const onSetLead = renderControl('00000012-0000-4000-8001-000000000000', '00000013-0000-4000-8001-000000000000');
    expect(screen.queryByTestId('participant-lead-badge')).toBeNull();
    fireEvent.click(screen.getByTestId('participant-lead-menu'));
    fireEvent.click(screen.getByTestId('participant-lead-make'));
    expect(onSetLead).toHaveBeenCalledWith('00000012-0000-4000-8001-000000000000');
  });

  it('badges the lead and clears it', () => {
    const onSetLead = renderControl('00000013-0000-4000-8001-000000000000', '00000013-0000-4000-8001-000000000000');
    expect(screen.getByTestId('participant-lead-badge')).toHaveTextContent('Lead');
    fireEvent.click(screen.getByTestId('participant-lead-menu'));
    fireEvent.click(screen.getByTestId('participant-lead-clear'));
    expect(onSetLead).toHaveBeenCalledWith(undefined);
  });

  it('opens the agent\'s model in this thread from its menu, only once the conversation exists (#3145)', () => {
    const onModel = vi.fn();
    render(
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <AgentLeadControl participantId={'00000012-0000-4000-8001-000000000000'} leadParticipantId={'00000013-0000-4000-8001-000000000000'} onSetLead={vi.fn()} onModel={onModel} />
      </ThemeProvider>,
    );
    fireEvent.click(screen.getByTestId('participant-lead-menu'));
    fireEvent.click(screen.getByTestId('participant-model'));
    expect(onModel).toHaveBeenCalledTimes(1);
  });

  it('offers no model item without a conversation', () => {
    renderControl('00000012-0000-4000-8001-000000000000', '00000013-0000-4000-8001-000000000000');
    fireEvent.click(screen.getByTestId('participant-lead-menu'));
    expect(screen.queryByTestId('participant-model')).toBeNull();
  });

  it('is offered only with two or more agents', () => {
    expect(hasSeveralAgents([{ entity_name: 'application' }, { entity_name: 'user' }])).toBe(false);
    expect(hasSeveralAgents([{ entity_name: 'application' }, { entity_name: 'application' }])).toBe(true);
  });
});
