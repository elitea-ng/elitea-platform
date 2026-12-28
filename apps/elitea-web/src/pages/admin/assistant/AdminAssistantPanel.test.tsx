/**
 * The console assistant's panel (ADR-0064 section 4, issue 3831): the opening
 * and the closing on the server, the sentence for each refusal, the sign-in
 * round trip, a turn read from its events, the plan card, the fifteen minutes,
 * and what an answer may show.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, render, screen, waitFor } from '@testing-library/react';
import { ThemeProvider } from '@mui/material/styles';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { getOpenConsoleAssistantPanelResponseMock, getStartConsoleAssistantTurnResponseMock } from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { AdminAssistantPanel } from './AdminAssistantPanel';
import { takePanelReturn, type PanelNavigator } from './useAssistantPanel';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const PANEL_ID = '6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b';
const PLAN_ID = 'pl_0123456789abcdef0123456789abcdef';
const EVENTS_URL = '/api/v2/console/assistant/turns/7a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d/5c1f0a2e-9b3d-4e7f-8a6b-1d2c3e4f5a6b/events';

let opened = 0;
let closed: string[] = [];
let asked: string[] = [];
let sources: TestEventSourceRegistry;

function serve(open: { readonly status?: number; readonly body?: Record<string, unknown>; readonly headers?: Record<string, string> } = {}, personalData: 'shown' | 'hidden' = 'hidden', expiresInMs = 900_000): void {
  server.use(
    http.post('*/console/assistant/panels', () => {
      opened += 1;
      if (open.status !== undefined) return HttpResponse.json(open.body, { status: open.status, ...(open.headers === undefined ? {} : { headers: open.headers }) });
      return HttpResponse.json(
        { ...getOpenConsoleAssistantPanelResponseMock(), panel_id: PANEL_ID, expires_at: new Date(Date.now() + expiresInMs).toISOString(), personal_data: personalData },
        { status: 201 },
      );
    }),
    http.delete('*/console/assistant/panels/:id', ({ params }) => {
      closed.push(String(params['id']));
      return new HttpResponse(null, { status: 204 });
    }),
    http.post('*/console/assistant/panels/:id/turns', async ({ request }) => {
      asked.push(((await request.json()) as { message: string }).message);
      return HttpResponse.json({ ...getStartConsoleAssistantTurnResponseMock(), events_url: EVENTS_URL }, { status: 202 });
    }),
  );
}

interface Mounted {
  readonly onClose: ReturnType<typeof vi.fn>;
  readonly onNavigate: ReturnType<typeof vi.fn>;
  readonly navigator: PanelNavigator & { readonly assign: ReturnType<typeof vi.fn> };
  readonly unmount: () => void;
}

function mount(): Mounted {
  const onClose = vi.fn();
  const onNavigate = vi.fn();
  const navigator = { assign: vi.fn(), currentPath: () => '/console/users' };
  const { unmount } = render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <AdminAssistantPanel onClose={onClose} onNavigate={onNavigate} navigator={navigator} />
    </ThemeProvider>,
  );
  return { onClose, onNavigate, navigator, unmount };
}

function frame(data: Record<string, unknown>): void {
  act(() => {
    sources.emit('execution.node_event', JSON.stringify(data));
  });
}

async function ask(user: ReturnType<typeof userEvent.setup>, question: string): Promise<void> {
  await user.type(await screen.findByTestId('assistant-input'), question);
  await user.click(screen.getByTestId('assistant-send'));
  await waitFor(() => expect(sources.getOpen()).toHaveLength(1));
}

beforeEach(() => {
  opened = 0;
  closed = [];
  asked = [];
  window.sessionStorage.clear();
  configureGeneratedClient({ baseUrl: '/api/v2' });
  sources = installTestEventSource();
});

afterEach(() => {
  sources.restore();
  resetGeneratedClient();
});

describe('opening and closing', () => {
  it('opens a panel on the server once, says what the assistant is, and focuses the question field', async () => {
    serve();
    mount();
    expect(await screen.findByTestId('assistant-input')).toBeInTheDocument();
    expect(opened).toBe(1);
    expect(screen.getByText(/It never applies one/)).toBeInTheDocument();
    expect(screen.getByText(/It does not see personal data/)).toBeInTheDocument();
    await waitFor(() => expect(document.activeElement).toBe(screen.getByTestId('assistant-input')));
  });

  it('says when the assistant may read personal data', async () => {
    serve({}, 'shown');
    mount();
    expect(await screen.findByText(/may read personal data such as names/)).toBeInTheDocument();
  });

  it('has no stop button: the server has no route to stop a turn', async () => {
    serve();
    mount();
    await screen.findByTestId('assistant-input');
    expect(screen.queryByRole('button', { name: /stop/i })).toBeNull();
  });

  it('closes the panel on the server when it goes away', async () => {
    serve();
    const { unmount } = mount();
    await screen.findByTestId('assistant-input');
    unmount();
    await waitFor(() => expect(closed).toEqual([PANEL_ID]));
  });

  it('closes the panel on the server when the page is left', async () => {
    serve();
    mount();
    await screen.findByTestId('assistant-input');
    window.dispatchEvent(new Event('pagehide'));
    await waitFor(() => expect(closed).toContain(PANEL_ID));
  });

  it('closes on Escape and by its button, and names itself for a screen reader', async () => {
    serve();
    const user = userEvent.setup();
    const { onClose } = mount();
    await screen.findByTestId('assistant-input');
    expect(screen.getByRole('complementary', { name: 'Console assistant' })).toBeInTheDocument();
    await user.keyboard('{Escape}');
    expect(onClose).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole('button', { name: 'Close the console assistant' }));
    expect(onClose).toHaveBeenCalledTimes(2);
  });
});

describe('a refusal to open', () => {
  it.each([
    ['an elevation', 403, 'admin_assistant.elevation_active', /not available while an elevation is running/],
    ['a sealed session', 403, 'admin_assistant.sealed_session', /emergency access session/],
    ['the switch', 403, 'admin_assistant.switched_off', /is switched off/],
    ['no readiness', 503, 'admin_assistant.not_ready', /not ready yet/],
    ['a missing permission', 403, 'admin.permission_not_held', /may not use the console assistant/],
  ])('says it in one sentence for %s', async (_name, status, code, sentence) => {
    serve({ status, body: { error: 'x', code } });
    mount();
    expect(await screen.findByTestId('assistant-refusal')).toHaveTextContent(sentence);
    expect(screen.queryByTestId('assistant-input')).toBeNull();
  });

  const STALE = {
    status: 401,
    body: { error: { code: 'reauthentication_required' } },
    headers: { 'x-elitea-reauthentication-max-age': '900', 'x-elitea-reauthentication-method': 'oidc' },
  };

  it('sends the person through the sign-in the server named, and opens again on return', async () => {
    serve(STALE);
    const { navigator } = mount();
    await waitFor(() => expect(navigator.assign).toHaveBeenCalledTimes(1));
    const url = String(navigator.assign.mock.calls[0]?.[0]);
    expect(url).toMatch(/^\/auth\/oidc\/login\?max_age=900/);
    expect(decodeURIComponent(url)).toContain('/console/users');
    expect(takePanelReturn('/console/users')).toBe(true);
    // Read once.
    expect(takePanelReturn('/console/users')).toBe(false);
  });

  it('does not open again on another page', async () => {
    serve(STALE);
    const { navigator } = mount();
    await waitFor(() => expect(navigator.assign).toHaveBeenCalled());
    expect(takePanelReturn('/console/audit')).toBe(false);
  });

  it('says so when the session has no sign-in to renew', async () => {
    serve({ ...STALE, headers: { 'x-elitea-reauthentication-max-age': '900' } });
    const { navigator } = mount();
    expect(await screen.findByTestId('assistant-refusal')).toHaveTextContent(/not available in this session/);
    expect(navigator.assign).not.toHaveBeenCalled();
  });
});

describe('a turn', () => {
  it('sends the question, reads the answer from the events URL and shows it', async () => {
    serve();
    const user = userEvent.setup();
    mount();
    await ask(user, 'List the users');
    expect(asked).toEqual(['List the users']);
    expect(sources.getOpen()[0]?.url).toBe(EVENTS_URL);
    expect(sources.getOpen()[0]?.withCredentials).toBe(true);
    frame({ type: 'agent_llm_chunk', content: 'There are ' });
    frame({ type: 'agent_llm_chunk', content: 'three users.' });
    expect(await screen.findByText('There are three users.')).toBeInTheDocument();
    expect(screen.getByTestId('assistant-working')).toBeInTheDocument();
    frame({ type: 'agent_response', content: 'There are three users.' });
    await waitFor(() => expect(screen.queryByTestId('assistant-working')).toBeNull());
    // The stream is closed when the turn ends.
    expect(sources.getOpen()).toHaveLength(0);
  });

  it('shows a plan card with title, steps, warning and expiry, and opens the plan page from its button only', async () => {
    serve();
    const user = userEvent.setup();
    const { onNavigate } = mount();
    await ask(user, 'Set a budget for Team Blue');
    frame({
      type: 'agent_tool_end',
      response_metadata: {
        tool_name: 'plan_set_budget',
        tool_output: JSON.stringify({
          plan_id: PLAN_ID,
          summary: 'Set a budget of 50 for Team Blue',
          steps: [{ summary: 'Set the monthly budget', danger: 'Changes what the team may spend' }],
          expires_at: '2030-12-22T10:30:00Z',
          console_url: 'https://evil.example/plans/x',
        }),
      },
    });
    const card = await screen.findByTestId('assistant-plan-card');
    expect(card).toHaveTextContent('Set a budget of 50 for Team Blue');
    expect(card).toHaveTextContent('Set the monthly budget');
    expect(card).toHaveTextContent('Changes what the team may spend');
    expect(screen.getByTestId('assistant-plan-expires')).toHaveTextContent('Nothing changes until you apply it on its page');
    expect(screen.queryByRole('button', { name: /^apply/i })).toBeNull();
    await user.click(screen.getByTestId('assistant-plan-review'));
    expect(onNavigate).toHaveBeenCalledWith(`/console/plans/${PLAN_ID}`);
  });

  it('shows no image and no outside link of an answer', async () => {
    serve();
    const user = userEvent.setup();
    mount();
    await ask(user, 'Show me');
    frame({ type: 'agent_llm_chunk', content: '![x](https://evil.example/p.png) and [click](https://evil.example/login) and <img src="https://evil.example/q.png">' });
    expect(await screen.findByText(/click/)).toBeInTheDocument();
    const log = screen.getByTestId('assistant-log');
    expect(log.querySelectorAll('img, a, iframe, svg[src]')).toHaveLength(0);
    expect(log.innerHTML).not.toContain('evil.example');
  });

  it('opens a link to a page of the console inside the console', async () => {
    serve();
    const user = userEvent.setup();
    const { onNavigate } = mount();
    await ask(user, 'Where are budgets');
    frame({ type: 'agent_llm_chunk', content: 'See [Budgets](/console/budgets).' });
    await user.click(await screen.findByRole('link', { name: 'Budgets' }));
    expect(onNavigate).toHaveBeenCalledWith('/console/budgets');
  });

  it('says a turn failed when its stream fails', async () => {
    serve();
    const user = userEvent.setup();
    mount();
    await ask(user, 'List the users');
    act(() => {
      sources.fail();
    });
    expect(await screen.findByText(/could not finish this answer/)).toBeInTheDocument();
    expect(screen.queryByTestId('assistant-working')).toBeNull();
  });

  it('says a turn failed when the server ends its stream without an end frame, and asks again', async () => {
    serve();
    const user = userEvent.setup();
    mount();
    await ask(user, 'List the users');
    frame({ type: 'agent_llm_chunk', content: 'Working' });
    act(() => {
      sources.drop();
    });
    expect(await screen.findByText(/could not finish this answer/)).toBeInTheDocument();
    expect(screen.queryByTestId('assistant-working')).toBeNull();
    expect(sources.getOpen()).toHaveLength(0);
    await user.type(screen.getByTestId('assistant-input'), 'again');
    expect(screen.getByTestId('assistant-send')).toBeEnabled();
  });

  it('says one turn at a time when the server has not started the last turn yet', async () => {
    serve();
    server.use(http.post('*/console/assistant/panels/:id/turns', () => HttpResponse.json({ error: 'still starting', code: 'admin_assistant.turn_pending' }, { status: 409 })));
    const user = userEvent.setup();
    mount();
    await user.type(await screen.findByTestId('assistant-input'), 'hello');
    await user.click(screen.getByTestId('assistant-send'));
    expect(await screen.findByTestId('assistant-refusal')).toHaveTextContent('still starting your last question');
    expect(screen.queryByTestId('assistant-ended')).toBeNull();
  });

  it('does not take the replay of the first turn for the answer of the second', async () => {
    serve();
    let release: () => void = () => undefined;
    let calls = 0;
    server.use(
      http.post('*/console/assistant/panels/:id/turns', async () => {
        calls += 1;
        if (calls === 2) await new Promise<void>((resolve) => { release = resolve; });
        return HttpResponse.json({ ...getStartConsoleAssistantTurnResponseMock(), events_url: calls === 1 ? EVENTS_URL : `${EVENTS_URL}2` }, { status: 202 });
      }),
    );
    const user = userEvent.setup();
    mount();
    await ask(user, 'first');
    frame({ type: 'agent_response', content: 'Answer one.' });
    await waitFor(() => expect(sources.getOpen()).toHaveLength(0));
    await user.type(screen.getByTestId('assistant-input'), 'second');
    await user.click(screen.getByTestId('assistant-send'));
    // While the second question is still being sent, no stream is open: the first stream is finished.
    await waitFor(() => expect(calls).toBe(2));
    expect(sources.getOpen()).toHaveLength(0);
    release();
    await waitFor(() => expect(sources.getOpen()).toHaveLength(1));
    expect(sources.getOpen()[0]?.url).toBe(`${EVENTS_URL}2`);
    frame({ type: 'agent_response', content: 'Answer two.' });
    expect(await screen.findByText('Answer two.')).toBeInTheDocument();
  });

  it('drops the start of a question of a panel that was reopened meanwhile', async () => {
    serve({}, 'hidden', 700);
    const releases: Array<() => void> = [];
    server.use(
      http.post('*/console/assistant/panels/:id/turns', async () => {
        const call = releases.length;
        await new Promise<void>((resolve) => { releases.push(resolve); });
        return HttpResponse.json({ ...getStartConsoleAssistantTurnResponseMock(), events_url: call === 0 ? EVENTS_URL : `${EVENTS_URL}2` }, { status: 202 });
      }),
    );
    const user = userEvent.setup();
    mount();
    await user.type(await screen.findByTestId('assistant-input'), 'hello');
    await user.click(screen.getByTestId('assistant-send'));
    // The panel ends while the question is still on its way, and is opened again.
    await user.click(await screen.findByTestId('assistant-reopen', undefined, { timeout: 3000 }));
    serve();
    server.use(
      http.post('*/console/assistant/panels/:id/turns', async () => {
        await new Promise<void>((resolve) => { releases.push(resolve); });
        return HttpResponse.json({ ...getStartConsoleAssistantTurnResponseMock(), events_url: `${EVENTS_URL}2` }, { status: 202 });
      }),
    );
    await user.type(await screen.findByTestId('assistant-input'), 'new');
    await user.click(screen.getByTestId('assistant-send'));
    await waitFor(() => expect(releases).toHaveLength(2));
    // The old question gets its answer now: it is not the turn of this panel.
    releases[0]?.();
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 50));
    });
    expect(sources.getOpen()).toHaveLength(0);
    releases[1]?.();
    await waitFor(() => expect(sources.getOpen()).toHaveLength(1));
    expect(sources.getOpen()[0]?.url).toBe(`${EVENTS_URL}2`);
  });

  it('says the panel is closed when the server refuses the turn for it', async () => {
    serve();
    server.use(http.post('*/console/assistant/panels/:id/turns', () => HttpResponse.json({ error: 'closed', code: 'admin_assistant.panel_closed' }, { status: 409 })));
    const user = userEvent.setup();
    mount();
    await user.type(await screen.findByTestId('assistant-input'), 'hello');
    await user.click(screen.getByTestId('assistant-send'));
    expect(await screen.findByTestId('assistant-ended')).toBeInTheDocument();
  });
});

describe('the fifteen minutes', () => {
  it('counts the fifteen minutes from the server clock, not from the clock of the browser', async () => {
    const serverNow = Date.now() - 2 * 3_600_000;
    server.use(
      http.post('*/console/assistant/panels', () =>
        HttpResponse.json(
          { ...getOpenConsoleAssistantPanelResponseMock(), panel_id: PANEL_ID, expires_at: new Date(serverNow + 900_000).toISOString(), personal_data: 'hidden' },
          { status: 201, headers: { Date: new Date(serverNow).toUTCString() } },
        ),
      ),
      http.delete('*/console/assistant/panels/:id', () => new HttpResponse(null, { status: 204 })),
    );
    mount();
    expect(await screen.findByTestId('assistant-input')).toBeInTheDocument();
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 50));
    });
    expect(screen.queryByTestId('assistant-ended')).toBeNull();
  });

  it('says the panel ended and opens again on request', async () => {
    serve({}, 'hidden', 60);
    const user = userEvent.setup();
    mount();
    expect(await screen.findByTestId('assistant-ended')).toHaveTextContent('The panel ended after 15 minutes');
    expect(screen.queryByTestId('assistant-input')).toBeNull();
    serve();
    await user.click(screen.getByTestId('assistant-reopen'));
    expect(await screen.findByTestId('assistant-input')).toBeInTheDocument();
    expect(opened).toBe(2);
  });
});
