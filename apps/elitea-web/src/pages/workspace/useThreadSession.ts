/**
 * The state of one thread on screen: the agent pick, the live turn, the
 * prompts sent here (the transcript pairs each with its turn), approvals
 * decided, and the side effects that tie the thread to the shell — the URL,
 * the folder's thread list, the last location, the app's project, and the
 * actions ⌘N / the palette reach.
 */
import { useEffect, useMemo, useRef, useState } from 'react';

import { useNavigate } from '@tanstack/react-router';
import { useMutation, useQueryClient, type UseMutationResult } from '@tanstack/react-query';

import {
  lastLocation,
  plan,
  readThreads,
  replayView,
  recordThread,
  threadsQueryKey,
  useWorkspaceTurn,
  type WorkspaceCommandId,
  type WorkspaceTurn,
} from '@/features/workspace';
import type { PlanView } from '@/shared/desktop/planIpc';
import type { ApprovalDecision, StoredTurn, Workspace, WorkspaceIpc } from '@/shared/desktop/workspaceIpc';
import { t } from '@/shared/i18n';
import { useSelectedProject } from '@/widgets/app-shell';
import { useActivityFeed, useDesktopLayout } from '@/widgets/desktop-shell';

import { turnSlots, type TurnSlot } from './chainSlots';
import type { ChangeSet, DecidedApproval } from './sessionTypes';
import { useThreadName } from './useThreadName';
import { useAgentSelection, type AgentSelection, type SelectionSeed } from './useAgentSelection';
import { peekHanded, useFirstMessageSlot, type FirstMessageSlot, type HandedFirstMessage } from './useFirstSend';
import type { PreThreadChoices } from './preThreadChoices';
import { useBindableProjects } from './useBindableProjects';
import { useSendPrompt, type SendPrompt, type SentImages } from './useSendPrompt';
import { useSessionCommands, type SessionCommands } from './useSessionCommands';
import { useThreadHistory, type ThreadHistory } from './useThreadHistory';
import { sameId, type ProjectId } from '@elitea/client-core/ids';

const LIST_KEY = ['workspace', 'list'] as const;

export interface ThreadSessionInput {
  ipc: WorkspaceIpc;
  workspace: Workspace;
  projectId: ProjectId;
  /** The thread the URL opened ('' = a new thread). */
  conversationId: string;
  /** The first send of a new thread created `id`: the page puts it in the URL without remounting. */
  onAdopt: (id: string) => void;
}

/** The selection the header and the "/" commands drive: leaving for a new thread goes through the URL. */
function threadAware(selection: AgentSelection, leaveThread: () => void): AgentSelection {
  return {
    ...selection,
    selectConversation: (id) => {
      if (id === '') leaveThread();
      else selection.selectConversation(id);
    },
  };
}

/** The bound project becomes the app's selected one: the Elitea pages follow the folder. */
function useFolderProject(projectId: ProjectId): ReturnType<typeof useBindableProjects> {
  const projects = useBindableProjects();
  const { project: selected, selectProject } = useSelectedProject();
  const selectedId = selected?.id;
  useEffect(() => {
    const bound = projects.find((p) => sameId(p.id, projectId));
    if (bound !== undefined && selectedId !== String(bound.id)) selectProject(String(bound.id), bound.name);
  }, [projects, projectId, selectedId, selectProject]);
  return projects;
}

/** What the shell's ⌘N / palette reach while this thread is on screen. */
function useShellRegistration(workspaceId: string, newThread: () => void, run: (command: WorkspaceCommandId) => void): void {
  const latest = useRef({ newThread, run });
  useEffect(() => {
    latest.current = { newThread, run };
  });
  useEffect(() => {
    useDesktopLayout.getState().setSession({
      workspaceId,
      newThread: () => latest.current.newThread(),
      togglePlanMode: () => latest.current.run('plan'),
    });
    return () => useDesktopLayout.getState().setSession(null);
  }, [workspaceId]);
}

/** A changed-files set's label: the person's prompt, or the marker of a turn that the host continued by itself. */
function slotLabel(slot: TurnSlot | undefined, prompts: readonly string[]): string {
  if (slot === undefined) return '';
  if ('prompt' in slot) return prompts[slot.prompt] ?? '';
  if ('resumed' in slot) return t('workspace.chain.resumedAfterRestart', 'Resumed after restart');
  if ('floor' in slot) return t('workspace.floor.answeredBy', 'Answered by {{name}}', { name: slot.floor });
  return t('workspace.chain.continued', 'Continued automatically ({{n}})', { n: String(slot.continuation) });
}

/** A host resume of a recorded turn after a restart becomes this page's turn (ADR-0045 decision 7). */
function useFollowResumes(history: ThreadHistory, watch: WorkspaceTurn['watch']): void {
  const recorded = history.kind === 'local' ? history.turns : undefined;
  useEffect(() => {
    if (recorded !== undefined) watch(recorded.filter((stored) => stored.state === 'interrupted').map((stored) => stored.turn_id));
  }, [recorded, watch]);
}

/** Every turn of the thread that changed files, newest first. */
function changeSetsOf(history: ThreadHistory, shown: ReadonlySet<string>, turn: WorkspaceTurn, prompts: readonly string[]): ChangeSet[] {
  const sets: ChangeSet[] = [];
  if (history.kind === 'local') {
    for (const stored of history.turns) {
      if (shown.has(stored.turn_id)) continue;
      const files = stored.changes ?? [];
      if (files.length === 0) continue;
      sets.push(stored.live ? { turnId: stored.turn_id, label: stored.prompt } : { turnId: stored.turn_id, label: stored.prompt, files });
    }
  }
  const session = [...turn.earlier, ...(turn.turnId === null ? [] : [{ turnId: turn.turnId, view: turn.view }])];
  const slots = turnSlots(session);
  session.forEach((entry, index) => {
    if ((entry.view.done?.changedFiles ?? 0) > 0) sets.push({ turnId: entry.turnId, label: slotLabel(slots[index], prompts) });
  });
  return sets.reverse();
}

interface RecordedPlan {
  turnId: string;
  view: ReturnType<typeof replayView>;
}

/** The recorded turns that sent a `plan_updated`, each replayed once (memoised on the history, not per render). */
function recordedPlansOf(turns: readonly StoredTurn[] | undefined): RecordedPlan[] {
  if (turns === undefined) return [];
  return turns.filter((stored) => stored.events.some((event) => event.kind === 'plan_updated')).map((stored) => ({ turnId: stored.turn_id, view: replayView(stored.events) }));
}

/**
 * The thread's checklist: the newest `plan_updated` of its turns — the
 * session's own, else the recorded ones (so the Plan tab replays after a
 * restart); `null` when none sent one or it was deleted.
 */
function threadPlan(recorded: readonly RecordedPlan[], shown: ReadonlySet<string>, turn: WorkspaceTurn): PlanView | null {
  const session = [...turn.earlier.map((entry) => entry.view), ...(turn.turnId === null ? [] : [turn.view])];
  if (session.some((view) => view.plan !== undefined)) return plan.latest(session);
  return plan.latest(recorded.filter((entry) => !shown.has(entry.turnId)).map((entry) => entry.view));
}

export interface ThreadSession extends Pick<SendPrompt, 'canSend' | 'sendError' | 'send' | 'prewarm'> {
  raw: AgentSelection;
  selection: AgentSelection;
  turn: WorkspaceTurn;
  commands: SessionCommands;
  run: (command: WorkspaceCommandId) => void;
  prompts: readonly string[];
  /** The images each of `prompts` carried (thumbnails), by the same index. */
  promptImages: readonly SentImages['shown'][];
  decided: readonly DecidedApproval[];
  answer: (requestId: string, decision: ApprovalDecision, feedback?: string) => void;
  /** The agent's checklist for the Plan tab. */
  plan: PlanView | null;
  undoTurnId: string | null;
  /** The thread's earlier turns (recorded here, or the server's messages). */
  history: ThreadHistory;
  /** The recorded turns already on screen as session turns (an adopted running one): not repeated as history. */
  shown: ReadonlySet<string>;
  changeSets: ChangeSet[];
  projects: ReturnType<typeof useBindableProjects>;
  rebind: UseMutationResult<void, Error, ProjectId>;
  createAgent: () => void;
  /** The new thread's first message, on screen before its turn starts (#3127). */
  first: FirstMessageSlot;
  /** The modes the folder's new thread chose before handing its first message to this (worktree) thread (#3144). */
  handedChoices: PreThreadChoices | undefined;
}

/**
 * The message (and agents) handed to a new thread of the workspace; none for an existing thread. The choices apply on
 * the mount that takes the message up only: a later mount (the message `adopted`, shown "Not sent") keeps what the
 * person set since, so a Bypass or Full auto turned off is not turned back on.
 */
function handedTo(workspaceId: string, conversationId: string): { message: HandedFirstMessage | undefined; seed: SelectionSeed | undefined; choices: PreThreadChoices | undefined; planMode: boolean } {
  const message = conversationId === '' ? peekHanded(workspaceId) : undefined;
  const choices = message?.adopted === true ? undefined : message?.choices;
  return { message, seed: message?.seed, choices, planMode: choices?.planMode === true };
}

export function useThreadSession({ ipc, workspace, projectId, conversationId, onAdopt }: ThreadSessionInput): ThreadSession {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  // A worktree's new thread: the message its folder's thread handed it, and the agents chosen there (#3127, #3128).
  const [handed] = useState(() => handedTo(workspace.id, conversationId));
  const raw = useAgentSelection(workspace.id, projectId, handed.seed, workspace.kind);
  const first = useFirstMessageSlot(handed.message, workspace.id);
  const turn = useWorkspaceTurn(ipc);
  const [prompts, setPrompts] = useState<string[]>([]);
  const [promptImages, setPromptImages] = useState<SentImages['shown'][]>([]);
  const [decided, setDecided] = useState<DecidedApproval[]>([]);
  const projects = useFolderProject(projectId);
  const { selectProject } = useSelectedProject();

  // The thread's history as it was when this session opened it: the session's
  // own turns (and the URL catching up with a new thread) never re-read it.
  const [opened] = useState(conversationId);
  const history = useThreadHistory(ipc, workspace.id, projectId, opened);
  // A turn still running from an earlier visit is taken over (once): its
  // live events, Stop and `done` land here.
  const [adopted, setAdopted] = useState<string | null>(null);
  if (adopted === null && history.kind === 'local' && turn.turnId === null) {
    const running = history.turns.find((stored) => stored.state === 'running');
    if (running !== undefined) {
      setAdopted(running.turn_id);
      setPrompts([running.prompt]);
      setPromptImages([running.images ?? []]);
      turn.adopt(running.turn_id, running.events);
    }
  }
  useFollowResumes(history, turn.watch);
  // The activity feed learns which folder and thread this turn belongs to (events carry only the turn).
  const liveTurnId = turn.turnId;
  useEffect(() => {
    if (liveTurnId === null) return;
    useActivityFeed.getState().registerTurn(liveTurnId, { workspaceId: workspace.id, workspaceName: workspace.name, conversationId });
  }, [liveTurnId, workspace.id, workspace.name, conversationId]);
  const shown = new Set([...turn.earlier.map((entry) => entry.turnId), ...(turn.turnId === null ? [] : [turn.turnId])]);

  // The URL's thread is the conversation (adjusted during render, once per mount).
  const [applied, setApplied] = useState(false);
  if (!applied) {
    setApplied(true);
    if (conversationId !== '') raw.selectConversation(conversationId);
  }

  const newThread = (): void => void navigate({ to: '/workspaces/$workspaceId', params: { workspaceId: workspace.id }, search: {} });
  const selection = threadAware(raw, newThread);

  const onStarted = (id: string, prompt: string, images: SentImages['shown']): void => {
    setPrompts((current) => [...current, prompt]);
    setPromptImages((current) => [...current, images]);
    const known = readThreads(workspace.id).find((thread) => thread.id === id);
    recordThread(workspace.id, { id, title: known?.title ?? prompt, updatedAt: Date.now(), ...(known?.named === true ? { named: true } : {}) });
    void queryClient.invalidateQueries({ queryKey: threadsQueryKey(workspace.id) });
    if (id !== conversationId) onAdopt(id);
  };
  const { canSend, sendError, send, prewarm } = useSendPrompt(workspace, projectId, raw, turn, onStarted);
  const done = turn.view.done;
  useThreadName(workspace.id, projectId, conversationId, done);
  const changeSets = changeSetsOf(history, shown, turn, prompts);
  const localTurns = history.kind === 'local' ? history.turns : undefined;
  const recordedPlans = useMemo(() => recordedPlansOf(localTurns), [localTurns]);
  // `/undo` acts on the last turn, as before: only when it changed files.
  const undoTurnId = done !== undefined && done.changedFiles > 0 ? turn.turnId : null;
  const commands = useSessionCommands(selection, turn, undoTurnId !== null, handed.planMode);

  const run = (command: WorkspaceCommandId): void => {
    if ((command === 'clear' || command === 'new') && !turn.busy) {
      setPrompts([]);
      setPromptImages([]);
    }
    commands.run(command);
  };
  useShellRegistration(workspace.id, newThread, run);

  // Where to come back to after a restart.
  useEffect(() => lastLocation.write({ workspaceId: workspace.id, conversationId }), [workspace.id, conversationId]);

  // Re-binding re-keys the session (see `Session`): the new project's agents, a fresh turn.
  const rebind = useMutation({
    mutationFn: (next: ProjectId) => ipc.bindProject(workspace.id, next),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: LIST_KEY }),
  });

  const createAgent = (): void => {
    // The agent editor creates in the app's selected project: make it the bound one first.
    const bound = projects.find((p) => sameId(p.id, projectId));
    if (bound !== undefined) selectProject(String(bound.id), bound.name);
    void navigate({ to: '/agents/create' });
  };

  const answer = (requestId: string, decision: ApprovalDecision, feedback?: string): void => {
    const request = turn.view.approvals.find((a) => a.request_id === requestId);
    const title = request?.title ?? (turn.view.planProposal?.request_id === requestId ? t('workspace.plan.decidedTitle', 'Plan') : undefined);
    if (title !== undefined) setDecided((current) => [...current, { requestId, title, decision }]);
    // The activity feed (island) stops waiting on it too: nothing else closes an approval but its turn ending.
    useActivityFeed.getState().answerApproval(requestId);
    void (feedback === undefined ? turn.answer(requestId, decision) : turn.answer(requestId, decision, feedback));
  };

  return {
    raw,
    selection,
    turn,
    commands,
    run,
    prompts,
    promptImages,
    decided,
    answer,
    plan: threadPlan(recordedPlans, shown, turn),
    undoTurnId,
    history,
    shown,
    changeSets,
    projects,
    rebind,
    createAgent,
    first,
    handedChoices: handed.choices,
    canSend,
    sendError,
    send,
    prewarm,
  };
}
