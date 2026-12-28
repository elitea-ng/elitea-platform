/**
 * DEV ONLY — the desktop shell without a host or a deployment, for looking at
 * it in a browser (`npx vite --mode desktop`, then `/?harness`; add
 * `&chrome=mac` for the macOS title-bar overlay, `&mode=light|dark`, and
 * `&vibrancy` for the transparent sidebar over a stand-in wallpaper — the
 * worst case for the tint, as no real material softens it).
 *
 * The workspace, index and native-shell IPC are the in-memory fakes the tests use;
 * the few API calls the workspace screens make are answered from canned data.
 * `window.__harness.playTurn()` scripts an agent turn against the fake host;
 * `window.__harness.playActivity()` puts the Local work threads (`&threads`)
 * in the four activity states (running, needs you, unread, read).
 *
 * `main.tsx` imports this behind `import.meta.env.DEV`, so no production build
 * contains it.
 */
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from '@tanstack/react-router';
import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';

import { AppProviders } from '@/app/providers/AppProviders';
import { BrandThemeProvider } from '@/app/providers/BrandThemeProvider';
import { AdditionalFoldersIpcProvider } from '@/features/additional-folders';
import { TelemetryFirstRunNotice } from '@/features/client-telemetry';
import { TrustIpcProvider } from '@/features/folder-trust';
import { recordThread, WorkspaceIpcProvider } from '@/features/workspace';
import { HandoffIpcProvider } from '@/features/workspace-handoff';
import { IndexIpcProvider } from '@/features/workspace-index';
import WorkspaceSessionPage from '@/pages/workspace/WorkspaceSessionPage';
import WorkspacesPage from '@/pages/workspace/WorkspacesPage';
import ArchivedChatsPage from '@/pages/chat-archived/ArchivedChatsPage';
import { RouteError } from '@/routes/-ui/RouteStatus';
import { configureGeneratedClient } from '@/shared/api/generated/mutator';
import { BROWSER_PLATFORM } from '@/shared/desktop/appEvents';
import { installTestEventSource } from '@/shared/api/sse/testing';
import { createFakeAppIpc, MACOS_PLATFORM } from '@/shared/desktop/appEvents.fake';
import { createFakeWorkspaceIpc } from '@/shared/desktop/workspaceIpc.fake';
import type { TurnErrorPayload } from '@/shared/desktop/workspaceIpc';
import { createFakeHandoffIpc } from '@/shared/desktop/handoffIpc.fake';
import { createFakeIndexIpc } from '@/shared/desktop/indexIpc.fake';
import { installCompactionIpc } from '@/shared/desktop/compactionSettings';
import { createFakeCompactionIpc } from '@/shared/desktop/compactionSettings.fake';
import { PERMISSION_GROUPS, PERMISSIONS } from '@/shared/lib/permissions';
import { useSelectedProjectStore } from '@/widgets/app-shell';
import { AppIpcProvider, DesktopFrame, useActivityFeed, useDesktopLayout } from '@/widgets/desktop-shell';
import { FOLDERS, guardrailNoticeReads, guid, HarnessChat, installApiStub, Placeholder, setGuardrailNotices } from './devHarnessData';
import { floorHarness } from './devHarnessFloor';
import { harnessSettingsRoutes } from './devHarnessSettings';
import { harnessTelemetry } from './devHarnessTelemetry';
import { crashHarness, HarnessCrash } from './devHarnessCrash';
import { SendReportHost } from './SendReportHost';
import { harnessAdditionalFoldersIpc, harnessTrustIpc, teamTalkHarness } from './devHarnessTeamTalk';

export function mountDesktopHarness(container: HTMLElement): void {
  const params = new URLSearchParams(window.location.search);
  const mode = params.get('mode');
  // oxlint-disable-next-line elitea/no-raw-webstorage -- dev-only: the theme's own mode key (`el-mode`), set before it mounts.
  if (mode === 'light' || mode === 'dark') window.localStorage.setItem('el-mode', mode);
  (globalThis as { elitea_ui_config?: unknown }).elitea_ui_config = {
    vite_server_url: window.location.origin,
    vite_base_uri: '/',
    vite_public_project_id: guid(1),
  };
  configureGeneratedClient({ baseUrl: '/api/v2' });
  useSelectedProjectStore.getState().setProject({ id: '00000042-0000-4000-8001-000000000000', name: 'Platform team' });
  installApiStub();
  // Client error reporting under the desktop policy; `__harness.telemetry` records what left (`&telemetry=errors` opts in).
  const { record: telemetry, setLevel: setTelemetryLevel } = harnessTelemetry(params);

  if (params.has('threads')) {
    recordThread('w1', { id: guid(71), title: 'fix CI on the gateway', updatedAt: 1 });
    recordThread('w1', { id: guid(72), title: 'quick overview', updatedAt: 2 });
    recordThread('w1', { id: guid(73), title: 'rename the config keys', updatedAt: 3 });
    recordThread('w1', { id: guid(74), title: 'bump the chart version', updatedAt: 4 });
  }
  const ipc = createFakeWorkspaceIpc({
    workspaces: params.has('empty') ? [] : FOLDERS,
    nextOpen: { id: 'w3', path: '/Users/me/code/new-thing', name: 'new-thing', project_id: '00000042-0000-4000-8001-000000000000', is_git: true },
    files: [
      { path: 'README.md', kind: 'file' },
      { path: 'src', kind: 'dir' },
      { path: 'src/main.rs', kind: 'file' },
    ],
  });
  // `&indexOff`: the policy turns the local index off.
  const indexIpc = createFakeIndexIpc({
    policyAllowed: !params.has('indexOff'),
    statuses: { w1: { state: 'ready', files: 214, entities: 12_400, relations: 30_100, last_run: '2026-10-10T08:00:00Z' } },
  });
  // `&cloud`: threads start in the cloud; `&handoffOff`: the policy turns Send to cloud off.
  const handoffIpc = createFakeHandoffIpc({
    allowed: !params.has('handoffOff'),
    ...(params.has('cloud') ? { status: { state: 'CLOUD_IDLE', executor: 'cloud' as const, read_only: true, sent_from_here: true, epoch: 2 } } : {}),
  });
  // The Context tab's auto-compaction settings; `__harness.compactIdle()` plays a background idle compaction.
  const compaction = createFakeCompactionIpc();
  installCompactionIpc(compaction);
  // The cloud copy's reply streams over SSE: a scripted one, played by `__harness.playCloudReply()`.
  const streams = installTestEventSource();
  /**
   * The cloud copy's turn stream opens only once the send's POST has answered with its `events_url`, so a frame played
   * right after the Send click can find no stream and vanish. Every cloud player waits for that stream first.
   */
  const executionStream = async (timeoutMs = 30_000): Promise<void> => {
    const deadline = Date.now() + timeoutMs;
    while (!streams.getOpen().some((source) => source.url.includes('/executions/'))) {
      if (Date.now() > deadline) throw new Error('harness: no execution stream opened; send a message before playing the cloud copy');
      await new Promise((resolve) => setTimeout(resolve, 50));
    }
  };
  const vibrancy = params.has('vibrancy');
  if (vibrancy) {
    // A busy stand-in wallpaper behind the transparent page (NativeLook clears html/body).
    const wallpaper = document.createElement('style');
    // oxlint-disable-next-line elitea/no-raw-color -- dev-only: a wallpaper is not a brand colour.
    wallpaper.textContent = 'html[data-harness-wallpaper] { background: linear-gradient(135deg, #ff5f6d 0%, #ffc371 35%, #2b5876 70%, #ffffff 100%) fixed; }';
    document.head.append(wallpaper);
    document.documentElement.dataset['harnessWallpaper'] = '';
  }
  // Settings › Trusted folders (`&at=/settings/trusted-folders`): two folders (`&trustEmpty`: none), `__harness.trust.revoked` lists each Revoke.
  const trust = harnessTrustIpc(params.has('trustEmpty'));
  // Thread settings and Settings › Additional folders; `__harness.additionalFolders.calls` lists each command.
  const additionalFolders = harnessAdditionalFoldersIpc();
  const appIpc = createFakeAppIpc(
    params.get('chrome') === 'mac' || vibrancy ? { ...MACOS_PLATFORM, vibrancy } : BROWSER_PLATFORM,
  );
  // The folder rights too: New folder, Move to folder… and the drag in the Chats list.
  const permissions = new Set([...Object.values(PERMISSION_GROUPS).flat(), PERMISSIONS.chat.folders.create, PERMISSIONS.chat.folders.update, PERMISSIONS.chat.archive]);

  const rootRoute = createRootRoute({
    component: () => (
      <DesktopFrame
        permissions={permissions}
        projects={[{ id: '00000001-0000-4000-8001-000000000000', name: 'Public', suspended: false }, { id: '00000042-0000-4000-8001-000000000000', name: 'Platform team', suspended: false }]}
        selectedProjectId="00000042-0000-4000-8001-000000000000"
        onSelectProject={() => undefined}
      >
        <Outlet />
        <HarnessCrash site="route" />
      </DesktopFrame>
    ),
  });
  const page = (path: string, title: string) => createRoute({ getParentRoute: () => rootRoute, path, component: () => <Placeholder title={title} /> });
  const router = createRouter({
    routeTree: rootRoute.addChildren([
      createRoute({ getParentRoute: () => rootRoute, path: '/workspaces', component: WorkspacesPage }),
      createRoute({ getParentRoute: () => rootRoute, path: '/workspaces/$workspaceId', component: WorkspaceSessionPage }),
      page('/agents', 'Agents'),
      // Settings › its desktop rows, through the app's redirect (`&at=/settings/trusted-folders`, #3078).
      harnessSettingsRoutes(rootRoute),
      page('/marketplace', 'Marketplace'),
      createRoute({ getParentRoute: () => rootRoute, path: '/chat', component: () => <HarnessChat title="New chat" /> }),
      createRoute({ getParentRoute: () => rootRoute, path: '/chat/archived', component: ArchivedChatsPage }),
      createRoute({ getParentRoute: () => rootRoute, path: '/chat/$conversationId', component: () => <HarnessChat title="quick overview" /> }),
      createRoute({ getParentRoute: () => rootRoute, path: '/$projectId/chat/$conversationId', component: () => <HarnessChat title="quick overview" /> }),
    ]),
    history: createMemoryHistory({ initialEntries: [params.get('at') ?? '/workspaces'] }),
    // The app router's error screen, so a crash in a route shows what the app shows (`crash('route')`).
    defaultErrorComponent: RouteError,
  });

  if (params.has('threads')) {
    // Thread 72 reopens with a turn recorded on "this computer" (thread_history).
    const at = (seq: number) => ({ turn_id: 'recorded-1', seq });
    ipc.setHistory('w1', guid(72), [
      {
        turn_id: 'recorded-1',
        conversation_id: guid(72),
        conversation_uuid: null,
        prompt: 'Give me a quick overview of @README.md',
        mentions: ['README.md'],
        started_at: 1,
        finished_at: 2,
        events: [
          { ...at(0), kind: 'status', payload: { phase: 'running' } },
          { ...at(1), kind: 'tool_call', payload: { call_id: 'c1', tool: 'read_file', args_summary: 'README.md', remote: false } },
          { ...at(2), kind: 'tool_result', payload: { call_id: 'c1', ok: true, summary: '# Elitea platform', truncated: false } },
          { ...at(3), kind: 'text_delta', payload: { text: 'The repository is a **Go monorepo** with the desktop app in `apps/elitea-desktop`.' } },
          { ...at(4), kind: 'status', payload: { phase: 'done' } },
          { ...at(5), kind: 'done', payload: { committed: true, conversation_id: guid(72), message_ids: [], changed_files: 1 } },
        ],
        changes: [{ path: 'docs/notes.md', status: 'added', added: 2, removed: 0, diff: '@@ -0,0 +1,2 @@\n+# Notes\n+Overview.' }],
        events_truncated: false,
        state: 'done',
        live: false,
      },
    ]);
  }
  const turnId = (): string => `turn-${String(ipc.calls.started.length)}`;
  ipc.setChanges('turn-1', {
    files: [
      { path: 'src/main.rs', status: 'modified', added: 3, removed: 1, diff: '@@ -1,3 +1,5 @@\n fn main() {\n-    println!("hi");\n+    let name = "elitea";\n+    println!("hi {name}");\n+    run();\n }' },
      { path: 'docs/overview.md', status: 'added', added: 12, removed: 0, diff: '@@ -0,0 +1,2 @@\n+# Overview\n+The platform in one page.' },
    ],
  });
  (window as unknown as { __harness: unknown }).__harness = {
    ipc,
    appIpc,
    indexIpc,
    handoffIpc,
    compaction,
    trust,
    additionalFolders,
    telemetry,
    /** The person's choice in Settings › Privacy (`off` or `errors`), made from a journey. */
    setTelemetryLevel,
    /** A render error: `crash()` the app-wide boundary's error screen, `crash('route')` the route's; "Send report" when a dump exists (`&dump`). */
    crash: crashHarness,
    ...floorHarness((event) => ipc.emit(event), turnId),
    ...teamTalkHarness((event) => ipc.emit(event), turnId),
    /** The host summarized a thread in the background while it was idle. */
    compactIdle: (workspaceId = 'w1', conversationId = guid(71)) =>
      compaction.compact({ workspace_id: workspaceId, conversation_id: conversationId, reason: 'idle', before_tokens: 120_000, after_tokens: 24_000 }),
    feed: useActivityFeed,
    /** The cloud copy stops on an approval (`&cloud`, after a message was sent); `cards: 2` is a pause only the chat can answer. */
    async playCloudApproval(cards = 1) {
      await executionStream();
      const digest = `sha256:${'a'.repeat(64)}`;
      const card = (n: number) => ({ type: 'hitl', interrupt_id: `int-${String(n)}`, call_digest: digest, guardrail_type: 'sensitive_tool', node_name: 'sensitive_tool_guard', message: 'Deleting a file requires approval.', available_actions: ['approve', 'reject'], routes: {}, tool_call_id: `call-${String(n)}`, tool_name: 'delete_file', toolkit_name: 'artifacts', toolkit_type: 'artifact', action_label: 'Delete file', tool_args: { path: 'report.pdf' } });
      const list = Array.from({ length: cards }, (_, i) => card(i + 1));
      const meta = { thread_id: 'thread-root', chat_project_id: '00000042-0000-4000-8001-000000000000', message: 'Deleting a file requires approval.', hitl_interrupt: list[0], hitl_interrupts: list, node_name: 'sensitive_tool_guard', available_actions: ['approve', 'reject'], routes: {}, edit_state_key: null };
      const frame = (payload: Record<string, unknown>): string => JSON.stringify({ message_id: 'e3f5b0f2-8a3c-4d9a-9a1e-0c2b7f5d1a44', question_id: null, ...payload });
      streams.emit('execution.node_event', frame({ type: 'agent_start' }));
      streams.emit('execution.node_event', frame({ type: 'agent_hitl_interrupt', content: 'Deleting a file requires approval.', response_metadata: meta }));
    },
    /** The guardrail notices route's answer, and the runs it was asked for (ADR-0058 E6.4, E6.5). */
    setGuardrailNotices,
    guardrailNoticeReads,
    /** The cloud copy's turn fails with a control's refusal: the failure frame, carrying `notice` without its reference. */
    async playCloudRefusal(notice: Record<string, unknown>, content = 'refused') {
      await executionStream();
      const { reference: _reference, ...frameNotice } = notice;
      const frame = (payload: Record<string, unknown>): string => JSON.stringify({ message_id: 'e3f5b0f2-8a3c-4d9a-9a1e-0c2b7f5d1a44', question_id: null, ...payload });
      streams.emit('execution.node_event', frame({ type: 'agent_start' }));
      streams.emit('execution.node_event', frame({ type: 'error', content, response_metadata: { blocked_notice: frameNotice } }));
    },
    /** A local turn the gateway refused: the host's `error` event (`payload`: code, message, stage, reference, …). */
    playLocalRefusal(payload: TurnErrorPayload) {
      const id = turnId();
      ipc.emit({ turn_id: id, seq: 1, kind: 'status', payload: { phase: 'running' } });
      ipc.emit({ turn_id: id, seq: 2, kind: 'error', payload });
      ipc.emit({ turn_id: id, seq: 3, kind: 'status', payload: { phase: 'error' } });
      ipc.emit({ turn_id: id, seq: 4, kind: 'done', payload: { committed: false, conversation_id: guid(77), message_ids: [], changed_files: 0 } });
    },
    /** A reply streaming from the cloud copy of a thread (`&cloud`): `stage` 'running' stops mid-answer, 'done' finishes it. */
    async playCloudReply(stage: 'running' | 'done' = 'done') {
      await executionStream();
      const frame = (payload: Record<string, unknown>): string => JSON.stringify({ message_id: 'e3f5b0f2-8a3c-4d9a-9a1e-0c2b7f5d1a44', question_id: null, ...payload });
      streams.emit('execution.node_event', frame({ type: 'agent_start' }));
      streams.emit('execution.node_event', frame({ type: 'agent_llm_start' }));
      streams.emit('execution.node_event', frame({ type: 'agent_llm_chunk', content: 'Running the linter in the cloud copy… ' }));
      if (stage === 'running') return;
      streams.emit('execution.node_event', frame({ type: 'agent_llm_chunk', content: 'It is clean: **0 warnings**.' }));
      streams.emit('execution.node_event', frame({ type: 'pipeline_finish' }));
    },
    /** A shell notice (the banner under the toolbar). */
    notice: (message: string) => useDesktopLayout.getState().setNotice(message),
    router,
    /** The index builds: `n` of `total` files read (the island and the inspector follow). */
    playIndex(done = 40, total = 120) {
      const building = { state: 'building' as const, files: 0, entities: 0, relations: 0, vectors: 0, chunks: 0, last_run: null, changed_files: 0, error: null, policy_off: false, on_disk: true, watching: false };
      indexIpc.emit({ workspace_id: 'w1', phase: 'listing', message: null, status: building });
      indexIpc.emit({ workspace_id: 'w1', phase: 'parsing', message: `[extract] Parsing ${String(total)} files`, status: building });
      indexIpc.emit({ workspace_id: 'w1', phase: 'building', message: `[progress] Processed ${String(done)} files`, status: building });
    },
    /** A send to the cloud, part way through the upload. */
    playHandoff(done = 3, total = 10) {
      handoffIpc.emit({ conversation_uuid: '00000072-0000-4000-8001-000000000000', phase: 'upload', done, total, message: null });
    },
    /** The Local work threads (`&threads`) in the four activity states: 71 runs, 72 needs you, 73 is unread, 74 is open and read. */
    async playActivity() {
      const feed = useActivityFeed.getState();
      const owner = (conversationId: string) => ({ workspaceId: 'w1', workspaceName: 'elitea-platform', conversationId });
      const play = (turnId: string, conversationId: string, end: 'running' | 'approval' | 'done') => {
        feed.registerTurn(turnId, owner(conversationId));
        ipc.emit({ turn_id: turnId, seq: 1, kind: 'status', payload: { phase: 'running' } });
        if (end === 'approval') ipc.emit({ turn_id: turnId, seq: 2, kind: 'approval_request', payload: { request_id: `r-${turnId}`, tool: 'run_command', title: 'Run cargo test', detail: '', reason: '', can_remember: false } });
        if (end === 'done') ipc.emit({ turn_id: turnId, seq: 2, kind: 'done', payload: { committed: true, conversation_id: conversationId, message_ids: [], changed_files: 0 } });
      };
      await router.navigate({ to: '/workspaces/$workspaceId', params: { workspaceId: 'w1' }, search: { conversation: guid(74) } });
      play('act-71', guid(71), 'running');
      play('act-72', guid(72), 'approval');
      play('act-73', guid(73), 'done');
      play('act-74', guid(74), 'done');
    },
    playTurn(stage: 'running' | 'approval' | 'done' = 'done') {
      const id = turnId();
      const at = (seq: number) => ({ turn_id: id, seq });
      ipc.emit({ ...at(1), kind: 'status', payload: { phase: 'running', project_instructions: ['AGENTS.md'] } });
      ipc.emit({ ...at(2), kind: 'text_delta', payload: { text: 'Reading the repository layout first.' } });
      ipc.emit({ ...at(3), kind: 'tool_call', payload: { call_id: 'c1', tool: 'read_file', args_summary: 'README.md', remote: false } });
      ipc.emit({ ...at(4), kind: 'tool_result', payload: { call_id: 'c1', ok: true, summary: '# Elitea platform\nGo monorepo…', truncated: false } });
      ipc.emit({ ...at(4), kind: 'usage', payload: { prompt_tokens: 12_400, completion_tokens: 1200, total_tokens: 13_600, context: { used_tokens: 12_900, window_tokens: 200_000, phase: 'measured', compacted: false, window_fallback: false } } });
      ipc.emit({ ...at(5), kind: 'tool_call', payload: { call_id: 'c2', tool: 'run_command', args_summary: 'cargo test -p worker', remote: false } });
      if (stage === 'running') return;
      ipc.emit({
        ...at(6),
        kind: 'approval_request',
        payload: { request_id: 'r1', tool: 'run_command', title: 'Run cargo test', detail: 'Runs the worker tests', command: ['cargo', 'test', '-p', 'worker'], reason: 'not in the allow list', can_remember: true },
      });
      if (stage === 'approval') return;
      ipc.emit({ ...at(7), kind: 'tool_result', payload: { call_id: 'c2', ok: true, summary: 'test result: ok. 42 passed', truncated: false } });
      ipc.emit({ ...at(8), kind: 'text_delta', payload: { text: '\n\nAll 42 worker tests pass. I added docs/overview.md and tidied main.rs.' } });
      ipc.emit({ ...at(9), kind: 'done', payload: { committed: true, conversation_id: guid(77), message_ids: ['m1'], changed_files: 2 } });
      ipc.emit({ ...at(10), kind: 'status', payload: { phase: 'done' } });
    },
  };

  createRoot(container).render(
    <StrictMode>
      <AppProviders>
        <AppIpcProvider ipc={appIpc}>
          <WorkspaceIpcProvider ipc={ipc}>
            <IndexIpcProvider ipc={indexIpc}>
              <HandoffIpcProvider ipc={handoffIpc}>
                <TrustIpcProvider ipc={trust}>
                  <AdditionalFoldersIpcProvider ipc={additionalFolders}>
                    <RouterProvider router={router} />
                    {/* Outside the router: a render error here reaches the app-wide boundary, not the route's. */}
                    <HarnessCrash site="app" />
                    {/* `&firstRun`: the one-time notice about error reports, as `App` shows it after the first sign-in. */}
                    {params.has('firstRun') && <TelemetryFirstRunNotice onOpenSettings={() => void router.navigate({ to: '/settings/privacy' })} />}
                  </AdditionalFoldersIpcProvider>
                </TrustIpcProvider>
              </HandoffIpcProvider>
            </IndexIpcProvider>
          </WorkspaceIpcProvider>
        </AppIpcProvider>
      </AppProviders>
    </StrictMode>,
  );
  // The shell's "Send report" dialog, in a root of its own beside the app's, as in `DesktopShell`: it still opens when
  // the app shows its error screen.
  const shell = document.createElement('div');
  document.body.append(shell);
  createRoot(shell).render(
    <StrictMode>
      <BrandThemeProvider>
        <SendReportHost />
      </BrandThemeProvider>
    </StrictMode>,
  );
}
