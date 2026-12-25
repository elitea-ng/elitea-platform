import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { buildToolActions } from '@/entities/message/lib/toolActions';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import type { ChatMessage } from '../../lib/convertMessagesToChatHistory.types';
import { resolveSemanticStepPresentation } from '../../lib/stepCategory';
import type { SubAgentGroupable } from '../../lib/subAgentGrouping';
import { TraceStepDetailContext } from '../../model/traceStepDetail';
import { TranscriptViewerProvider, useTranscriptViewer } from '../../model/transcriptViewerContext';
import { ApplicationAnswer } from './ApplicationAnswer';
import { ApplicationAnswerThinking } from './ApplicationAnswerThinking';
import { ChatMessageList } from './ChatMessageList';
import { TranscriptStepRow } from './TranscriptViewerRows';
import { TranscriptWorkbenchShell } from './TranscriptWorkbenchShell';
import { buildTranscriptRuns } from '../../lib/transcriptRuns';
import { useChatSteeringStore } from '../../model/chatSteering.store';

installCodeMirrorTestPolyfills();

const asActions = (items: object[]) => items as unknown as SubAgentGroupable[];

describe('v3 Calm Transcripts & Subagents UX', () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it('ticks Worked for duration live while streaming and settles once complete', () => {
    vi.useFakeTimers();
    const start = new Date('2026-12-04T10:00:00Z');
    vi.setSystemTime(start);

    const streamingActions = asActions([
      {
        id: 't1',
        type: 'tool',
        name: 'read_project_context',
        status: 'processing',
        created_at: '2026-12-04T10:00:00Z',
        timestamp: '2026-12-04T10:00:00Z',
        toolInputs: { entry_path: 'architecture/overview.md' },
      },
    ]);

    const { rerender } = renderWithTheme(
      <ApplicationAnswerThinking isStreaming actions={streamingActions} />,
    );
    expect(screen.getByRole('button', { name: /Worked for <1s/ })).toBeInTheDocument();

    act(() => {
      vi.advanceTimersByTime(3100);
    });
    expect(screen.getByRole('button', { name: /Worked for 3s/ })).toBeInTheDocument();

    const settledActions = asActions([
      {
        id: 't1',
        type: 'tool',
        name: 'read_project_context',
        status: 'complete',
        created_at: '2026-12-04T10:00:00Z',
        timestamp: '2026-12-04T10:00:02Z',
        toolInputs: { entry_path: 'architecture/overview.md' },
        toolOutputs: 'Loaded context',
      },
    ]);
    rerender(<ApplicationAnswerThinking isStreaming={false} actions={settledActions} />);
    expect(screen.getByRole('button', { name: /Worked for 2s/ })).toBeInTheDocument();
  });

  it('hydrates reloaded coordinator Thought for Ns lazily, escapes untrusted HTML/script, and omits Inspect JSON', async () => {
    const user = userEvent.setup();
    const loader = vi.fn().mockResolvedValue({
      toolInputs: undefined,
      output: '<script>alert(1)</script><img src=x onerror="alert(2)" style="color:red">Safe reasoning',
      thinking: '<script>alert(1)</script><img src=x onerror="alert(2)" style="color:red">Safe reasoning',
    });

    const actions = asActions([
      {
        id: 'thought-reloaded',
        type: 'thinking_step',
        name: 'thinking_step',
        status: 'complete',
        content: '',
        created_at: '2026-12-04T10:00:00Z',
        timestamp: '2026-12-04T10:00:02Z',
        traceStepId: '00000901-0000-4000-8001-000000000000',
        traceMessageGroupId: '00000044-0000-4000-8001-000000000000',
      },
    ]);

    renderWithTheme(
      <TraceStepDetailContext value={loader}>
        <ApplicationAnswerThinking isStreaming={false} actions={actions} />
      </TraceStepDetailContext>,
    );

    expect(loader).not.toHaveBeenCalled();
    await user.click(screen.getByRole('button', { name: /Worked for/ }));
    expect(loader).not.toHaveBeenCalled();
    expect(screen.queryByText(/Inspect JSON/i)).toBeNull();

    const burstBtn = screen.getByRole('button', { name: /Thought for 2s/ });
    await user.click(burstBtn);

    await waitFor(() => expect(loader).toHaveBeenCalledWith('00000901-0000-4000-8001-000000000000', '00000044-0000-4000-8001-000000000000'));
    const body = screen.getByTestId('chat-thought-burst-body');
    expect(body).toHaveTextContent('<script>alert(1)</script>');
    expect(body).toHaveTextContent('Safe reasoning');
    expect(body.querySelector('script')).toBeNull();
    expect(body.querySelector('img')).toBeNull();
    expect(body.querySelector('[onerror]')).toBeNull();
    expect(body.querySelector('[style]')).toBeNull();
    expect(screen.queryByText('Thinking step')).toBeNull();
  });

  it('classifies Project Context, Skill, MCP, Toolkit, Parallel, and Map -> Reduce steps cleanly without raw skill tool names', async () => {
    const user = userEvent.setup();
    const at = '2026-12-04T10:00:00Z';
    const actions = asActions([
      { id: 'c1', type: 'tool', name: 'read_project_context', status: 'complete', created_at: at, timestamp: at, toolInputs: { entry_path: 'architecture/overview.md' }, toolOutputs: 'ctx' },
      { id: 's1', type: 'tool', name: 'load_skill', status: 'complete', created_at: at, timestamp: at, toolInputs: { skill: 'pci-webhook-audit' }, toolOutputs: 'skill' },
      { id: 's2', type: 'tool', name: 'read_skill_file', status: 'complete', created_at: at, timestamp: at, toolInputs: JSON.stringify({ path: 'references/guide.md' }), toolOutputs: 'guide' },
      { id: 's3', type: 'tool', name: 'run_skill_script', status: 'complete', created_at: at, timestamp: at, toolInputs: { script_path: 'scripts/generate_artifacts.py' }, toolOutputs: 'artifacts' },
      { id: 'm1', type: 'tool', name: 'fetch_doc', status: 'complete', created_at: at, timestamp: at, toolMeta: { toolkit_type: 'mcp' }, toolOutputs: 'mcp-out' },
      { id: 'k1', type: 'tool', name: 'jira_search', status: 'complete', created_at: at, timestamp: at, toolOutputs: 'tk-out' },
      { id: 'p1', type: 'tool', name: 'Alpha', original_name: 'Alpha', status: 'complete', parent_agent_call_id: 'call-p1', created_at: at, timestamp: at, toolMeta: { toolkit_type: 'application' } },
      { id: 'p2', type: 'tool', name: 'Beta', original_name: 'Beta', status: 'complete', parent_agent_call_id: 'call-p2', created_at: at, timestamp: at, toolMeta: { toolkit_type: 'pipeline' } },
      { id: 'sep', type: 'llm', name: 'Synthesize', status: 'complete', content: 'Ready', created_at: at, timestamp: at },
      {
        id: 'map1',
        type: 'tool',
        name: 'Mapper',
        original_name: 'Mapper',
        status: 'complete',
        parent_agent_call_id: 'call-map1',
        sibling_ordinal: 1,
        created_at: at,
        timestamp: at,
        toolMeta: { toolkit_type: 'application', fanout_v1: { kind: 'map', node: 'fanout', ordinal: 1, total: 2 } },
      },
      {
        id: 'map2',
        type: 'tool',
        name: 'Mapper',
        original_name: 'Mapper',
        status: 'complete',
        parent_agent_call_id: 'call-map2',
        sibling_ordinal: 2,
        created_at: at,
        timestamp: at,
        toolMeta: { toolkit_type: 'application', fanout_v1: { kind: 'map', node: 'fanout', ordinal: 2, total: 2 } },
      },
    ]);

    renderWithTheme(<ApplicationAnswerThinking actions={actions} />);
    await user.click(screen.getByRole('button', { name: /Worked for/ }));

    expect(screen.getByText('Loaded project context:')).toBeVisible();
    expect(screen.getByText('architecture/overview.md')).toBeVisible();
    expect(screen.getByText('Loaded skill:')).toBeVisible();
    expect(screen.getByText('pci-webhook-audit')).toBeVisible();
    expect(screen.getByText('Loaded skill file:')).toBeVisible();
    expect(screen.getByText('references/guide.md')).toBeVisible();
    expect(screen.getByText('Executed skill code file:')).toBeVisible();
    expect(screen.getByText('scripts/generate_artifacts.py')).toBeVisible();
    expect(screen.queryByText('load_skill')).toBeNull();
    expect(screen.queryByText('read_skill_file')).toBeNull();
    expect(screen.queryByText('run_skill_script')).toBeNull();
    expect(screen.getByText('MCP call:')).toBeVisible();
    expect(screen.getByText('Toolkit call:')).toBeVisible();
    expect(screen.getByTestId('chat-fanout-parallel-group')).toHaveTextContent('Parallel · 2 concurrent runs');
    expect(screen.getByTestId('chat-fanout-map-group')).toHaveTextContent('Map → Reduce');
    expect(screen.getByTestId('chat-fanout-map-group')).toHaveTextContent('2 / 2 items');
    expect(screen.getAllByText('Called saved').length).toBeGreaterThanOrEqual(1);
    expect(screen.getAllByText('Saved Agent').length).toBeGreaterThanOrEqual(1);
    expect(screen.getAllByText('Saved Pipeline').length).toBeGreaterThanOrEqual(1);
  });

  it('opens Execution Tree + Transcript Viewer from nested runs, escapes XSS, and gates Phase-2 Steer', async () => {
    const user = userEvent.setup();
    const at = '2026-12-04T10:00:00Z';
    const message: ChatMessage = {
      id: 'msg-1',
      role: 'assistant',
      name: 'Coordinator',
      content: 'Final summary',
      createdAt: at,
      isLoading: true,
      toolActions: asActions([
        {
          id: 'wrap-1',
          type: 'tool',
          name: 'ResearchPipeline',
          original_name: 'ResearchPipeline',
          status: 'processing',
          created_at: at,
          timestamp: at,
          toolInputs: { query: '<script>alert(9)</script>Audit dependencies' },
          toolMeta: { toolkit_type: 'pipeline' },
          parent_agent_call_id: 'call-t1',
        },
        {
          id: 'inner-1',
          type: 'tool',
          name: 'grep_repo',
          status: 'complete',
          created_at: at,
          timestamp: at,
          parent_agent_name: 'ResearchPipeline',
          parent_agent_call_id: 'call-t1',
          parent_agent_path: [{ name: 'ResearchPipeline', call_id: 'call-t1' }],
          toolOutputs: '2 hits',
        },
        {
          id: 'inner-2',
          type: 'tool',
          name: 'LeafReviewer',
          status: 'processing',
          created_at: at,
          timestamp: at,
          parent_agent_name: 'LeafReviewer',
          parent_agent_call_id: 'call-t2',
          parent_agent_path: [
            { name: 'ResearchPipeline', call_id: 'call-t1' },
            { name: 'LeafReviewer', call_id: 'call-t2' },
          ],
          toolMeta: { toolkit_type: 'application', model_name: 'claude-sonnet' },
          toolOutputs: '<img src=x onerror=alert(3)>Needs review',
        },
      ]) as unknown as ChatMessage['toolActions'],
      hitlInterrupt: {
        id: 'int-1',
        parent_agent_path: [
          { name: 'ResearchPipeline', call_id: 'call-t1' },
          { name: 'LeafReviewer', call_id: 'call-t2' },
        ],
      } as unknown as ChatMessage['hitlInterrupt'],
    };

    // Phase 1 default: onSteerRun is undefined -> dead Steer control must NOT appear.
    renderWithTheme(
      <ChatMessageList
        chatHistory={[message]}
        isStreaming
        projectId={'00000002-0000-4000-8001-000000000000'}
      />,
    );

    const statusBar = screen.getByTestId('chat-runs-status-bar');
    expect(within(statusBar).getByTestId('chat-runs-toggle-btn')).toHaveTextContent('Runs (2)');
    expect(within(statusBar).getByTestId('chat-runs-status-pill')).toHaveTextContent('1 running · 1 need you');

    await user.click(within(statusBar).getByTestId('chat-runs-toggle-btn'));
    const viewer = screen.getByTestId('chat-transcript-viewer');
    expect(viewer).toBeVisible();
    const rail = screen.getByTestId('chat-execution-tree-rail');
    expect(rail).toBeVisible();
    expect(within(rail).getAllByTestId('chat-execution-tree-item')).toHaveLength(2);
    expect(within(rail).getByText(/T1 ·/)).toBeVisible();
    expect(within(rail).getByText(/T2 ·/)).toBeVisible();
    expect(within(viewer).getByTestId('chat-transcript-breadcrumb')).toHaveTextContent(/Root.*›.*T1 ResearchPipeline.*›.*T2 LeafReviewer/);
    expect(within(viewer).getByTestId('chat-transcript-meta')).toHaveTextContent('claude-sonnet');
    expect(within(viewer).getByTestId('chat-transcript-meta')).toHaveTextContent('1 step');
    expect(within(viewer).getByTestId('chat-transcript-steps-card')).toBeVisible();
    expect(within(viewer).getByTestId('chat-pipeline-control-strip')).toHaveTextContent('Pipeline execution · steering disabled');
    expect(within(viewer).queryByTestId('chat-transcript-steer-footer')).toBeNull();
    expect(within(viewer).queryByRole('button', { name: 'Steer' })).toBeNull();
    expect(screen.queryByTestId('chat-transcript-steer-form')).toBeNull();

    // Check Task brief collapsed by default and plain-text escaped
    const items = screen.getAllByTestId('chat-execution-tree-item');
    await user.click(items[0]!);
    const briefToggle = screen.getByTestId('chat-transcript-task-brief-toggle');
    expect(briefToggle.getAttribute('aria-expanded')).toBe('false');
    await user.click(briefToggle);
    const briefBody = screen.getByTestId('chat-transcript-task-brief-body');
    expect(briefBody).toHaveTextContent('<script>alert(9)</script>Audit dependencies');
    expect(briefBody.querySelector('script')).toBeNull();

    // Expand inline hairline step row -> click View details -> ToolModal, then toggle Full/Split view & close
    const firstStepToggle = within(viewer).getAllByTestId('chat-transcript-step-toggle')[0]!;
    await user.click(firstStepToggle);
    expect(firstStepToggle).toHaveAttribute('aria-expanded', 'true');
    await user.click(within(viewer).getAllByTestId('chat-transcript-view-details')[0]!);
    expect(await screen.findByRole('dialog')).toBeVisible();
    await user.keyboard('{Escape}');

    await user.click(screen.getByTestId('chat-transcript-toggle-full'));
    expect(screen.getByTestId('chat-transcript-toggle-full')).toHaveTextContent('Split view');
    await user.click(screen.getByTestId('chat-transcript-close'));
    expect(screen.queryByTestId('chat-transcript-viewer')).toBeNull();

    // Opening timeline `Worked for` -> clicking `↗` pill on subagent opens transcript viewer directly
    await user.click(screen.getByRole('button', { name: /Worked for/ }));
    const openPill = screen.getAllByTestId('chat-subagent-open-transcript-pill')[0]!;
    await user.click(openPill);
    expect(screen.getByTestId('chat-transcript-viewer')).toBeVisible();
  });

  it('enables Phase-2 Steer form ONLY when onSteerRun callback is provided on a running run', async () => {
    const steerSpy = vi.fn().mockResolvedValue(undefined);
    const at = '2026-12-04T10:00:00Z';
    const message: ChatMessage = {
      id: 'msg-steer',
      role: 'assistant',
      name: 'Coordinator',
      content: '',
      createdAt: at,
      isLoading: true,
      toolActions: asActions([
        {
          id: 'w1',
          type: 'tool',
          name: 'Worker',
          status: 'processing',
          created_at: at,
          timestamp: at,
          parent_agent_call_id: 'call-w1',
          parent_agent_path: [{ name: 'Worker', call_id: 'call-w1' }],
        },
      ]) as unknown as ChatMessage['toolActions'],
    };

    const runs = buildTranscriptRuns([message]);
    renderWithTheme(
      <TranscriptWorkbenchShell runs={runs} onSteerRun={steerSpy}>
        <div>timeline</div>
      </TranscriptWorkbenchShell>,
    );

    fireEvent.click(screen.getByTestId('chat-runs-toggle-btn'));
    const form = screen.getByTestId('chat-transcript-steer-form');
    const input = within(form).getByRole('textbox');
    fireEvent.change(input, { target: { value: 'Focus on tests' } });
    fireEvent.submit(form);

    await waitFor(() => expect(steerSpy).toHaveBeenCalledWith(runs[0]!.id, 'Focus on tests'));
  });

  it('opens Transcript Viewer from CloudSubAgents using subagent:<agentId> run identity', async () => {
    const user = userEvent.setup();
    const at = '2026-12-04T10:00:00Z';
    const cloudMsg: ChatMessage = {
      id: 'msg-cloud',
      role: 'assistant',
      name: 'Coordinator',
      content: 'Done.',
      createdAt: at,
      subAgents: [
        {
          agentId: 'cloud-1',
          parentCallId: 'call-cloud-1',
          ordinal: 1,
          displayName: 'Hawk',
          status: 'completed',
          items: [{ type: 'tool', callId: 'c1', tool: 'grep', ok: true, summary: '4 matches' }],
          result: 'Cloud summary',
        },
      ],
    };

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderWithTheme(
      <QueryClientProvider client={queryClient}>
        <ChatMessageList chatHistory={[cloudMsg]} projectId={'00000002-0000-4000-8001-000000000000'} />
      </QueryClientProvider>,
    );
    await user.click(screen.getByRole('button', { name: 'Hawk' }));
    const openBtn = screen.getByTestId('cloud-subagent-open-transcript');
    await user.click(openBtn);
    const viewer = screen.getByTestId('chat-transcript-viewer');
    expect(viewer).toBeVisible();
    expect(within(viewer).getByTestId('chat-transcript-breadcrumb')).toHaveTextContent('Hawk');
  });

  it('suppresses orchestrator plumbing steps while keeping Worked for duration and spawned chips', async () => {
    const user = userEvent.setup();
    const at = '2026-12-04T10:00:00Z';
    const actions = asActions([
      { id: 'plumb-1', type: 'tool', name: 'search_capabilities', status: 'complete', created_at: at, timestamp: at, toolOutputs: '{}' },
      { id: 'plumb-2', type: 'tool', name: 'describe_capability', status: 'complete', created_at: at, timestamp: at, toolOutputs: '{}' },
      { id: 'plumb-3', type: 'tool', name: 'spawn_agent', status: 'complete', created_at: at, timestamp: at, toolOutputs: '{}' },
      { id: 'plumb-4', type: 'tool', name: 'wait_agent', status: 'complete', created_at: at, timestamp: at, toolOutputs: '{}' },
      { id: 'plumb-5', type: 'tool', name: 'launch_capability', status: 'complete', created_at: at, timestamp: at, toolOutputs: '{}' },
      { id: 'f1', type: 'tool', name: 'grep_f', status: 'complete', parent_agent_name: 'Falcon', parent_agent_call_id: 'call-f1', parent_agent_path: [{ name: 'Falcon', call_id: 'call-f1' }], created_at: at, timestamp: '2026-12-04T10:00:04Z' },
      { id: 'o1', type: 'tool', name: 'grep_o', status: 'complete', parent_agent_name: 'Osprey', parent_agent_call_id: 'call-o1', parent_agent_path: [{ name: 'Osprey', call_id: 'call-o1' }], created_at: at, timestamp: '2026-12-04T10:00:05Z' },
    ]);
    const message: ChatMessage = {
      id: 'msg-plumb',
      role: 'assistant',
      name: 'Coordinator',
      content: 'Done.',
      createdAt: at,
      toolActions: actions as unknown as ChatMessage['toolActions'],
    };

    renderWithTheme(
      <TranscriptWorkbenchShell runs={buildTranscriptRuns([message])}>
        <ApplicationAnswerThinking isStreaming={false} actions={actions} />
      </TranscriptWorkbenchShell>,
    );
    await user.click(screen.getByRole('button', { name: /Worked for 5s/ }));

    expect(screen.queryByText('search_capabilities')).toBeNull();
    expect(screen.queryByText('describe_capability')).toBeNull();
    expect(screen.queryByText('spawn_agent')).toBeNull();
    expect(screen.queryByText('wait_agent')).toBeNull();
    expect(screen.queryByText('launch_capability')).toBeNull();
    expect(screen.getByTestId('chat-fanout-parallel-group')).toHaveTextContent('Parallel · 2 concurrent runs');
    expect(screen.getAllByText('Spawned').length).toBe(2);
    expect(screen.getAllByText('Subagent').length).toBe(2);
    expect(screen.getAllByTestId('chat-subagent-open-transcript-pill').length).toBe(2);
  });

  it('wires ChatMessageList live steering directly through queueSteering when steering prop is enabled', async () => {
    const { http, HttpResponse } = await import('msw');
    const { server } = await import('@/test/setup');
    const { configureGeneratedClient } = await import('@/shared/api/generated/mutator');
    configureGeneratedClient({ baseUrl: '/api/v2' });

    const posted: Array<{ content: string; target_call_id?: string }> = [];
    server.use(
      http.post('*/elitea_core/task/prompt_lib/00000002-0000-4000-8001-000000000000/00000000-0000-4000-8000-000000000123/steering', async ({ request }) => {
        const body = (await request.json()) as { content: string; target_call_id?: string };
        posted.push(body);
        return HttpResponse.json(
          {
            id: 'steer-1',
            response_message_id: '00000000-0000-4000-8000-000000000123',
            target_call_id: body.target_call_id ?? null,
            state: 'pending',
            content: body.content,
            revision: 1,
          },
          { status: 202 },
        );
      }),
      http.get('*/elitea_core/task/prompt_lib/00000002-0000-4000-8001-000000000000/00000000-0000-4000-8000-000000000123/steering', () =>
        HttpResponse.json({ items: [] }),
      ),
    );

    const at = '2026-12-04T10:00:00Z';
    const message: ChatMessage = {
      id: '00000000-0000-4000-8000-000000000123',
      role: 'assistant',
      name: 'Coordinator',
      content: '',
      createdAt: at,
      isLoading: true,
      toolActions: asActions([
        {
          id: 'w-steer',
          type: 'tool',
          name: 'WorkerA',
          status: 'processing',
          created_at: at,
          timestamp: at,
          parent_agent_call_id: 'call-wa',
          parent_agent_path: [{ name: 'WorkerA', call_id: 'call-wa' }],
        },
      ]) as unknown as ChatMessage['toolActions'],
    };

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderWithTheme(
      <QueryClientProvider client={queryClient}>
        <ChatMessageList chatHistory={[message]} isStreaming projectId={'00000002-0000-4000-8001-000000000000'} steering />
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByTestId('chat-runs-toggle-btn'));
    const form = screen.getByTestId('chat-transcript-steer-form');
    const input = within(form).getByRole('textbox');
    fireEvent.change(input, { target: { value: 'Prioritize auth checks' } });
    fireEvent.submit(form);

    await waitFor(() => expect(posted).toEqual([{ content: 'Prioritize auth checks', target_call_id: 'call-wa' }]));
    await waitFor(() =>
      expect(useChatSteeringStore.getState().items['00000000-0000-4000-8000-000000000123']?.[0]?.id).toBe('steer-1'),
    );
    await waitFor(() => expect(screen.getByTestId('chat-transcript-steer-item')).toHaveTextContent('Prioritize auth checks'));
    expect(screen.queryByTestId('chat-steering-messages')).toBeNull();
  });

  it('surfaces steer rejection errors in role=alert and preserves draft text', async () => {
    const { http, HttpResponse } = await import('msw');
    const { server } = await import('@/test/setup');
    const { configureGeneratedClient } = await import('@/shared/api/generated/mutator');
    configureGeneratedClient({ baseUrl: '/api/v2' });

    const posted: Array<{ content: string }> = [];
    server.use(
      http.post('*/elitea_core/task/prompt_lib/00000002-0000-4000-8001-000000000000/00000000-0000-4000-8000-000000000456/steering', async ({ request }) => {
        posted.push((await request.json()) as { content: string });
        return HttpResponse.json({ error: 'turn_not_running' }, { status: 409 });
      }),
      http.get('*/elitea_core/task/prompt_lib/00000002-0000-4000-8001-000000000000/00000000-0000-4000-8000-000000000456/steering', () =>
        HttpResponse.json([]),
      ),
    );

    const at = '2026-12-04T10:00:00Z';
    const message: ChatMessage = {
      id: '00000000-0000-4000-8000-000000000456',
      role: 'assistant',
      name: 'Coordinator',
      content: '',
      createdAt: at,
      isLoading: true,
      toolActions: asActions([
        {
          id: 'w-steer-err',
          type: 'tool',
          name: 'Worker[Injected]\nName',
          status: 'processing',
          created_at: at,
          timestamp: at,
          parent_agent_call_id: 'call-we',
          parent_agent_path: [{ name: 'Worker[Injected]\nName', call_id: 'call-we' }],
        },
      ]) as unknown as ChatMessage['toolActions'],
    };

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderWithTheme(
      <QueryClientProvider client={queryClient}>
        <ChatMessageList chatHistory={[message]} isStreaming projectId={'00000002-0000-4000-8001-000000000000'} steering />
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByTestId('chat-runs-toggle-btn'));
    const form = screen.getByTestId('chat-transcript-steer-form');
    const input = within(form).getByRole('textbox') as HTMLInputElement;
    fireEvent.change(input, { target: { value: 'Abort check' } });
    fireEvent.submit(form);

    await waitFor(() => expect(posted).toEqual([{ content: 'Abort check', target_call_id: 'call-we' }]));
    const alert = await screen.findByTestId('chat-transcript-steer-error');
    expect(alert).toHaveAttribute('role', 'alert');
    expect(alert).toHaveTextContent('The active turn has already ended.');
    expect(input.value).toBe('Abort check');
  });

  it('excludes hidden plumbing steps from stepsCount, gates cloud steerable on streaming, and marks failed pill dot', () => {
    const at = '2026-12-04T10:00:00Z';
    const msg: ChatMessage = {
      id: 'msg-counts',
      role: 'assistant',
      name: 'Coordinator',
      content: 'Failed.',
      createdAt: at,
      isLoading: false,
      isStreaming: false,
      toolActions: asActions([
        {
          id: 's1',
          type: 'tool',
          name: 'search_capabilities',
          status: 'complete',
          created_at: at,
          timestamp: at,
          parent_agent_name: 'BadWorker',
          parent_agent_call_id: 'call-bw',
          parent_agent_path: [{ name: 'BadWorker', call_id: 'call-bw' }],
        },
        {
          id: 's2',
          type: 'tool',
          name: 'read_repo',
          status: 'error',
          isError: true,
          created_at: at,
          timestamp: at,
          parent_agent_name: 'BadWorker',
          parent_agent_call_id: 'call-bw',
          parent_agent_path: [{ name: 'BadWorker', call_id: 'call-bw' }],
        },
      ]) as unknown as ChatMessage['toolActions'],
      subAgents: [
        {
          agentId: 'cloud-stale',
          parentCallId: 'call-cs',
          ordinal: 1,
          displayName: 'StaleCloud',
          status: 'running',
          items: [],
        },
      ],
    };

    const runs = buildTranscriptRuns([msg]);
    expect(runs[0]?.stepsCount).toBe(1);
    expect(runs[0]?.steps.map((s) => s.name)).toEqual(['read_repo']);
    expect(runs[1]?.steerable).toBe(false);

    renderWithTheme(
      <TranscriptWorkbenchShell runs={[runs[0]!]}>
        <div>timeline</div>
      </TranscriptWorkbenchShell>,
    );
    const toggleBtn = screen.getByTestId('chat-runs-toggle-btn');
    expect(toggleBtn.querySelector('[data-status="failed"]')).not.toBeNull();
  });

  it('keeps View details on reloaded persisted steps with traceStepId and preserves plain-text CloudSubAgents argsSummary', async () => {
    const user = userEvent.setup();
    const at = '2026-12-04T10:00:00Z';
    const reloadedMsg: ChatMessage = {
      id: 'msg-reloaded-trace',
      role: 'assistant',
      name: 'Coordinator',
      content: 'All done.',
      createdAt: at,
      toolActions: asActions([
        {
          id: 'persisted-1',
          type: 'tool',
          name: 'read_skill_file',
          status: 'complete',
          created_at: at,
          timestamp: at,
          traceStepId: '00000777-0000-4000-8001-000000000000',
          traceMessageGroupId: '00000055-0000-4000-8001-000000000000',
          parent_agent_name: 'ArtifactAgent',
          parent_agent_call_id: 'call-aa',
          parent_agent_path: [{ name: 'ArtifactAgent', call_id: 'call-aa' }],
        },
      ]) as unknown as ChatMessage['toolActions'],
      subAgents: [
        {
          agentId: 'cloud-plain',
          parentCallId: 'call-cp',
          ordinal: 1,
          displayName: 'SkillWorker',
          status: 'completed',
          items: [
            { type: 'tool', callId: 'c1', tool: 'load_skill', argsSummary: 'pci-webhook-audit', ok: true, summary: 'Ready' },
          ],
          result: 'Completed audit.',
        },
      ],
    };

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderWithTheme(
      <QueryClientProvider client={queryClient}>
        <ChatMessageList chatHistory={[reloadedMsg]} projectId={'00000002-0000-4000-8001-000000000000'} />
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole('button', { name: 'SkillWorker' }));
    expect(screen.getByText(/Loaded skill: pci-webhook-audit → Ready/)).toBeVisible();

    await user.click(screen.getByTestId('chat-runs-toggle-btn'));
    const viewer = screen.getByTestId('chat-transcript-viewer');
    const stepToggle = within(viewer).getAllByTestId('chat-transcript-step-toggle')[0]!;
    await user.click(stepToggle);
    expect(within(viewer).getByTestId('chat-transcript-view-details')).toBeVisible();
  });

  it('restores exact semantic names, saved-entity launch_capability labels, and error ToolModal details after reload', async () => {
    const user = userEvent.setup();
    const { http, HttpResponse } = await import('msw');
    const { server } = await import('@/test/setup');
    const { configureGeneratedClient } = await import('@/shared/api/generated/mutator');
    configureGeneratedClient({ baseUrl: '/api/v2' });

    const requestedGroupIds: string[] = [];
    server.use(
      http.get('*/elitea_core/message_trace/prompt_lib/00000001-0000-4000-8001-000000000000/00000103-0000-4000-8001-000000000000', ({ request }) => {
        const url = new URL(request.url);
        requestedGroupIds.push(url.searchParams.get('message_group_id') ?? '');
        return HttpResponse.json({
          id: '00000103-0000-4000-8001-000000000000',
          message_group_id: '00000024-0000-4000-8001-000000000000',
          kind: 'tool_call',
          tool_name: 'run_skill_script',
          tool_inputs: { skill: 'w3a-multi-artifact-skill', script_path: 'scripts/generate_artifacts.py' },
          tool_output: '{"error":"output_artifact_upload_failed","detail":"HTTP 404: bucket not found"}',
          is_error: true,
        });
      }),
    );

    const at = '2026-12-04T10:00:00Z';

    const reloadedActions = asActions([
      {
        id: 'trace-101',
        type: 'tool',
        name: 'load_skill',
        status: 'complete',
        created_at: at,
        timestamp: at,
        traceStepId: '00000101-0000-4000-8001-000000000000',
        traceMessageGroupId: '00000024-0000-4000-8001-000000000000',
        toolMeta: { display_target: 'w3a-multi-artifact-skill', loaded_skill: 'w3a-multi-artifact-skill' },
      },
      {
        id: 'trace-102',
        type: 'tool',
        name: 'read_skill_file',
        status: 'complete',
        created_at: at,
        timestamp: at,
        traceStepId: '00000102-0000-4000-8001-000000000000',
        traceMessageGroupId: '00000024-0000-4000-8001-000000000000',
        toolMeta: { display_target: 'references/guide.md', loaded_skill: 'w3a-multi-artifact-skill' },
      },
      {
        id: 'trace-103',
        type: 'tool',
        name: 'run_skill_script',
        status: 'error',
        isError: true,
        created_at: at,
        timestamp: at,
        traceStepId: '00000103-0000-4000-8001-000000000000',
        traceMessageGroupId: '00000024-0000-4000-8001-000000000000',
        toolMeta: { display_target: 'scripts/generate_artifacts.py', loaded_skill: 'w3a-multi-artifact-skill' },
      },
      {
        id: 'trace-104',
        type: 'tool',
        name: 'read_project_context',
        status: 'complete',
        created_at: at,
        timestamp: at,
        traceStepId: '00000104-0000-4000-8001-000000000000',
        traceMessageGroupId: '00000024-0000-4000-8001-000000000000',
        toolMeta: { display_target: 'architecture/payments.md' },
      },
      {
        id: 'trace-105',
        type: 'tool',
        name: 'launch_capability',
        status: 'complete',
        created_at: at,
        timestamp: at,
        traceStepId: '00000105-0000-4000-8001-000000000000',
        traceMessageGroupId: '00000024-0000-4000-8001-000000000000',
        toolMeta: { display_target: 'w3a-saved-analyst-openai', agent_type: 'application' },
      },
      {
        id: 'trace-106',
        type: 'tool',
        name: 'ReviewStep',
        status: 'complete',
        created_at: at,
        timestamp: at,
        traceStepId: '00000106-0000-4000-8001-000000000000',
        traceMessageGroupId: '00000024-0000-4000-8001-000000000000',
        parent_agent_name: 'ReleasePipeline',
        parent_agent_call_id: 'call-rel-1',
        parent_agent_path: [{ name: 'ReleasePipeline', call_id: 'call-rel-1' }],
        toolMeta: { agent_type: 'pipeline', fanout_v1: { kind: 'parallel', ordinal: 1, total: 2 } },
      },
      {
        id: 'trace-107',
        type: 'tool',
        name: 'ScanStep',
        status: 'complete',
        created_at: at,
        timestamp: at,
        traceStepId: '00000107-0000-4000-8001-000000000000',
        traceMessageGroupId: '00000024-0000-4000-8001-000000000000',
        parent_agent_name: 'SecurityAgent',
        parent_agent_call_id: 'call-sec-1',
        parent_agent_path: [{ name: 'SecurityAgent', call_id: 'call-sec-1' }],
        toolMeta: { agent_type: 'application', fanout_v1: { kind: 'parallel', ordinal: 2, total: 2 } },
      },
    ]);

    const message: ChatMessage = {
      id: 'msg-reload-semantic',
      role: 'assistant',
      name: 'Coordinator',
      content: 'Summary.',
      createdAt: at,
      toolActions: reloadedActions as unknown as ChatMessage['toolActions'],
    };

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderWithTheme(
      <QueryClientProvider client={queryClient}>
        <ChatMessageList chatHistory={[message]} projectId={'00000001-0000-4000-8001-000000000000'} />
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole('button', { name: /Worked for/ }));
    expect(screen.getByText('w3a-multi-artifact-skill')).toBeVisible();
    expect(screen.getByText('references/guide.md')).toBeVisible();
    expect(screen.getByText('scripts/generate_artifacts.py')).toBeVisible();
    expect(screen.getByText('architecture/payments.md')).toBeVisible();
    expect(screen.getByText('Called saved:')).toBeVisible();
    expect(screen.getByText('w3a-saved-analyst-openai')).toBeVisible();
    expect(screen.queryByText('launch_capability')).toBeNull();
    expect(screen.queryByText('Skill')).toBeNull();
    expect(screen.queryByText('Skill file')).toBeNull();
    expect(screen.queryByText('Skill script')).toBeNull();
    expect(screen.queryByText('error')).toBeNull();
    expect(screen.getByText('Saved Pipeline')).toBeVisible();
    expect(screen.getByText('Saved Agent')).toBeVisible();
    expect(screen.getByTestId('chat-fanout-parallel-group')).toHaveTextContent('Parallel · 2 concurrent runs');

    const failedRow = screen.getByText('scripts/generate_artifacts.py');
    await user.click(failedRow);
    const failedCard = failedRow.closest('[data-testid="chat-tool-action"]') as HTMLElement;
    await user.click(within(failedCard).getByTestId('chat-tool-action-view-details'));
    await waitFor(() => expect(requestedGroupIds).toEqual(['00000024-0000-4000-8001-000000000000']));
    expect(await screen.findByText(/output_artifact_upload_failed/)).toBeVisible();
  });

  it('guards subagent type lookup against Object.prototype keys and inner-tool toolkit_type leakage', async () => {
    const { deriveSubAgentTypeByName } = await import('../../lib/approvalBuckets');
    const at = '2026-12-04T10:00:00Z';
    const workerActions = asActions([
      {
        id: 'w-inner',
        type: 'tool',
        name: 'call_app_toolkit',
        status: 'complete',
        created_at: at,
        timestamp: at,
        parent_agent_name: 'constructor',
        parent_agent_call_id: 'call-c1',
        parent_agent_path: [{ name: 'constructor', call_id: 'call-c1' }],
        toolMeta: { toolkit_type: 'application' },
      },
    ]);

    const derived = deriveSubAgentTypeByName(workerActions);
    expect(derived['constructor']).toBeUndefined();

    const message: ChatMessage = {
      id: 'msg-proto-safe',
      role: 'assistant',
      name: 'Coordinator',
      content: 'Done.',
      createdAt: at,
      toolActions: workerActions as unknown as ChatMessage['toolActions'],
    };

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const user = userEvent.setup();
    renderWithTheme(
      <QueryClientProvider client={queryClient}>
        <ChatMessageList chatHistory={[message]} projectId={'00000001-0000-4000-8001-000000000000'} />
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole('button', { name: /Worked for/ }));
    expect(screen.getByText('constructor')).toBeVisible();
    expect(screen.getByText('Subagent')).toBeVisible();
    expect(screen.queryByText('Saved Agent')).toBeNull();
  });

  it('hides non-thinking coordinator final-answer shells while keeping genuine intermediate Thought bursts chronological', async () => {
    const user = userEvent.setup();
    const actions = asActions([
      {
        id: 'th-inter',
        type: 'thinking_step',
        name: 'thinking_step',
        status: 'complete',
        hasThinking: true,
        thinking: 'Checking skill options before reading the guide.',
        content: '',
        created_at: '2026-12-04T10:00:00Z',
        timestamp: '2026-12-04T10:00:02Z',
      },
      {
        id: 'tc-1',
        type: 'tool',
        name: 'load_skill',
        status: 'complete',
        toolMeta: { display_target: 'w3a-multi-artifact-skill' },
        created_at: '2026-12-04T10:00:02Z',
        timestamp: '2026-12-04T10:00:03Z',
      },
      {
        id: 'th-final-shell',
        type: 'thinking_step',
        name: 'thinking_step',
        status: 'complete',
        hasThinking: false,
        thinking: '',
        content: 'Here is the final response text.',
        created_at: '2026-12-04T10:00:03Z',
        timestamp: '2026-12-04T10:00:04Z',
      },
    ]);

    renderWithTheme(<ApplicationAnswerThinking isStreaming={false} actions={actions} />);
    await user.click(screen.getByRole('button', { name: /Worked for/ }));
    const bursts = screen.getAllByTestId('chat-thought-burst');
    expect(bursts).toHaveLength(1);
    await user.click(within(bursts[0]!).getByRole('button', { name: /Thought for 2s/ }));
    expect(screen.getByTestId('chat-thought-burst-body')).toHaveTextContent(
      'Checking skill options before reading the guide.',
    );
  });

  it('keeps the composer footer mounted with the exact same DOM node across empty centered, active empty, and first-message transitions', () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const footerNode = <input data-testid="stable-composer-probe" aria-label="Message" />;

    const { rerender } = renderWithTheme(
      <QueryClientProvider client={queryClient}>
        <ChatMessageList chatHistory={[]} projectId={'00000001-0000-4000-8001-000000000000'} steering={{ enabled: true, centered: true, footer: footerNode }} />
      </QueryClientProvider>,
    );
    const initialInput = screen.getByTestId('stable-composer-probe');

    rerender(
      <QueryClientProvider client={queryClient}>
        <ChatMessageList chatHistory={[]} projectId={'00000001-0000-4000-8001-000000000000'} steering={{ enabled: true, centered: false, footer: footerNode }} />
      </QueryClientProvider>,
    );
    expect(screen.getByTestId('stable-composer-probe')).toBe(initialInput);

    rerender(
      <QueryClientProvider client={queryClient}>
        <ChatMessageList
          chatHistory={[{ id: 'm1', role: 'user', name: 'User', content: 'Hi', createdAt: '2026-12-04T10:00:00Z' }]}
          projectId={'00000001-0000-4000-8001-000000000000'}
          steering={{ enabled: true, centered: false, footer: footerNode }}
        />
      </QueryClientProvider>,
    );
    expect(screen.getByTestId('stable-composer-probe')).toBe(initialInput);
  });

  it('renders Parallel inside Worked for chronologically, close_agent as Message from: with Markdown excerpt + actions, 1 step singular, and no duplicate CloudSubAgents below', async () => {
    const user = userEvent.setup();
    const spawn1 = {
      id: 'call-spawn-1',
      type: 'tool',
      name: 'spawn_agent',
      status: 'complete',
      created_at: '2026-12-07T10:00:01Z',
      timestamp: '2026-12-07T10:00:01Z',
      toolInputs: { prompt: 'Audit webhook signature validation' },
    };
    const spawn2 = {
      id: 'call-spawn-2',
      type: 'tool',
      name: 'spawn_agent',
      status: 'complete',
      created_at: '2026-12-07T10:00:02Z',
      timestamp: '2026-12-07T10:00:02Z',
      toolInputs: { prompt: 'Check TLS certificates' },
    };
    const close1 = {
      id: 'call-close-1',
      type: 'tool',
      name: 'close_agent',
      status: 'complete',
      created_at: '2026-12-07T10:00:05Z',
      timestamp: '2026-12-07T10:00:05Z',
      toolInputs: { agent_id: 'agent-wh' },
      toolOutputs: JSON.stringify({
        agent_id: 'agent-wh',
        input_tokens: 3000,
        output_tokens: 762,
        result: '### Webhook Report\n\nAll **HMAC** checks passed.',
      }),
    };
    const answer = {
      id: 'ans-v3-timeline',
      role: 'assistant',
      content: 'Audit complete.',
      createdAt: '2026-12-07T10:00:06Z',
      subAgents: [
        {
          agentId: 'agent-wh',
          parentCallId: 'call-spawn-1',
          displayName: 'Webhook Auditor',
          profile: { name: 'Webhook Auditor', kindLabel: 'Subagent' },
          depth: 1,
          status: 'done',
          steps: 1,
          tokensUsed: 3762,
          items: [{ type: 'text', text: 'All HMAC checks passed.', ts: '2026-12-07T10:00:03Z' }],
          result: 'All HMAC checks passed.',
        },
        {
          agentId: 'agent-tls',
          parentCallId: 'call-spawn-2',
          displayName: 'TLS Auditor',
          profile: { name: 'TLS Auditor', kindLabel: 'Subagent' },
          depth: 1,
          status: 'done',
          steps: 2,
          tokensUsed: 1200,
          items: [],
          result: 'Certs valid.',
          children: [
            {
              agentId: 'agent-tls-leaf',
              parentAgentId: 'agent-tls',
              parentCallId: 'call-spawn-tls-leaf',
              displayName: 'OCSP Checker',
              profile: { name: 'OCSP Checker', kindLabel: 'Subagent' },
              depth: 2,
              status: 'done',
              steps: 1,
              tokensUsed: 400,
              items: [],
            },
          ],
        },
      ],
    } as unknown as ChatMessage;

    const actions = asActions([spawn1, spawn2, close1]);
    const answerWithActions = { ...answer, toolActions: actions } as unknown as ChatMessage;
    renderWithTheme(
      <TranscriptViewerProvider runs={buildTranscriptRuns([answerWithActions])}>
        <ApplicationAnswer answer={answer} messageId={answer.id} toolActions={actions} />
      </TranscriptViewerProvider>,
    );

    // CloudSubAgents fallback must NOT duplicate matched lanes below Worked for
    expect(screen.getAllByTestId('cloud-subagents')).toHaveLength(1);

    // Open Worked for panel
    await user.click(screen.getByRole('button', { name: /Worked for/ }));

    const accordion = screen.getByTestId('chat-answer-thought-accordion');
    const parallelCard = within(accordion).getByTestId('cloud-subagents');
    expect(parallelCard).toHaveTextContent('Parallel · 2 concurrent runs');
    expect(parallelCard).toHaveTextContent('1 step');
    expect(parallelCard).not.toHaveTextContent('1 steps');
    // Expand TLS Auditor to inspect nested depth-2 child
    await user.click(within(parallelCard).getByRole('button', { name: 'TLS Auditor' }));
    expect(within(parallelCard).getByTestId('cloud-subagent-children')).toHaveTextContent('OCSP Checker');

    const closeRow = within(accordion).getByTestId('chat-close-agent-row');
    expect(closeRow).toHaveTextContent('Message from:');
    expect(closeRow).toHaveTextContent('Webhook Auditor');
    // Close row follows Parallel card chronologically
    expect(parallelCard.compareDocumentPosition(closeRow) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    // Expand Message from row -> clean Markdown excerpt, NO raw JSON wrapper
    await user.click(within(closeRow).getByTestId('chat-close-agent-toggle'));
    const excerpt = within(closeRow).getByTestId('chat-close-agent-excerpt');
    expect(excerpt).toHaveTextContent('Webhook Report');
    expect(excerpt).toHaveTextContent('All HMAC checks passed.');
    expect(excerpt.textContent).not.toContain('"agent_id"');
    expect(excerpt.textContent).not.toContain('"input_tokens"');

    // Open full transcript button + View details button -> ToolModal
    expect(within(closeRow).getByTestId('chat-close-agent-open-full-transcript')).toHaveTextContent('Open full transcript');
    await user.click(within(closeRow).getByTestId('chat-tool-action-view-details'));
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
  });

  it('resolves saved entity names for launch_capability from toolMeta, toolOutputs, toolInputs, and participant tools', () => {
    expect(resolveSemanticStepPresentation({ name: 'launch_capability', toolMeta: { display_target: 'Webhook Pipeline' } }).target).toBe('Webhook Pipeline');
    expect(
      resolveSemanticStepPresentation({
        name: 'launch_capability',
        toolOutputs: JSON.stringify({ parent_agent_path: [{ name: 'Security Reviewer' }] }),
      }).target,
    ).toBe('Security Reviewer');
    expect(
      resolveSemanticStepPresentation({
        name: 'launch_capability',
        toolInputs: { capability_id: 'agent:7', entity_name: 'Release Checker' },
      }).target,
    ).toBe('Release Checker');

    const [built] = buildToolActions(
      [],
      [{ tool_run_id: 'lc-1', tool_name: 'launch_capability', tool_inputs: { kind: 'agent', id: '00000099-0000-4000-8001-000000000000' } }],
      '2026-12-07T10:00:00Z',
      undefined,
      { id: 'p-1', meta: { tools: [{ id: '00000099-0000-4000-8001-000000000000', name: 'Compliance Auditor' }] } } as unknown as Parameters<typeof buildToolActions>[4],
    );
    expect(built?.toolMeta?.['display_target']).toBe('Compliance Auditor');
  });

  it('extracts real Task brief from matched spawn_agent, deduplicates Thought matching result, renders Final report Markdown safely, and defaults railOpen false at 1440px', () => {
    const actions = asActions([
      {
        id: 'sp-1',
        type: 'tool',
        name: 'spawn_agent',
        status: 'complete',
        toolInputs: { task: 'Inspect API rate limiting configuration in gateway' },
      },
    ]);
    const message = {
      id: 'ans-run-brief',
      role: 'assistant',
      content: 'Root done.',
      createdAt: '2026-12-07T10:00:05Z',
      toolActions: actions,
      subAgents: [
        {
          agentId: 'ag-1',
          parentCallId: 'sp-1',
          displayName: 'Researcher',
          profile: { name: 'Researcher', kindLabel: 'Subagent' },
          depth: 1,
          status: 'done',
          steps: 2,
          items: [
            { type: 'text', text: '## Findings\n\nAll endpoints verified.', ts: '2026-12-07T10:00:02Z' },
          ],
          result: '## Findings\n\nAll endpoints verified.',
        },
      ],
    } as unknown as ChatMessage;

    const runs = buildTranscriptRuns([message]);
    const child = runs.find((run) => run.id === 'subagent:ag-1');
    expect(child).toBeDefined();
    expect(child?.brief).toBe('Inspect API rate limiting configuration in gateway');
    // Duplicate text thought must not appear alongside message_out Final report
    expect(child?.steps.filter((step) => step.kind === 'thought')).toHaveLength(0);
    const finalReport = child?.steps.find((step) => step.kind === 'message_out');
    expect(finalReport).toBeDefined();

    renderWithTheme(
      <TranscriptStepRow
        step={{
          ...finalReport!,
          summaryText: '### Audit Outcome\n\n- **Status**: clean<script>alert(1)</script>',
        }}
        onInspect={vi.fn()}
        onOpenChild={vi.fn()}
      />,
    );
    const reportEl = screen.getByTestId('chat-transcript-final-report');
    expect(reportEl.querySelector('h3')).toHaveTextContent('Audit Outcome');
    expect(reportEl.querySelector('strong')).toHaveTextContent('Status');
    expect(reportEl.querySelector('script')).toBeNull();

    // Responsive railOpen default: false at 1440px, true at 1680px
    const origWidth = window.innerWidth;
    try {
      Object.defineProperty(window, 'innerWidth', { configurable: true, value: 1440 });
      function Probe() {
        const viewer = useTranscriptViewer();
        return <span data-testid="rail-open-probe">{String(viewer?.railOpen)}</span>;
      }
      const { unmount } = renderWithTheme(
        <TranscriptViewerProvider runs={runs}>
          <Probe />
        </TranscriptViewerProvider>,
      );
      expect(screen.getByTestId('rail-open-probe')).toHaveTextContent('false');
      unmount();

      Object.defineProperty(window, 'innerWidth', { configurable: true, value: 1680 });
      renderWithTheme(
        <TranscriptViewerProvider runs={runs}>
          <Probe />
        </TranscriptViewerProvider>,
      );
      expect(screen.getByTestId('rail-open-probe')).toHaveTextContent('true');
    } finally {
      Object.defineProperty(window, 'innerWidth', { configurable: true, value: origWidth });
    }
  });

  it('excludes trailing non-thinking final-answer llm rows from Worked for duration calculation', () => {
    const t0 = '2026-12-08T07:47:13.296Z';
    const tToolEnd = '2026-12-08T07:47:14.690Z';
    const tFinalAnswerEnd = '2026-12-08T07:47:18.031Z';
    const actions = asActions([
      {
        id: 't1',
        type: 'tool',
        name: 'read_skill_file',
        status: 'complete',
        created_at: t0,
        timestamp: tToolEnd,
        ended_at: tToolEnd,
      },
      {
        id: 'llm-final',
        type: 'llm',
        name: 'claude-sonnet-4-6',
        status: 'complete',
        hasThinking: false,
        thinking: '',
        content: 'Final answer body',
        created_at: tToolEnd,
        timestamp: tFinalAnswerEnd,
        ended_at: tFinalAnswerEnd,
      },
    ]);

    renderWithTheme(<ApplicationAnswerThinking isStreaming={false} actions={actions} />);
    expect(screen.getByRole('button', { name: /Worked for 1s/ })).toBeInTheDocument();
  });

  it('keeps intermediate persisted pre-tool commentary visible on reload while still hiding trailing final-answer shells', async () => {
    const user = userEvent.setup();
    const actions = asActions([
      {
        id: 'trace-11',
        traceStepId: '00000011-0000-4000-8001-000000000000',
        traceMessageGroupId: '00000020-0000-4000-8001-000000000000',
        type: 'thinking_step',
        name: 'thinking_step',
        status: 'complete',
        hasThinking: false,
        thinking: '',
        content: "I'll validate the pipeline schema first.",
        created_at: '2026-12-08T11:17:30Z',
        timestamp: '2026-12-08T11:17:32Z',
        ended_at: '2026-12-08T11:17:32Z',
      },
      {
        id: 'tc-12',
        type: 'tool',
        name: 'validate_pipeline_yaml',
        status: 'complete',
        created_at: '2026-12-08T11:17:32Z',
        timestamp: '2026-12-08T11:17:33Z',
        ended_at: '2026-12-08T11:17:33Z',
      },
      {
        id: 'trace-29',
        traceStepId: '00000029-0000-4000-8001-000000000000',
        traceMessageGroupId: '00000020-0000-4000-8001-000000000000',
        type: 'thinking_step',
        name: 'thinking_step',
        status: 'complete',
        hasThinking: false,
        thinking: '',
        content: 'The pipeline is saved.',
        created_at: '2026-12-08T11:17:33Z',
        timestamp: '2026-12-08T11:17:36Z',
        ended_at: '2026-12-08T11:17:36Z',
      },
    ]);

    renderWithTheme(<ApplicationAnswerThinking isStreaming={false} actions={actions} />);
    await user.click(screen.getByRole('button', { name: /Worked for 3s/ }));
    const bursts = screen.getAllByTestId('chat-thought-burst');
    expect(bursts).toHaveLength(1);
    await user.click(within(bursts[0]!).getByRole('button', { name: /Thought for 2s/ }));
    expect(screen.getByTestId('chat-thought-burst-body')).toHaveTextContent(
      "I'll validate the pipeline schema first.",
    );
  });

  it('hides settled blank hasThinking=false child llm steps live while keeping real thinking and failed rows', async () => {
    const user = userEvent.setup();
    const childPath = [{ name: 'SubAgent', call_id: 'call-sub-1' }];
    const actions = asActions([
      {
        id: 'child-blank-pretool',
        type: 'llm',
        name: 'gpt-5.4',
        status: 'complete',
        hasThinking: false,
        thinking: '',
        content: '',
        parent_agent_name: 'SubAgent',
        parent_agent_call_id: 'call-sub-1',
        parent_agent_path: childPath,
        created_at: '2026-12-09T10:00:00Z',
        timestamp: '2026-12-09T10:00:01Z',
      },
      {
        id: 'child-pretool-commentary',
        type: 'llm',
        name: 'gpt-5.4',
        status: 'complete',
        hasThinking: false,
        thinking: '',
        content: 'Checking MCP...',
        parent_agent_name: 'SubAgent',
        parent_agent_call_id: 'call-sub-1',
        parent_agent_path: childPath,
        created_at: '2026-12-09T10:00:01Z',
        timestamp: '2026-12-09T10:00:01Z',
      },
      {
        id: 'child-real-think',
        type: 'llm',
        name: 'gpt-5.4',
        status: 'complete',
        hasThinking: true,
        thinking: 'Checking tool output before final answer.',
        content: '',
        parent_agent_name: 'SubAgent',
        parent_agent_call_id: 'call-sub-1',
        parent_agent_path: childPath,
        created_at: '2026-12-09T10:00:01Z',
        timestamp: '2026-12-09T10:00:02Z',
      },
      {
        id: 'child-mcp-tool',
        type: 'tool',
        name: 'lookup_mcp',
        status: 'complete',
        parent_agent_name: 'SubAgent',
        parent_agent_call_id: 'call-sub-1',
        parent_agent_path: childPath,
        created_at: '2026-12-09T10:00:02Z',
        timestamp: '2026-12-09T10:00:02Z',
      },
      {
        id: 'child-failed-llm',
        type: 'llm',
        name: 'gpt-5.4',
        status: 'error',
        isError: true,
        hasThinking: false,
        thinking: '',
        content: 'Model call failed.',
        parent_agent_name: 'SubAgent',
        parent_agent_call_id: 'call-sub-1',
        parent_agent_path: childPath,
        created_at: '2026-12-09T10:00:02Z',
        timestamp: '2026-12-09T10:00:03Z',
      },
    ]);

    renderWithTheme(<ApplicationAnswerThinking isStreaming={false} actions={actions} />);
    await user.click(screen.getByRole('button', { name: /Worked for/ }));
    await user.click(screen.getByRole('button', { name: /SubAgent/ }));
    const bursts = screen.getAllByTestId('chat-thought-burst');
    expect(bursts).toHaveLength(3);
    await user.click(within(bursts[0]!).getByRole('button'));
    expect(screen.getByText('Checking MCP...')).toBeVisible();
    expect(screen.queryByText('No reasoning text recorded.')).toBeNull();
  });

  it('omits target_call_id for root steering, passes target_call_id for child lanes, hydrates on reload, and blocks pipelines', async () => {
    const { http, HttpResponse } = await import('msw');
    const { server } = await import('@/test/setup');
    const { configureGeneratedClient } = await import('@/shared/api/generated/mutator');
    configureGeneratedClient({ baseUrl: '/api/v2' });

    const posted: Array<{ content: string; target_call_id?: string }> = [];
    const respId = '00000000-0000-4000-8000-000000000789';
    server.use(
      http.post(`*/elitea_core/task/prompt_lib/00000002-0000-4000-8001-000000000000/${respId}/steering`, async ({ request }) => {
        const body = (await request.json()) as { content: string; target_call_id?: string };
        posted.push(body);
        return HttpResponse.json(
          {
            id: body.target_call_id ? 'steer-lane-1' : 'steer-root-1',
            response_message_id: respId,
            target_call_id: body.target_call_id ?? null,
            state: 'pending',
            content: body.content,
            revision: 1,
          },
          { status: 202 },
        );
      }),
      http.get(`*/elitea_core/task/prompt_lib/00000002-0000-4000-8001-000000000000/${respId}/steering`, ({ request }) => {
        const callId = new URL(request.url).searchParams.get('target_call_id');
        return HttpResponse.json({
          items: callId === 'a_lane_1'
            ? [
                {
                  id: 'steer-reload-1',
                  response_message_id: respId,
                  target_call_id: 'a_lane_1',
                  state: 'injected',
                  content: 'reloaded child directive',
                  revision: 2,
                },
              ]
            : [],
        });
      }),
    );

    const at = '2026-12-08T11:20:00Z';
    const rootMessage: ChatMessage = {
      id: respId,
      role: 'assistant',
      name: 'Coordinator',
      content: '',
      createdAt: at,
      isLoading: true,
      isStreaming: true,
      toolActions: asActions([
        {
          id: 'spawn-call-1',
          type: 'tool',
          name: 'spawn_agent',
          status: 'processing',
          created_at: at,
          timestamp: at,
        },
        {
          id: 'pipe-call-1',
          type: 'tool',
          name: 'deploy_pipeline',
          status: 'processing',
          created_at: at,
          timestamp: at,
          toolkit_type: 'pipeline',
          agent_type: 'pipeline',
          is_pipeline: true,
          parent_agent_call_id: 'pipe-call-1',
          parent_agent_path: [{ name: 'deploy_pipeline', call_id: 'pipe-call-1', is_pipeline: true }],
        },
      ]) as unknown as ChatMessage['toolActions'],
      subAgents: [
        {
          agentId: 'a_lane_1',
          parentCallId: 'spawn-call-1',
          ordinal: 1,
          depth: 1,
          displayName: 'LaneWorker',
          status: 'running',
          steps: 1,
          items: [],
          children: [],
        },
      ],
    };

    const runs = buildTranscriptRuns([rootMessage], { isPipelineConversation: false, isStopping: false, assistantName: 'Coordinator' });
    const laneRun = runs.find((r) => r.targetCallId === 'a_lane_1');
    const pipeRun = runs.find((r) => r.name === 'deploy_pipeline');
    expect(laneRun?.steerable).toBe(true);
    expect(pipeRun?.steerable).toBe(false);
    expect(pipeRun?.targetCallId).toBeUndefined();

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { unmount } = renderWithTheme(
      <QueryClientProvider client={queryClient}>
        <ChatMessageList
          chatHistory={[rootMessage]}
          isStreaming
          projectId={'00000002-0000-4000-8001-000000000000'}
          assistant={{ name: 'Coordinator', conversationUuid: 'conv-1' }}
          steering
        />
      </QueryClientProvider>,
    );

    // Open runs rail, select running LaneWorker (a_lane_1), and steer it directly.
    fireEvent.click(screen.getByTestId('chat-runs-toggle-btn'));
    fireEvent.click(screen.getByRole('button', { name: /LaneWorker/ }));
    const childForm = screen.getByTestId('chat-transcript-steer-form');
    fireEvent.change(within(childForm).getByRole('textbox'), { target: { value: 'Check OAuth edge' } });
    fireEvent.submit(childForm);

    await waitFor(() =>
      expect(posted).toEqual([{ content: 'Check OAuth edge', target_call_id: 'a_lane_1' }]),
    );
    expect(useChatSteeringStore.getState().own[respId]).toBeUndefined();

    // Selecting the pipeline node replaces TranscriptSteerFooter with PipelineControlStrip.
    const railPipeBtn = screen.getByRole('button', { name: /deploy_pipeline/ });
    fireEvent.click(railPipeBtn);
    expect(screen.queryByTestId('chat-transcript-steer-form')).toBeNull();
    expect(screen.getByTestId('chat-pipeline-control-strip')).toBeInTheDocument();
    unmount();

    // Simulate F5 reload after the child lane completed: opening LaneWorker hydrates child steering items.
    useChatSteeringStore.resetForTests();
    const settledMessage: ChatMessage = {
      ...rootMessage,
      isLoading: false,
      isStreaming: false,
      content: 'Done.',
      subAgents: [
        {
          ...(rootMessage.subAgents?.[0] as NonNullable<ChatMessage['subAgents']>[number]),
          status: 'completed',
        },
      ],
    };
    const { unmount: unmountReload } = renderWithTheme(
      <QueryClientProvider client={queryClient}>
        <ChatMessageList chatHistory={[settledMessage]} isStreaming={false} projectId={'00000002-0000-4000-8001-000000000000'} steering />
      </QueryClientProvider>,
    );
    fireEvent.click(screen.getByTestId('chat-runs-toggle-btn'));
    fireEvent.click(screen.getByRole('button', { name: /LaneWorker/ }));
    await waitFor(() =>
      expect(screen.getByTestId('chat-transcript-steer-item')).toHaveTextContent('reloaded child directive'),
    );
    unmountReload();

    // Root non-pipeline run (tier === 0) omits target_call_id when steered directly.
    useChatSteeringStore.resetForTests();
    const rootOnlyMsg: ChatMessage = {
      id: respId,
      role: 'assistant',
      name: 'Coordinator',
      content: '',
      createdAt: at,
      isLoading: true,
      isStreaming: true,
    };
    const rootPosted: Array<Record<string, unknown>> = [];
    server.use(
      http.post(`*/elitea_core/task/prompt_lib/00000002-0000-4000-8001-000000000000/${respId}/steering`, async ({ request }) => {
        const body = (await request.json()) as Record<string, unknown>;
        rootPosted.push(body);
        return HttpResponse.json(
          {
            id: 'steer-root-only',
            response_message_id: respId,
            target_call_id: null,
            state: 'pending',
            content: body['content'],
            revision: 1,
          },
          { status: 202 },
        );
      }),
    );
    const rootRuns = [
      {
        id: `root:${respId}`,
        parentId: null,
        tier: 0,
        name: 'Coordinator',
        kindLabel: 'Agent',
        isTemporary: false,
        dagCacheHit: false,
        isPipeline: false,
        inPipelineSubtree: false,
        status: 'running' as const,
        duration: '',
        stepsCount: 0,
        brief: 'Task',
        messageId: respId,
        guardrailsCount: 0,
        steerable: true,
        steps: [],
      },
    ];
    const onSteerSpy = vi.fn(async (_runId: string, text: string) => {
      const { queueSteering, newSteeringKey } = await import('@/entities/conversation/api/steeringApi');
      const r = await queueSteering({ projectId: '00000002-0000-4000-8001-000000000000', responseMessageId: respId }, text, newSteeringKey());
      expect(r.ok).toBe(true);
    });
    renderWithTheme(
      <TranscriptWorkbenchShell runs={rootRuns} projectId={'00000002-0000-4000-8001-000000000000'} onSteerRun={onSteerSpy}>
        <button type="button" onClick={() => {}}>anchor</button>
      </TranscriptWorkbenchShell>,
    );
    fireEvent.click(screen.getByTestId('chat-runs-toggle-btn'));
    const rootForm = screen.getByTestId('chat-transcript-steer-form');
    fireEvent.change(within(rootForm).getByRole('textbox'), { target: { value: 'Keep root short' } });
    fireEvent.submit(rootForm);
    await waitFor(() => expect(rootPosted).toEqual([{ content: 'Keep root short' }]));
    expect('target_call_id' in (rootPosted[0] ?? {})).toBe(false);
    void rootOnlyMsg;
  });
});
