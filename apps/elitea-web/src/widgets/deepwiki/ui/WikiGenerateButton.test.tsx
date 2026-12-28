/**
 * Generation (issue 3989), as the workspace composes it: the header's split
 * button and popover, the progress card, and the regenerate confirmation,
 * all driven by ONE `useGenerationRun`. The start/stop/resume rules carried
 * over from the old generation panel are asserted here too.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { ToolkitSettings } from '@/entities/wiki';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { createGenerationStorage } from '../lib/generationStorage';
import { useGenerationRun } from '../model/useGenerationRun';
import { GenerationConfirm, WikiGenerateButton } from './WikiGenerateButton';
import { WikiGenerationCard } from './WikiGenerationCard';

const BASE = 'http://elitea.test/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const SETTINGS = { repository: 'acme/svc', code_toolkit: '00000009-0000-4000-8001-000000000000', toolkit_configuration_llm_model: 'gpt-5' };

function Harness({ settings, hasWiki }: { readonly settings: ToolkitSettings; readonly hasWiki: boolean | undefined }) {
  const run = useGenerationRun({ projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', settings, hasWiki });
  return (
    <>
      <WikiGenerateButton run={run} compact={false} />
      <WikiGenerationCard run={run} />
      <GenerationConfirm run={run} />
    </>
  );
}

/** A query under the `deepwiki` root that counts its fetches: completion must invalidate the root. */
let probeFetches = 0;
function DeepWikiProbe(): null {
  useQuery({
    queryKey: ['deepwiki', 'probe'],
    queryFn: () => {
      probeFetches += 1;
      return probeFetches;
    },
  });
  return null;
}

function show(settings: ToolkitSettings = SETTINGS, ...wiki: [boolean | undefined] | []) {
  const hasWiki = wiki.length === 0 ? false : wiki[0];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <DeepWikiProbe />
        <Harness settings={settings} hasWiki={hasWiki} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

function serveSlots(canStart = true, active = 1) {
  server.use(
    http.get(`${BASE}/deepwiki/slots/:projectId`, () =>
      HttpResponse.json({ available: 5 - active, total: 5, active, can_start: canStart, mode: 'subprocess' }),
    ),
  );
}

function servePolls(polls: unknown[]) {
  const queue = [...polls];
  const polled: string[] = [];
  server.use(
    http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, ({ params }) => {
      polled.push(String(params['invocation']));
      return HttpResponse.json(queue.shift() ?? { status: 'InProgress' });
    }),
  );
  return polled;
}

function serveInvoke(onBody: (body: Record<string, unknown>) => void, id = 'inv-1') {
  server.use(
    http.post(`${BASE}/deepwiki/tools/:p/:tk/:tool/invoke`, async ({ request }) => {
      onBody((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({ invocation_id: id, status: 'Started' });
    }),
  );
}

/** A `page_progress` line as the engine sends it (issue 3985). */
const progress = (done: number, total: number, title: string) => ({
  data: { message: JSON.stringify({ event: 'page_progress', data: { pages_total: total, pages_done: done, pages_failed: 0, page_title: title } }) },
});

beforeEach(() => {
  window.localStorage.clear();
  probeFetches = 0;
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('the Generate split button', () => {
  it('says "Generate wiki" with no wiki, and puts planner, skip tests and slots in words in the popover', async () => {
    const user = userEvent.setup();
    serveSlots(true, 3);
    show();
    expect(await screen.findByTestId('wiki-generate')).toHaveTextContent('Generate wiki');
    // No card and no slots anywhere until asked.
    expect(screen.queryByTestId('wiki-generation-status')).toBeNull();
    expect(screen.queryByTestId('wiki-slots')).toBeNull();
    await user.click(screen.getByTestId('wiki-generate-options'));
    const popover = await screen.findByTestId('wiki-generate-popover');
    expect(within(popover).getByRole('button', { name: 'Agentic' })).toBeInTheDocument();
    expect(within(popover).getByRole('switch', { name: 'Skip tests' })).toBeChecked();
    await waitFor(() => {
      expect(within(popover).getByTestId('wiki-slots')).toHaveTextContent('2 of 5 generation slots free');
    });
    // Agentic planning has no test switch: it does not cluster.
    await user.click(within(popover).getByRole('button', { name: 'Agentic' }));
    expect(within(popover).queryByRole('switch')).toBeNull();
  });

  it('is disabled with the reason when no slot is free', async () => {
    const user = userEvent.setup();
    serveSlots(false, 5);
    show();
    await waitFor(() => {
      expect(screen.getByTestId('wiki-generate')).toBeDisabled();
    });
    await user.click(screen.getByTestId('wiki-generate-options'));
    expect(await screen.findByTestId('wiki-generate-blocked')).toHaveTextContent('All generation slots are busy');
    expect(screen.getByTestId('wiki-generate')).toHaveAccessibleDescription('All generation slots are busy');
    expect(screen.getByTestId('wiki-slots')).toHaveTextContent('0 of 5 generation slots free');
  });

  it('waits while the listing has not said whether a wiki exists', () => {
    serveSlots();
    show(SETTINGS, undefined);
    expect(screen.getByTestId('wiki-generate')).toBeDisabled();
  });

  it('says Regenerate over a wiki, and asks first', async () => {
    const user = userEvent.setup();
    serveSlots();
    let posted = false;
    serveInvoke(() => {
      posted = true;
    });
    servePolls([{ status: 'InProgress' }]);
    show(SETTINGS, true);
    const primary = await screen.findByTestId('wiki-generate');
    expect(primary).toHaveTextContent('Regenerate');
    await user.click(primary);
    expect(posted).toBe(false);
    await user.click(await screen.findByTestId('wiki-generate-confirm'));
    await waitFor(() => {
      expect(posted).toBe(true);
    });
  });
});

describe('a run', () => {
  it('starts with the code toolkit and planner, shows progress, and lands', async () => {
    const user = userEvent.setup();
    serveSlots();
    let body: Record<string, unknown> | null = null;
    serveInvoke((sent) => {
      body = sent;
    });
    const polled = servePolls([
      { status: 'InProgress', custom_events: [{ data: { message: 'Cloning' } }] },
      { status: 'InProgress', custom_events: [{ data: { message: 'Writing pages' } }] },
      { status: 'Completed', result: JSON.stringify([{ object_type: 'message', data: 'Wiki generated: 3 pages' }]) },
    ]);
    show();
    await user.click(await screen.findByTestId('wiki-generate'));
    await waitFor(() => {
      expect(body).not.toBeNull();
    });
    expect(probeFetches).toBe(1);
    expect(body).toMatchObject({
      configuration: { parameters: { code_toolkit: '00000009-0000-4000-8001-000000000000', repository: 'acme/svc' } },
      parameters: { query: 'GO', planner_type: 'cluster', exclude_tests: true },
    });
    expect(createGenerationStorage('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000').load()?.invocationId).toBe('inv-1');
    // While running: the primary is Stop, and the card has the step and the elapsed time.
    expect(await screen.findByTestId('wiki-generate-stop')).toBeInTheDocument();
    await waitFor(() => {
      expect(screen.getByTestId('wiki-generation-headline')).toHaveTextContent(/^Generating · .+ · \d+:\d\d$/);
    });
    await waitFor(
      () => {
        expect(screen.getByTestId('wiki-generation-status')).toHaveAttribute('data-status', 'completed');
      },
      { timeout: 10_000 },
    );
    expect(polled.length).toBeGreaterThanOrEqual(1);
    expect(screen.getByTestId('wiki-generation-headline')).toHaveTextContent('Wiki generated');
    await waitFor(() => {
      expect(probeFetches).toBe(2);
    });
    expect(createGenerationStorage('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000').load()).toBeNull();
    // The settled card stays until closed.
    await user.click(screen.getByTestId('wiki-generation-close'));
    expect(screen.queryByTestId('wiki-generation-status')).toBeNull();
  });

  it('reads the engine\'s page_progress through the poller: "x of y pages" and the pages written', async () => {
    const user = userEvent.setup();
    serveSlots();
    serveInvoke(() => undefined);
    servePolls([
      { status: 'InProgress', custom_events: [{ data: { message: 'Cloning' } }, progress(1, 3, 'Router')] },
      { status: 'InProgress', custom_events: [progress(2, 3, 'Storage')] },
    ]);
    show();
    await user.click(await screen.findByTestId('wiki-generate'));
    await waitFor(
      () => {
        expect(screen.getByTestId('wiki-generation-counts')).toHaveTextContent('2 of 3 pages');
      },
      { timeout: 10_000 },
    );
    expect(screen.getByTestId('wiki-generation-written')).toHaveTextContent('RouterStorage');
  });

  it('shows the step only when the engine sends no page counts', async () => {
    const user = userEvent.setup();
    serveSlots();
    serveInvoke(() => undefined);
    servePolls([{ status: 'InProgress', custom_events: [{ data: { message: 'Planning the pages' } }] }]);
    show();
    await user.click(await screen.findByTestId('wiki-generate'));
    await waitFor(() => {
      expect(screen.getByTestId('wiki-generation-headline')).toHaveTextContent('Planning the pages');
    });
    expect(screen.queryByTestId('wiki-generation-counts')).toBeNull();
    // The full step log is kept, behind Show steps.
    await user.click(screen.getByTestId('wiki-generation-steps-toggle'));
    expect(screen.getByTestId('wiki-generation-log')).toHaveTextContent('Planning the pages');
  });

  it('a failed run shows its error and Retry', async () => {
    const user = userEvent.setup();
    serveSlots();
    let starts = 0;
    serveInvoke(() => {
      starts += 1;
    });
    servePolls([{ status: 'Error', error: 'The repository could not be cloned.' }]);
    show();
    await user.click(await screen.findByTestId('wiki-generate'));
    await waitFor(() => {
      expect(screen.getByTestId('wiki-generation-status')).toHaveAttribute('data-status', 'error');
    });
    expect(screen.getByTestId('wiki-generation-headline')).toHaveTextContent('Generation failed');
    expect(screen.getByTestId('wiki-generation-error')).not.toBeEmptyDOMElement();
    await user.click(screen.getByTestId('wiki-generation-retry'));
    await waitFor(() => {
      expect(starts).toBe(2);
    });
  });

  it('RESUMES a remembered run on mount, with Stop in the header and in the card', async () => {
    serveSlots();
    createGenerationStorage('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000').save({ invocationId: 'inv-stored', startedAt: Date.now() });
    const polled = servePolls([{ status: 'InProgress', custom_events: [{ data: { message: 'still going' } }] }]);
    show(SETTINGS, true);
    await waitFor(() => {
      expect(polled).toContain('inv-stored');
    });
    expect(screen.getByTestId('wiki-generate-stop')).toBeVisible();
    expect(screen.getByTestId('wiki-generation-stop')).toBeVisible();
  });

  it('stops a run with the facade DELETE', async () => {
    const user = userEvent.setup();
    serveSlots();
    createGenerationStorage('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000').save({ invocationId: 'inv-stored', startedAt: Date.now() });
    servePolls([{ status: 'InProgress' }]);
    let cancelled: string | null = null;
    server.use(
      http.delete(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, ({ params }) => {
        cancelled = String(params['invocation']);
        return new HttpResponse(null, { status: 204 });
      }),
    );
    show(SETTINGS, true);
    await user.click(await screen.findByTestId('wiki-generation-stop'));
    await waitFor(() => {
      expect(cancelled).toBe('inv-stored');
    });
  });
});

describe('the source check', () => {
  it('refuses settings that name no source, naming both kinds, and sends nothing', async () => {
    const user = userEvent.setup();
    serveSlots();
    let posted = false;
    serveInvoke(() => {
      posted = true;
    });
    show({ repository: 'acme/svc' });
    await user.click(await screen.findByTestId('wiki-generate'));
    const error = await screen.findByTestId('wiki-generate-error');
    expect(error).toHaveTextContent(/repository toolkit/);
    expect(error).toHaveTextContent(/artifact folder/);
    expect(posted).toBe(false);
  });

  it('sends ONE source: a folder drops the code_toolkit the settings still carry', async () => {
    const user = userEvent.setup();
    serveSlots();
    let parameters: unknown = null;
    serveInvoke((sent) => {
      parameters = (sent as { configuration: { parameters: unknown } }).configuration.parameters;
    }, 'inv-folder');
    servePolls([{ status: 'InProgress' }]);
    show({ artifact_configuration: { bucket: 'docs' }, code_toolkit: '00000009-0000-4000-8001-000000000000', toolkit_configuration_code_toolkit: '00000009-0000-4000-8001-000000000000' });
    await user.click(await screen.findByTestId('wiki-generate'));
    await waitFor(() => {
      expect(parameters).toEqual({ artifact_configuration: { bucket: 'docs' } });
    });
    expect(screen.queryByTestId('wiki-generate-error')).toBeNull();
  });

  it('still refuses a folder this deployment will not accept', async () => {
    const user = userEvent.setup();
    serveSlots();
    let posted = false;
    serveInvoke(() => {
      posted = true;
    });
    show({ artifact_configuration: { bucket: 'My_Docs' } });
    await user.click(await screen.findByTestId('wiki-generate'));
    expect(await screen.findByTestId('wiki-generate-error')).toHaveTextContent(/artifact folder/);
    expect(posted).toBe(false);
  });
});
