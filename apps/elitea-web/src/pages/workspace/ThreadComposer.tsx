/**
 * The bottom of a thread: the notice for a thread that is away, the errors,
 * and the composer. Where a message goes depends on where the thread runs:
 *
 * - here: the local agent loop (`session.send`), with Act | Plan | Bypass | Full auto
 *   (`useComposerModes`, Bypass kept per folder, Full auto this thread only; Plan wins), "Run to completion"
 *   (on by default, kept per folder) and the agent·version picker;
 * - `cloud`: the SERVER conversation (`useCloudChat`: the chat's own execution
 *   route and stream). The conversation's own agent answers, so the picker is
 *   shown disabled and there is no plan mode;
 * - `returning`: read-only, with its notice.
 *
 * The footer holds only attach, the mode, "To:" and "To completion" (#3145); the thread's settings are in its
 * Participants tab under "Thread settings" (`ThreadSettings`, rendered there from here so they keep this state):
 * where it works and runs, the sandbox, the sub-agents, the step limit, each agent's model and the meters.
 * The context ring (`UsageChip`, lazy: the
 * share of the window in use; its tooltip the latest turn's tokens, the
 * thread's, a cost only from the catalogue's price, #1227); a click opens what
 * fills the context, the inspector's Context tab (`ContextPanel`); `/compact`
 * marks the next send. The host summarizes a thread left idle in the
 * background unless its composer holds unsent text (`useIdleHold`); a notice
 * says when it did (`useIdleCompacted`).
 * Beside it the language-server icon (`LspChip`, lazy, #1236): the servers
 * behind the edits' diagnostics; and the index icon (`IndexStatusIcon`): the folder's index state, a click opens the
 * Index tab. The step limit
 * (`StepLimitMenu`): the model steps each run here may take (`/steps`
 * sets the same).
 * `/retry` sends the last message again and `/steps` shows or sets the
 * folder's step limit (`useRetryAndSteps`).
 * A new thread of a git folder chooses where it works (`WorkInChip`, `useWorkIn`): the folder, or a new task worktree
 * that its first send makes and moves to.
 * And each agent's model (`agentModels`, #3145): every send carries the agents' choices (`agent_models`); `/model`
 * opens the lead's (else the composer's agent's) chip in Thread settings and `/model <name>` sets a listed one for it
 * (an unknown name or a catalogue still loading is said above the composer and sets nothing).
 *
 * A pipeline (#1239 A3) never runs here: when it is the pick, a send runs it
 * in the cloud and opens its chat (`useRunInCloud`; no plan mode, images or
 * model chip); a start the host refuses with `pipeline_unsupported` offers
 * the same for that prompt (`RunInCloudNotice`).
 *
 * While a local turn runs, a send steers it (`useSteering`): the text waits for the agent's next safe point
 * (`SteeringQueue`, at the top of the composer, with Send now, Edit and Remove), and what the turn did not take goes
 * as the next turn. When that next turn does not start, the texts go back into the composer with "Send again"
 * (`unsent`). Esc Esc stops a running turn, as the composer's Stop does (`useDoubleEscape`).
 */
import { lazy, Suspense, useEffect, useMemo, useState } from 'react';
import { createPortal } from 'react-dom';

import { useNavigate } from '@tanstack/react-router';

import { RunToCompletionControl } from '@/features/unattended';
import { composer, replayView, type WorkspaceTurn } from '@/features/workspace';
import { FolderIndexOpener, IndexStatusIcon } from '@/features/workspace-index';
import type { CustomCommand, WorkspaceIpc } from '@/shared/desktop/workspaceIpc';
import { t } from '@/shared/i18n';
import { useDoubleEscape } from '@/shared/lib/useDoubleEscape';
import { chatRoute } from '@/shared/lib/chatAddress';
import { useDesktopLayout } from '@/widgets/desktop-shell';

import { BypassControls } from './BypassControls';
import { FullAutoControls } from './FullAutoControls';
import { isContinuedRecord } from './chainSlots';
import { contextBreakdown, threadMeter } from './contextBreakdown';
import { IdleCompactedNotice } from './CompactNotices';
import { AgentChip, RunLocationControl, WorkInChip } from './ComposerControls';
import { HandoffBanner } from './HandoffControls';
import { CloudLeadNotice } from './CloudLeadNotice';
import { RunInCloudNotice } from './RunInCloudNotice';
import { TeamThreadNotice } from './TeamThreadNotice';
import { ExchangeStrip, exchangeOf } from './ExchangeStrip';
import { useComposerTeam } from './WorkspaceToChip';
import { firstError, SessionNotices } from './sessionParts';
import { useProjectSkills, type ComposerSkill } from './useAgentSkills';
import type { CloudChat } from './useCloudChat';
import { useCustomCommands } from './useCustomCommands';
import { pipelineComposerBinding, useComposerPipeline, type ComposerPipeline } from './useRunInCloud';
import type { ThreadHandoff } from './useThreadHandoff';
import type { ThreadSession } from './useThreadSession';
import { useRetryAndSteps, type SentMessage } from './useRetryAndSteps';
import { useComposerModes, type RunToCompletionBinding } from './useComposerModes';
import { useIdleCompacted } from './useIdleCompacted';
import { useIdleHold } from './useIdleHold';
import { useSteering, type Steering } from './useSteering';
import { useThreadSkillPins } from './useThreadSkillPins';
import type { AgentModels } from './agentModels';
import { ThreadSettings } from './ThreadSettings';
import { defaultModelAgent, modelAgents, useModelCommands } from './useThreadModels';
import { useWorkIn } from './useWorkIn';
import { selectionSeed } from './useAgentSelection';
import { useFirstSend } from './useFirstSend';
import { prefetchStepLimit } from './StepLimitMenu';
import { skillPicks, WorkspaceComposer, type WorkspaceComposerProps } from './WorkspaceComposer';
import type { ProjectId } from '@elitea/client-core/ids';

const UsageChip = lazy(() => import('./UsageChip'));
const LspChip = lazy(() => import('./LspChip'));

export interface ThreadComposerProps {
  ipc: WorkspaceIpc;
  workspaceId: string;
  /** The folder's project: the model chip offers its chat models, and the "/" menu its own skills too. */
  projectId: ProjectId;
  conversationId: string;
  session: ThreadSession;
  turn: WorkspaceTurn;
  handoff: ThreadHandoff;
  cloud: CloudChat;
  skills: readonly ComposerSkill[];
  /** The folder is its repository's top (not a task worktree): a new thread may work in a new worktree. */
  canBranch: boolean;
  /** The model chosen for each agent of the thread (`agentModels`, shared with the Participants tab). */
  models: AgentModels;
  /** Where the Participants tab shows "Thread settings"; `null` while the tab is not on screen. */
  settingsHost: HTMLElement | null;
}

/** What differs when the thread's messages go to the cloud copy. */
function cloudBinding(cloud: CloudChat): Pick<WorkspaceComposerProps, 'canSend' | 'busy' | 'onSend' | 'onStop' | 'placeholder' | 'showMode'> {
  return {
    canSend: cloud.canSend,
    busy: cloud.streaming,
    onSend: (prompt) => cloud.send(prompt),
    onStop: cloud.stop,
    placeholder: t('workspace.cloud.placeholder', 'Message the cloud copy…'),
    showMode: false,
  };
}

type SendBinding = Partial<Pick<WorkspaceComposerProps, 'placeholder' | 'showMode' | 'acceptImages' | 'onSteer' | 'queue' | 'unsent'>> & Pick<WorkspaceComposerProps, 'canSend' | 'busy' | 'onSend' | 'onStop'>;

/**
 * Where a message goes: the cloud copy, else the pipeline's cloud run (gated on that run alone, never on the local
 * session: nothing runs here), else the local agent loop.
 */
function sendBinding(cloudMode: boolean, cloud: CloudChat, pipeline: ComposerPipeline, here: SendBinding): SendBinding {
  if (cloudMode) return cloudBinding(cloud);
  return pipeline.pipeline ? pipelineComposerBinding(pipeline.run) : here;
}

type Usage = WorkspaceTurn['view']['usage'];

/**
 * The thread's last recorded message (thread history), for `/retry` before anything was sent here. The history keeps
 * the prompt as typed: its skill or custom command is read from it again, as a send does. A turn that the host
 * continued by itself (an unattended chain) holds the host's prompt, not the person's: it is skipped.
 */
export function recordedPrompt(history: ThreadSession['history'], commands: readonly CustomCommand[], skills: readonly ComposerSkill[]): SentMessage | null {
  if (history.kind !== 'local') return null;
  const stored = history.turns.findLast((entry) => !isContinuedRecord(entry.events));
  if (stored === undefined) return null;
  const { command, skill } = composer.invokedPick(stored.prompt, commands, skills);
  return { prompt: stored.prompt, mentions: stored.mentions, skills: skillPicks(skill), command: command ?? undefined };
}

/** Each recorded turn's usage (thread history), replayed once per history, not per render. */
function recordedUsages(history: ThreadSession['history']): { turnId: string; usage: Usage }[] {
  return history.kind === 'local' ? history.turns.map((stored) => ({ turnId: stored.turn_id, usage: replayView(stored.events).usage })) : [];
}

/** The usage of the thread's turns that reported any, oldest first: the recorded ones not shown live, then this visit's. */
function turnUsages(turn: WorkspaceTurn, recorded: readonly { turnId: string; usage: Usage }[]): NonNullable<Usage>[] {
  const live = new Set(turn.earlier.map((earlier) => earlier.turnId));
  if (turn.turnId !== null) live.add(turn.turnId);
  const earlier = recorded.filter((entry) => !live.has(entry.turnId)).map((entry) => entry.usage);
  return [...earlier, ...turn.earlier.map((entry) => entry.view.usage), turn.view.usage].filter((usage): usage is NonNullable<Usage> => usage !== undefined);
}

const NO_USAGE: NonNullable<Usage>[] = [];

/** The queue (and its refusals) always; while a local turn runs, Send steers it; after it, the texts that did not start a turn. */
function steeringProps(steering: Steering, agent: { readonly name: string } | undefined): Pick<WorkspaceComposerProps, 'onSteer' | 'queue' | 'unsent'> {
  // A message of several agents: the queued messages name the agent that reads them (ADR-0061 decision 2c).
  const queue = agent === undefined ? steering : { ...steering, agentName: agent.name };
  if (steering.active) return { onSteer: steering.steer, queue };
  return steering.unsent === null ? { queue } : { queue, unsent: steering.unsent };
}

/** The local session can start a turn, or the running turn takes a steering message; never while the thread is away. */
const canSendHere = (session: ThreadSession, steering: Steering, offLaptop: boolean): boolean => (session.canSend || steering.active) && !offLaptop;

interface ComposerMetersProps {
  usages: NonNullable<Usage>[];
  projectId: ProjectId;
  workspaceId: string;
  /** A local thread: the folder's language servers show (not for the cloud copy). */
  local: boolean;
  /** The share of the model's window in use, once the host measured it. */
  contextPercent: number | undefined;
}

/** The share of the window the thread's latest call used; none for the cloud copy or before the host measured it. */
function contextPercentOf(cloudMode: boolean, turn: WorkspaceTurn, history: ThreadSession['history']): number | undefined {
  const meter = cloudMode ? undefined : threadMeter(turn, history);
  return meter === undefined ? undefined : contextBreakdown(meter).percent;
}

/** Nothing was sent in this local thread yet: its first message shows at once (#3127). */
const isFresh = (conversationId: string, local: boolean, session: ThreadSession, turn: WorkspaceTurn): boolean =>
  local && conversationId === '' && session.prompts.length === 0 && turn.turnId === null;

/** While a first message is shown and not yet sent, no other message goes and "Work in" stays as it was sent. */
const firstGate = (bound: SendBinding, holding: boolean): { canSend: boolean; locked: boolean } => ({ canSend: bound.canSend && !holding, locked: bound.busy || holding });

/** "Work in" is a new local thread's choice, in a folder that is its repository's top. */
const offersWorkIn = (canBranch: boolean, local: boolean, conversationId: string): boolean => canBranch && local && conversationId === '';

const openContextTab = (): void => useDesktopLayout.getState().showInspector('context');
const openIndexTab = (): void => useDesktopLayout.getState().showInspector('index');

/** The footer's language-server icon and the context ring (both lazy); the ring once a model call reported usage. */
function ComposerMeters({ usages, projectId, workspaceId, local, contextPercent }: ComposerMetersProps): React.JSX.Element | null {
  if (usages.length === 0 && !local) return null;
  return (
    <Suspense fallback={null}>
      {local ? <LspChip workspaceId={workspaceId} /> : null}
      {local ? <IndexStatusIcon workspaceId={workspaceId} onOpen={openIndexTab} /> : null}
      {usages.length === 0 ? null : <UsageChip turns={usages} projectId={projectId} contextPercent={contextPercent} onOpenContext={openContextTab} />}
    </Suspense>
  );
}

/**
 * What the "/" menu offers besides the host commands: the custom commands and the project's own skills (after the
 * agent's), both the local host's only (`local`: none for the cloud copy). The project's skills are read once the
 * composer got focus (which also prewarms the send) or `/help` is open (`helpOpen`), which lists them too.
 */
function useSlashSources(ipc: WorkspaceIpc, workspaceId: string, projectId: ProjectId, local: boolean, skills: readonly ComposerSkill[], prewarm: () => void, helpOpen: boolean) {
  const customCommands = useCustomCommands(ipc, workspaceId, local);
  const [focused, setFocused] = useState(false);
  const projectSkills = useProjectSkills(projectId, (focused || helpOpen) && local, skills);
  const offered = useMemo(() => [...skills, ...projectSkills], [skills, projectSkills]);
  const onFocus = (): void => {
    setFocused(true);
    // Only the local host reads ahead (not for the cloud copy or a pipeline).
    if (local) prewarm();
  };
  return { customCommands, offered, onFocus };
}

/** The notice of the thread's latest idle compaction, until it is dismissed or a message is sent. */
function useIdleNotice(workspaceId: string, conversationId: string): { shown: boolean; dismiss: () => void } {
  const compacted = useIdleCompacted(workspaceId, conversationId);
  const [dismissed, setDismissed] = useState<string | null>(null);
  const at = compacted?.at ?? null;
  return { shown: at !== null && at !== dismissed, dismiss: () => setDismissed(at) };
}

/** Thread settings › Workspace: "Work in" (a new thread of a repository's top folder) and where the thread runs. */
function WorkspaceSetting({ workIn, locked, handoff, onOpenInChat }: { workIn: ReturnType<typeof useWorkIn>; locked: boolean; handoff: ThreadHandoff; onOpenInChat: (() => void) | undefined }): React.JSX.Element {
  return (
    <>
      {workIn.offered && <WorkInChip value={workIn.value} onChange={workIn.choose} disabled={locked} />}
      <RunLocationControl handoff={handoff} onOpenInChat={onOpenInChat} />
    </>
  );
}

/** "Thread settings" in the Participants tab (`host`), while the tab is on screen. */
function SettingsPortal({ host, children }: { host: HTMLElement | null; children: React.ReactNode }): React.ReactPortal | null {
  return host === null ? null : createPortal(children, host);
}

/** "Run to completion" (ADR-0045) in the footer, or nothing when it does not show (a cloud thread, grants off). */
function runControl(binding: RunToCompletionBinding | undefined, busy: boolean): React.JSX.Element | null {
  return binding === undefined ? null : <RunToCompletionControl {...binding} scope="desktop" disabled={busy} testId="workspace-run-to-completion" />;
}

export function ThreadComposer({ ipc, workspaceId, projectId, conversationId, session, turn, handoff, cloud, skills, canBranch, models, settingsHost }: ThreadComposerProps): React.JSX.Element {
  const navigate = useNavigate();
  const { commands } = session;
  const cloudMode = handoff.status?.executor === 'cloud';
  useEffect(() => {
    if (!cloudMode) prefetchStepLimit(workspaceId);
  }, [cloudMode, workspaceId]);
  const composerPipeline = useComposerPipeline(projectId, session.raw, turn, cloudMode);
  const { pipeline, run: runInCloud, remember, refusedPrompt, turnError } = composerPipeline;
  const local = !cloudMode && !pipeline;
  const team = useComposerTeam(projectId, conversationId, local);
  const agents = useMemo(() => modelAgents(session.raw, team.floor), [session.raw, team.floor]);
  const model = useModelCommands({ workspaceId, projectId, models, agents, target: defaultModelAgent(agents, team.floor, session.raw), local, refusalCode: turn.startErrorCode });
  useEffect(() => {
    commands.modelOpen.current = model.openChip;
  });
  const modes = useComposerModes(workspaceId, local, commands, session.handedChoices);
  const idle = useIdleNotice(workspaceId, conversationId);
  const onDraftChange = useIdleHold(workspaceId, conversationId, local);
  const skillPins = useThreadSkillPins(ipc, workspaceId, projectId, conversationId, local);
  const { customCommands, offered, onFocus } = useSlashSources(ipc, workspaceId, projectId, local, skills, session.prewarm, commands.notice === 'help');
  const sendHere: WorkspaceComposerProps['onSend'] = async (prompt, mentions, picked, command, images) => {
    model.dismissNotice();
    idle.dismiss();
    remember(prompt);
    const sent = await session.send(prompt, modes.choice, mentions, picked, commands.compactNext, model.entries(), command, images);
    if (sent && commands.compactNext) commands.compactSent();
    return sent;
  };
  const steering = useSteering(ipc, turn, (prompt) => sendHere(prompt, [], []));
  const here: SendBinding = {
    canSend: canSendHere(session, steering, handoff.offLaptop),
    busy: turn.busy,
    onSend: sendHere,
    onStop: () => void turn.cancel(),
    ...steeringProps(steering, turn.view.agent),
  };
  const bound = sendBinding(cloudMode, cloud, composerPipeline, here);
  useDoubleEscape(bound.busy, bound.onStop);
  const lastRecorded = useMemo(() => recordedPrompt(session.history, customCommands, offered), [session.history, customCommands, offered]);
  const controls = useRetryAndSteps(workspaceId, commands, session.run, { send: bound.onSend, busy: bound.busy, canSend: bound.canSend }, lastRecorded);
  const workIn = useWorkIn({
    workspaceId,
    offered: offersWorkIn(canBranch, local, conversationId),
    send: controls.remembering(bound.onSend),
    handOver: () => selectionSeed(session.raw, projectId),
    handOverChoices: () => ({ ...modes.choices(), agentModels: models.handed() }),
    onError: commands.showText,
    open: (id) => void navigate({ to: '/workspaces/$workspaceId', params: { workspaceId: id } }),
  });
  // A new thread's first message shows at once, while the thread is prepared (#3127).
  const first = useFirstSend({ workspaceId, slot: session.first, fresh: isFresh(conversationId, local, session, turn), canSend: bound.canSend && !modes.settling, send: workIn.send });
  const gate = firstGate(bound, first.holding);
  const openInChat = conversationId === '' ? undefined : () => void navigate(chatRoute(projectId, conversationId));
  const recorded = useMemo(() => recordedUsages(session.history), [session.history]);
  const usages = cloudMode ? NO_USAGE : turnUsages(turn, recorded);
  const modelNotice = cloudMode ? null : model.notice;
  const agentHint = cloudMode ? t('workspace.cloud.agentHint', 'The cloud copy answers with this thread’s own agent.') : undefined;
  return (
    <>
      <HandoffBanner handoff={handoff} projectId={projectId} />
      <SessionNotices error={modelNotice ?? firstError(turnError, session.sendError, session.rebind.error) ?? cloud.error} commands={commands} customCommands={customCommands} skills={offered} />
      <BypassControls bypass={modes.bypass} active={modes.bypassActive} workspaceId={workspaceId} />
      <FullAutoControls fullAuto={modes.fullAuto} active={modes.mode === 'full_auto'} />
      {local && <IdleCompactedNotice shown={idle.shown} onClose={idle.dismiss} />}
      <CloudLeadNotice projectId={projectId} conversationId={conversationId} local={local} />
      <TeamThreadNotice team={session.selection.team} local={local} conversationId={conversationId} />
      <ExchangeStrip exchange={exchangeOf(turn, team.agents)} ipc={ipc} />
      <RunInCloudNotice cloudOnly={pipeline} refusedPrompt={refusedPrompt} running={runInCloud.running} error={runInCloud.error} onRun={(prompt) => void runInCloud.run(prompt)} />
      <WorkspaceComposer
        ipc={ipc}
        workspaceId={workspaceId}
        conversationId={conversationId}
        readOnly={handoff.offLaptop && !cloudMode}
        acceptImages={!cloudMode}
        planMode={commands.planMode}
        {...modes.switchProps}
        agentPicker={(draft) => <AgentChip selection={session.selection} draft={draft} floor={team.floor} agentRef={commands.agentRef} disabledHint={agentHint} onAddress={team.onAddress} />}
        onModelCommand={model.onModelCommand}
        runToCompletion={runControl(modes.runToCompletion, bound.busy)}
        onPlanModeChange={commands.setPlanMode}
        skills={offered}
        skillPins={skillPins}
        customCommands={customCommands}
        onCommand={controls.onCommand}
        onStepsCommand={controls.onStepsCommand}
        onFocus={onFocus}
        onDraftChange={onDraftChange}
        agents={team.agents}
        {...bound}
        canSend={gate.canSend}
        onSend={first.send}
      />
      <FolderIndexOpener workspaceId={workspaceId} enabled={!cloudMode} />
      <SettingsPortal host={settingsHost}>
          <ThreadSettings
            workspaceId={workspaceId}
            projectId={projectId}
            local={!cloudMode}
            workspace={<WorkspaceSetting workIn={workIn} locked={gate.locked} handoff={handoff} onOpenInChat={openInChat} />}
            agents={agents}
            models={models}
            modelsOffered={local}
            meters={<ComposerMeters usages={usages} projectId={projectId} workspaceId={workspaceId} local={!cloudMode} contextPercent={contextPercentOf(cloudMode, turn, session.history)} />}
            onStepsError={commands.showText}
          />
      </SettingsPortal>
    </>
  );
}
