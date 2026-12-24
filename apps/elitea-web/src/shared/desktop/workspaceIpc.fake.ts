/**
 * An in-memory `WorkspaceIpc` for tests and Storybook: the same surface, no
 * host. `emit` plays the host's side of the event channel, so a test can
 * script a turn (including out-of-order and duplicate events) exactly.
 */
import type {
  AgentEvent,
  AgentEventHandler,
  ApprovalDecision,
  AttachedImage,
  RestorePreview,
  StoredTurn,
  ThreadForkRequest,
  TurnChanges,
  TurnPrewarmRequest,
  TurnStartRequest,
  TurnStarted,
  TurnStatus,
  CustomCommand,
  Workspace,
  WorkspaceFile,
  WorkspaceIpc,
} from './workspaceIpc';
import type { ListedThreadSkill } from './threadSkillsIpc';
import { WorkspaceIpcError } from './workspaceIpc';
import type { SkillId } from '@elitea/client-core/ids';

type FailableCommand =
  | 'remove'
  | 'bindProject'
  | 'files'
  | 'commands'
  | 'startTurn'
  | 'resumeTurn'
  | 'attachFile'
  | 'attachBytes'
  | 'cancelTurn'
  | 'turnStatus'
  | 'respondApproval'
  | 'turnChanges'
  | 'restore'
  | 'restorePreview'
  | 'threadHistory'
  | 'deleteThreadHistory'
  | 'forkThreadHistory'
  | 'restorePointAfter'
  | 'pinThreadSkill'
  | 'threadSkills'
  | 'setThreadRespectAgentsMd'
  | 'steerTurn'
  | 'updateSteer'
  | 'retryCommit';

export interface FakeWorkspaceIpc extends WorkspaceIpc {
  /** Deliver an event to every subscriber. */
  emit(event: AgentEvent): void;
  /** Lists `workspace` from now on, as the host does for a task worktree it made. */
  addWorkspace(workspace: Workspace): void;
  readonly calls: {
    started: TurnStartRequest[];
    prewarmed: TurnPrewarmRequest[];
    commitRetries: string[];
    /** `resumeTurn` turn ids, in order. */
    resumed: string[];
    cancelled: string[];
    approvals: { requestId: string; decision: ApprovalDecision; feedback?: string | undefined }[];
    restores: { turnId: string; path?: string; confirmOlder?: boolean }[];
    fileQueries: { workspaceId: string; query: string; limit?: number }[];
    forks: ThreadForkRequest[];
    /** `thread_skill_pin` and `thread_skill_unpin` calls, in order. */
    pins: { workspaceId: string; conversationId: string; skillId: SkillId; pinned: boolean }[];
    /** `thread_respect_agents_md_set` calls, in order (issue 3130). */
    respects: { workspaceId: string; conversationId: string; respect: boolean }[];
    /** `attachFile` paths, and `attachBytes` calls (mime, base64 length), in order. */
    attachedFiles: { workspaceId: string; path: string }[];
    attachedBytes: { workspaceId: string; mime: string; length: number; name?: string }[];
    removedAttachments: { workspaceId: string; token: string }[];
    /** `agent_turn_steer` calls, then `agent_turn_steer_update` calls (`text` `null`: removed), in order. */
    steers: { turnId: string; text: string }[];
    steerUpdates: { turnId: string; steerId: string; text: string | null }[];
    /** `agent_exchange_stop` turn ids and `agent_exchange_skip` calls, in order (ADR-0061 decision 2c). */
    exchangeStops: string[];
    exchangeSkips: { turnId: string; participantId: number; handId?: string }[];
  };
  /** What `turn_changes` answers; `latest` defaults to true, `undone` to false. */
  setChanges(turnId: string, changes: Pick<TurnChanges, 'files'> & Partial<TurnChanges>): void;
  /** What `checkpoint_preview` answers (default: every changed file restored). */
  setPreview(turnId: string, preview: RestorePreview): void;
  /** What `checkpoint_after` answers for `turnId` (default: `null`, no later turn changed the folder). */
  setRestorePoint(turnId: string, next: string | null): void;
  /** Make a pinned skill unreadable (`thread_skills_list` then says `available: false`). */
  setPinAvailable(workspaceId: string, conversationId: string, skillId: SkillId, available: boolean): void;
  /** The project instruction files `thread_instructions_status` finds in a workspace's folder (default: none). */
  setInstructionFiles(workspaceId: string, files: string[]): void;
  /** What `thread_history` answers for one thread (default: nothing recorded). */
  setHistory(workspaceId: string, conversationId: string, turns: StoredTurn[]): void;
  /** What `agent_turn_status` answers for `turnId` (default: running). */
  setTurnStatus(turnId: string, status: TurnStatus): void;
  /** Make the next call of `command` reject the way the host does: `{code, message}` as a `WorkspaceIpcError`. */
  failNext(command: FailableCommand, code: string, message: string): void;
  subscriberCount(): number;
}

export interface FakeOptions {
  workspaces?: Workspace[];
  /** What `workspace_open` hands back (the folder the user "picked"). */
  nextOpen?: Workspace | null;
  /** Every workspace's files for `workspace_files`; the fake answers the ones whose path contains the query. */
  files?: WorkspaceFile[];
  /** What `commands_list` answers for every workspace (default: none). */
  commands?: CustomCommand[];
}

/** What the host refuses a restore with, given the turn's offer. */
function refusal(current: TurnChanges | undefined, path: string | undefined, confirmOlder: boolean): Promise<never> | undefined {
  if (current?.undone === true) return Promise.reject(new WorkspaceIpcError('already_undone', 'This turn’s changes were already undone.'));
  // "Undo" is for the newest turn; an older one needs the confirmation.
  if (path === undefined && current?.latest === false && !confirmOlder) {
    return Promise.reject(new WorkspaceIpcError('undo_not_latest', 'Only the newest turn of a folder can be undone.'));
  }
  return undefined;
}

export function createFakeWorkspaceIpc(options: FakeOptions = {}): FakeWorkspaceIpc {
  let workspaces = [...(options.workspaces ?? [])];
  const handlers = new Set<AgentEventHandler>();
  const changes = new Map<string, TurnChanges>();
  const previews = new Map<string, RestorePreview>();
  const restorePoints = new Map<string, string | null>();
  const statuses = new Map<string, TurnStatus>();
  const history = new Map<string, StoredTurn[]>();
  const threadPins = new Map<string, ListedThreadSkill[]>();
  const instructionFiles = new Map<string, string[]>();
  const respects = new Map<string, boolean>();
  const historyKey = (workspaceId: string, conversationId: string): string => `${workspaceId}\u0000${conversationId}`;
  const calls: FakeWorkspaceIpc['calls'] = { started: [], prewarmed: [], commitRetries: [], resumed: [], cancelled: [], approvals: [], restores: [], fileQueries: [], forks: [], pins: [], respects: [], attachedFiles: [], attachedBytes: [], removedAttachments: [], steers: [], steerUpdates: [], exchangeStops: [], exchangeSkips: [] };
  let attachments = 0;
  const attached = (name: string, mime: string): AttachedImage => {
    attachments += 1;
    return { token: `att-${String(attachments)}`, name, mime, bytes: 1234, width: 40, height: 30, thumbnail: 'data:image/jpeg;base64,AAAA' };
  };
  let turnCounter = 0;
  let steerCounter = 0;
  const failures = new Map<FailableCommand, WorkspaceIpcError>();
  const failure = (command: FailableCommand): Promise<never> | undefined => {
    const error = failures.get(command);
    if (error === undefined) return undefined;
    failures.delete(command);
    return Promise.reject(error);
  };

  return {
    calls,
    addWorkspace(workspace) {
      workspaces = [...workspaces.filter((w) => w.id !== workspace.id), workspace];
    },
    open() {
      const picked = options.nextOpen ?? null;
      if (picked !== null && !workspaces.some((w) => w.id === picked.id)) workspaces = [...workspaces, picked];
      return Promise.resolve(picked);
    },
    list() {
      return Promise.resolve([...workspaces]);
    },
    remove(id) {
      const failed = failure('remove');
      if (failed !== undefined) return failed;
      workspaces = workspaces.filter((w) => w.id !== id);
      for (const key of history.keys()) if (key.startsWith(`${id}\u0000`)) history.delete(key);
      return Promise.resolve();
    },
    bindProject(id, projectId) {
      const failed = failure('bindProject');
      if (failed !== undefined) return failed;
      workspaces = workspaces.map((w) => (w.id === id ? { ...w, project_id: projectId } : w));
      return Promise.resolve();
    },
    files(workspaceId, query, limit) {
      calls.fileQueries.push(limit === undefined ? { workspaceId, query } : { workspaceId, query, limit });
      const failed = failure('files');
      if (failed !== undefined) return failed;
      const needle = query.toLowerCase();
      const found = (options.files ?? []).filter((file) => file.path.toLowerCase().includes(needle));
      return Promise.resolve(found.slice(0, limit ?? 50));
    },
    attachFile(workspaceId, path) {
      calls.attachedFiles.push({ workspaceId, path });
      return failure('attachFile') ?? Promise.resolve(attached(path.split('/').pop() ?? path, 'image/png'));
    },
    attachBytes(workspaceId, mime, data, name) {
      calls.attachedBytes.push({ workspaceId, mime, length: data.length, ...(name === undefined ? {} : { name }) });
      return failure('attachBytes') ?? Promise.resolve(attached(name ?? 'pasted-image', mime));
    },
    removeAttachment(workspaceId, token) {
      calls.removedAttachments.push({ workspaceId, token });
      return Promise.resolve();
    },
    commands() {
      return failure('commands') ?? Promise.resolve([...(options.commands ?? [])]);
    },
    retryCommit(executionId) {
      calls.commitRetries.push(executionId);
      return failure('retryCommit') ?? Promise.resolve();
    },
    prewarm(request) {
      calls.prewarmed.push(request);
      return Promise.resolve({ version: true, participant: request.conversation_id !== undefined });
    },
    startTurn(request): Promise<TurnStarted> {
      calls.started.push(request);
      const failed = failure('startTurn');
      if (failed !== undefined) return failed;
      turnCounter += 1;
      return Promise.resolve({ turn_id: `turn-${String(turnCounter)}`, execution_id: `exec-${String(turnCounter)}` });
    },
    resumeTurn(turnId): Promise<TurnStarted> {
      calls.resumed.push(turnId);
      const failed = failure('resumeTurn');
      if (failed !== undefined) return failed;
      turnCounter += 1;
      return Promise.resolve({ turn_id: `turn-${String(turnCounter)}`, execution_id: `exec-${String(turnCounter)}` });
    },
    cancelTurn(turnId) {
      calls.cancelled.push(turnId);
      const failed = failure('cancelTurn');
      if (failed !== undefined) return failed;
      return Promise.resolve();
    },
    steerTurn(turnId, text) {
      calls.steers.push({ turnId, text });
      const failed = failure('steerTurn');
      if (failed !== undefined) return failed;
      steerCounter += 1;
      return Promise.resolve(`steer-${String(steerCounter)}`);
    },
    updateSteer(turnId, steerId, text) {
      calls.steerUpdates.push({ turnId, steerId, text });
      return failure('updateSteer') ?? Promise.resolve();
    },
    stopExchange(turnId) {
      calls.exchangeStops.push(turnId);
      return Promise.resolve();
    },
    skipInExchange(turnId, participantId, handId) {
      calls.exchangeSkips.push({ turnId, participantId, ...(handId === undefined ? {} : { handId }) });
      return Promise.resolve([]);
    },
    turnStatus(turnId) {
      const failed = failure('turnStatus');
      if (failed !== undefined) return failed;
      return Promise.resolve(statuses.get(turnId) ?? { state: 'running', done: null });
    },
    respondApproval(requestId, decision, feedback) {
      calls.approvals.push(feedback === undefined ? { requestId, decision } : { requestId, decision, feedback });
      const failed = failure('respondApproval');
      if (failed !== undefined) return failed;
      return Promise.resolve();
    },
    turnChanges(turnId) {
      const failed = failure('turnChanges');
      if (failed !== undefined) return failed;
      return Promise.resolve(changes.get(turnId) ?? { files: [], latest: true, undone: false });
    },
    restore(turnId, path, options) {
      const confirmOlder = options?.confirmOlder === true;
      calls.restores.push({ turnId, ...(path === undefined ? {} : { path }), ...(confirmOlder ? { confirmOlder } : {}) });
      const refused = failure('restore') ?? refusal(changes.get(turnId), path, confirmOlder);
      if (refused !== undefined) return refused;
      const current = changes.get(turnId);
      if (path === undefined && current !== undefined) changes.set(turnId, { ...current, latest: false, undone: true });
      return Promise.resolve({ restored: path === undefined ? (current?.files ?? []).map((f) => f.path) : [path] });
    },
    restorePreview(turnId) {
      const failed = failure('restorePreview');
      if (failed !== undefined) return failed;
      const files = changes.get(turnId)?.files ?? [];
      return Promise.resolve(previews.get(turnId) ?? { restored: files.map((f) => f.path), deleted: [] });
    },
    threadHistory(workspaceId, conversationId) {
      const failed = failure('threadHistory');
      if (failed !== undefined) return failed;
      return Promise.resolve(history.get(historyKey(workspaceId, conversationId)) ?? []);
    },
    deleteThreadHistory(workspaceId, conversationId) {
      const failed = failure('deleteThreadHistory');
      if (failed !== undefined) return failed;
      const key = historyKey(workspaceId, conversationId);
      const deleted = history.get(key)?.length ?? 0;
      history.delete(key);
      return Promise.resolve(deleted);
    },
    forkThreadHistory(request) {
      calls.forks.push(request);
      const failed = failure('forkThreadHistory');
      if (failed !== undefined) return failed;
      const source = history.get(historyKey(request.workspaceId, request.sourceConversationId)) ?? [];
      const end = request.upToTurnId === undefined ? source.length : source.findIndex((turn) => turn.turn_id === request.upToTurnId) + 1;
      if (end === 0 && request.upToTurnId !== undefined) return Promise.reject(new WorkspaceIpcError('turn_unknown', 'That turn is not in this thread.'));
      const renamed = (ids: readonly string[]): string[] => ids.map((id) => request.messageIds?.[id] ?? id);
      const copied = source.slice(0, end).map((turn, index) => ({
        ...turn,
        // As the host does: a copied `done` names the fork's messages.
        events: turn.events.map((event) =>
          event.kind === 'done' ? { ...event, payload: { ...event.payload, message_ids: renamed(event.payload.message_ids) } } : event,
        ),
        turn_id: `${turn.turn_id}-fork-${String(index)}`,
        conversation_id: request.targetConversationId,
        conversation_uuid: request.targetConversationUuid,
      }));
      if (copied.length > 0) history.set(historyKey(request.workspaceId, request.targetConversationId), copied);
      return Promise.resolve(copied.length);
    },
    threadSkills(workspaceId, conversationId) {
      const failed = failure('threadSkills');
      if (failed !== undefined) return failed;
      return Promise.resolve([...(threadPins.get(historyKey(workspaceId, conversationId)) ?? [])]);
    },
    threadInstructionsStatus(workspaceId, conversationId) {
      const respect = conversationId === undefined ? true : respects.get(historyKey(workspaceId, conversationId)) ?? true;
      return Promise.resolve({ files: [...(instructionFiles.get(workspaceId) ?? [])], respect });
    },
    setThreadRespectAgentsMd(workspaceId, conversationId, respect) {
      calls.respects.push({ workspaceId, conversationId, respect });
      const failed = failure('setThreadRespectAgentsMd');
      if (failed !== undefined) return failed;
      respects.set(historyKey(workspaceId, conversationId), respect);
      return Promise.resolve();
    },
    pinThreadSkill(workspaceId, conversationId, pin) {
      calls.pins.push({ workspaceId, conversationId, skillId: pin.skillId, pinned: true });
      const failed = failure('pinThreadSkill');
      if (failed !== undefined) return failed;
      const key = historyKey(workspaceId, conversationId);
      const held = threadPins.get(key) ?? [];
      if (!held.some((have) => have.skillId === pin.skillId)) threadPins.set(key, [...held, { ...pin, available: true }]);
      return Promise.resolve();
    },
    unpinThreadSkill(workspaceId, conversationId, skillId) {
      calls.pins.push({ workspaceId, conversationId, skillId, pinned: false });
      const key = historyKey(workspaceId, conversationId);
      const held = threadPins.get(key) ?? [];
      threadPins.set(
        key,
        held.filter((have) => have.skillId !== skillId),
      );
      return Promise.resolve(held.some((have) => have.skillId === skillId));
    },
    restorePointAfter(turnId) {
      return failure('restorePointAfter') ?? Promise.resolve(restorePoints.get(turnId) ?? null);
    },
    onEvent(handler) {
      handlers.add(handler);
      return Promise.resolve(() => {
        handlers.delete(handler);
      });
    },
    emit(event) {
      // Copy first: a handler may unsubscribe while we iterate.
      Array.from(handlers).forEach((handler) => handler(event));
    },
    setChanges(turnId, value) {
      changes.set(turnId, { latest: true, undone: false, ...value });
    },
    setPreview(turnId, preview) {
      previews.set(turnId, preview);
    },
    setRestorePoint(turnId, next) {
      restorePoints.set(turnId, next);
    },
    setInstructionFiles(workspaceId, files) {
      instructionFiles.set(workspaceId, [...files]);
    },
    setPinAvailable(workspaceId, conversationId, skillId, available) {
      const key = historyKey(workspaceId, conversationId);
      threadPins.set(
        key,
        (threadPins.get(key) ?? []).map((have) => (have.skillId === skillId ? { ...have, available } : have)),
      );
    },
    setHistory(workspaceId, conversationId, turns) {
      history.set(historyKey(workspaceId, conversationId), turns);
    },
    setTurnStatus(turnId, status) {
      statuses.set(turnId, status);
    },
    failNext(command, code, message) {
      failures.set(command, new WorkspaceIpcError(code, message));
    },
    subscriberCount: () => handlers.size,
  };
}
