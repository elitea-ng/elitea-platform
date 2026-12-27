import { router } from 'expo-router';
import { useState, type ReactNode } from 'react';
import { Pressable, StyleSheet, View } from 'react-native';

import type { GuardrailNotice } from '@/api/queries/guardrailNotices';
import { restorePreparedTurn, TurnInputError } from '@/api/queries/sendMessage';
import { AttachmentStrip } from '@/features/chat/attachments/AttachmentStrip';
import { MessageBubble, OWN_LABEL } from '@/features/chat/MessageBubble';
import type { ChatAttachment, ChatMessage } from '@/features/chat/messageModel';
import { MESSAGE_CLASS, sideTalkLabel, type MessageClass } from '@elitea/client-core/conversation';
import { useDesign } from '@/design/DesignProvider';
import type { BlockedNotice } from '@elitea/client-core/stream';

import { BlockedNoticeList } from '@/features/chat/BlockedNoticeRows';
import { noticesExplainFailure } from '@/features/chat/blockedNotice';
import { useStoredBlockedNotices } from '@/features/chat/useStoredBlockedNotices';
import { BLOCKED_STOPPED, noticeText } from '@/features/chat/guardrailNotice';
import { TURN_TAKING_COPY } from '@/features/chat/turnTakingCopy';
import { TEAM_COPY } from '@/features/localWork/teamCopy';
import { ThinkingDots } from '@/features/chat/ThinkingDots';
import { DelegationNoticeCards } from '@/features/chat/DelegationNoticeCards';
import { ToolActivity } from '@/features/chat/ToolCalls';
import { LiveAnswerSources, StoredAnswerSources } from '@/features/chat/AnswerSources';
import { SkippedCapabilitiesNotice } from '@/features/chat/SkippedCapabilitiesNotice';
import { skippedForAnswer } from '@/features/chat/skippedNotice';
import { subAgentSteps } from '@/features/chat/subAgentLanes';
import type { ToolStep } from '@/features/chat/toolActivity';
import type { LiveTurn } from '@/features/chat/turnController';
import type { SendExtras } from '@/features/chat/useTurn';
import { Markdown } from '@/features/markdown/Markdown';
import { outboxDrainer } from '@/sync/appOutbox';
import { outboxStatus, type OutboxItem } from '@/sync/outbox';
import { Button, Icon, Text } from '@/ui';
import type { ObjectId } from '@/api/ids';

/**
 * The rows of a conversation (docs/design-system.md §4.6, screens.md §4), shared by the thread
 * (`/c/[id]`) and its development preview (`/design-chat`), so the preview draws what users see.
 */

/** "Research · 9:41": who answered and when (the time in the device's own format). */
export function messageMeta(author: string | null, createdAt: number | null, now: number = Date.now()): string | null {
  if (author === null && createdAt === null) return null;
  if (createdAt === null) return author;
  const at = new Date(createdAt);
  const sameDay = new Date(now).toDateString() === at.toDateString();
  const time = sameDay
    ? at.toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit' })
    : at.toLocaleDateString(undefined, { month: 'short', day: 'numeric' });
  return author ? `${author} · ${time}` : time;
}

/**
 * The author line of an answer (ADR-0050 decisions 6 and 7e): the persona's
 * role after the name, and "temporary" for an ephemeral sub-agent or "woke
 * up" for a heartbeat, as the web caption shows them.
 */
export function answerAuthorLine(author: string | null, role: string | null | undefined, messageClass: MessageClass | undefined): string | null {
  const marker = messageClass === MESSAGE_CLASS.Ephemeral ? 'temporary' : messageClass === MESSAGE_CLASS.Heartbeat ? 'woke up' : null;
  const parts = [author, role ?? null, marker].filter((part): part is string => part !== null && part !== '');
  return parts.length === 0 ? null : parts.join(' · ');
}

/** A row of text buttons under a bubble (Retry, Dismiss, Send again). */
function RowActions({ actions }: { actions: { label: string; onPress: () => void }[] }) {
  if (actions.length === 0) return null;
  return (
    <View style={styles.actions}>
      {actions.map((a) => (
        <Button key={a.label} title={a.label} variant="tonal" size="small" onPress={a.onPress} />
      ))}
    </View>
  );
}

export function PersistedMessage({
  message,
  tools,
  onOpenTool,
  highlight,
  opening,
  onOpenFile,
  onActions,
  avatar,
  actions,
  projectId = null,
  showNotices = false,
  online = true,
}: {
  message: ChatMessage;
  onActions: () => void;
  highlight: { people: string[]; agents: string[] };
  opening: string | null;
  onOpenFile: ((attachment: ChatAttachment) => void) | null;
  tools: readonly ToolStep[];
  onOpenTool: (step: ToolStep) => void;
  /** The answering agent's avatar (answers only). */
  avatar?: ReactNode;
  /** The answer's action row (finished answers only). */
  actions?: ReactNode;
  /** The project, for a stored failed answer's notices read (ADR-0058 E6.6). */
  projectId?: ObjectId | null;
  /** Show a stored failed answer's blocked notices here (false for the turn just watched: its own row shows them). */
  showNotices?: boolean;
  /** Online: a stored answer's Inventory citations may be read (#4016). */
  online?: boolean;
}) {
  // The turn just watched reads nothing here: its own row shows its notices.
  const stored = useStoredBlockedNotices(showNotices ? projectId : null, message);
  const notices = showNotices ? stored : [];
  // The short line only when a notice shown here says why the answer failed.
  const explained = message.error !== null && notices.length > 0 && noticesExplainFailure(message.failure?.notice, notices, message.failure?.code);
  const status = message.isStreaming
    ? 'Still generating…'
    : message.hasUnsupportedItems
      ? 'Part of this message can only be viewed in the web app.'
      : null;
  const answer = message.role === 'assistant';
  // #4044: what the turn could not serve, once the answer is written (a left-out tool only when it was called).
  const skipped = skippedForAnswer(answer && !message.isStreaming ? message.skippedCapabilities : undefined, tools);
  const settledAnswer = answer && !message.isStreaming && message.text !== '';
  return (
    <MessageBubble
      role={message.role}
      mine={message.mine}
      author={message.author}
      meta={messageMeta(answer ? answerAuthorLine(message.author, message.authorRole, message.messageClass) : (message.author ?? OWN_LABEL), message.createdAt)}
      avatar={answer ? avatar : undefined}
      status={status}
      error={explained ? BLOCKED_STOPPED : message.error}
      highlight={message.role === 'user' ? highlight : null}
      onActions={message.text.trim() !== '' || answer ? onActions : null}
      actions={answer && !message.isStreaming ? actions : undefined}
      footer={
        message.attachments.length > 0 || tools.length > 0 || (message.delegationNotices?.length ?? 0) > 0 || message.ranOutsideSandbox || message.fullAuto || message.projectInstructions || notices.length > 0 || skipped.items.length > 0 || settledAnswer ? (
          <>
            <BlockedNoticeList notices={notices} cap={message.failure?.cap ?? null} />
            {message.ranOutsideSandbox ? <OutsideSandboxMarker /> : null}
            {message.fullAuto ? <FullAutoMarker /> : null}
            {message.projectInstructions ? <ProjectInstructionsMarker {...message.projectInstructions} /> : null}
            <AttachmentStrip attachments={message.attachments} mine={message.mine} opening={opening} onOpen={onOpenFile} />
            {tools.length > 0 ? <ToolActivity steps={tools} onOpen={onOpenTool} /> : null}
            <DelegationNoticeCards notices={message.delegationNotices ?? []} />
            <SkippedCapabilitiesNotice skipped={skipped} />
            {settledAnswer ? <StoredAnswerSources text={message.text} steps={tools} projectId={projectId} online={online} /> : null}
          </>
        ) : null
      }>
      {answer && message.text !== '' ? <Markdown value={message.text} /> : message.text}
    </MessageBubble>
  );
}

/**
 * ADR-0061 decision 5i: the answer ran commands outside the OS sandbox, in a folder its owner
 * trusts. Shown on the flagged answer only; nothing while the field is absent.
 */
export function OutsideSandboxMarker() {
  return (
    <View style={styles.sandbox} accessible accessibilityRole="text" accessibilityLabel={TEAM_COPY.ranOutsideSandboxLabel} testID="ran-outside-sandbox">
      <Icon name="warning" size={14} tone="warning" />
      <Text variant="footnote" tone="secondary">
        {TEAM_COPY.ranOutsideSandbox}
      </Text>
    </View>
  );
}

/**
 * The ADR-0061 amendment of 2026-11-26 (#3079): the answer ran in Full auto, the agent answering
 * every approval for its owner. Shown on the flagged answer only.
 */
export function FullAutoMarker() {
  return (
    <View style={styles.sandbox} accessible accessibilityRole="text" accessibilityLabel={TEAM_COPY.fullAutoLabel} testID="ran-in-full-auto">
      <Icon name="warning" size={14} tone="danger" />
      <Text variant="footnote" tone="danger">
        {TEAM_COPY.fullAuto}
      </Text>
    </View>
  );
}

/**
 * Issue 3130: whether the answer's Local work turn applied its folder's AGENTS.md (the desktop
 * thread's "Respect AGENTS.md"). Read-only: the switch is the desktop's.
 */
export function ProjectInstructionsMarker({ applied, files }: { applied: boolean; files: readonly string[] }) {
  return (
    <View style={styles.sandbox} accessible accessibilityRole="text" accessibilityLabel={TEAM_COPY.agentsMdLabel(applied, files)} testID="project-instructions">
      <Text variant="footnote" tone="secondary">
        {applied ? TEAM_COPY.agentsMdApplied : TEAM_COPY.agentsMdIgnored}
      </Text>
    </View>
  );
}

/** What a refused outbox item carried besides its text (kept on "Send again"). */
function extrasOf(item: OutboxItem): SendExtras {
  try {
    const { mentions, attachments, addressedTo } = restorePreparedTurn(item.bodyJson, item).request;
    // Refused for an addressee that left: sent again, the floor decides instead.
    return { mentions, attachments, addressedTo: item.lastError === 'addressee_not_in_conversation' ? null : addressedTo };
  } catch (error) {
    if (error instanceof TurnInputError) return {};
    throw error;
  }
}

/**
 * A platform line (ADR-0050 decision 7e: a loop guard, a hand-off): centred, muted, no avatar and
 * no bubble.
 */
export function SystemLine({ message }: { message: ChatMessage }) {
  return (
    <View style={styles.system} accessible accessibilityRole="text" testID="system-line">
      <Text variant="footnote" tone="secondary" style={styles.systemText}>
        {message.text}
      </Text>
    </View>
  );
}

/**
 * What the controls did to the turn just watched, under the answer: the blocked notices
 * (ADR-0058 decision 10: the kind, the stage, the reference; never the entry, the detector or
 * the labels), then one muted line per redaction or warning (issue 2012).
 */
export function GuardrailNoticeRows({
  notices,
  blocked = [],
  cap = null,
}: {
  /** Redactions and warnings (`nonRefusalNotices`): a refusal is a blocked notice. */
  notices: readonly GuardrailNotice[];
  blocked?: readonly BlockedNotice[];
  /** The run cap of a CAP_REACHED failure, named on the cap stop notice. */
  cap?: string | null;
}) {
  return (
    <View style={styles.notices} testID="guardrail-notices">
      <BlockedNoticeList notices={blocked} cap={cap} />
      {notices.map((notice) => (
        <View key={`${notice.stage}:${notice.guardrail}:${notice.detector}:${notice.kind}`} style={styles.notice} accessible accessibilityRole="alert" testID={`guardrail-notice-${notice.kind}`}>
          <Text variant="footnote" tone="secondary">
            {noticeText(notice)}
          </Text>
        </View>
      ))}
    </View>
  );
}

/**
 * A run of agent-to-agent messages (decision 7e) folded into one "Side conversation (n)" row; a
 * tap opens it into compact "A → B" rows, each with its text.
 */
export function SideTalkRow({ messages, nameOf }: { messages: readonly ChatMessage[]; nameOf: (participantId: ObjectId) => string | null }) {
  const { colors, radius } = useDesign();
  const [open, setOpen] = useState(false);
  return (
    <View style={styles.side}>
      <Pressable
        accessibilityRole="button"
        accessibilityState={{ expanded: open }}
        accessibilityHint={TURN_TAKING_COPY.sideConversationHint(open)}
        onPress={() => setOpen((v) => !v)}
        style={[styles.sideHeader, { backgroundColor: colors.surfaceSunken, borderRadius: radius.md }]}>
        <Icon name={open ? 'chevronDown' : 'chevronRight'} size={12} tone="secondary" weight="semibold" />
        <Text variant="footnote" tone="secondary" emphasized>
          {TURN_TAKING_COPY.sideConversation(messages.length)}
        </Text>
      </Pressable>
      {open
        ? messages.map((m) => (
            <View key={m.key} style={[styles.sideRow, { borderStartColor: colors.separatorStrong }]} testID="side-talk-row">
              <Text variant="caption" tone="secondary" emphasized numberOfLines={1}>
                {sideTalkLabel(m.author ?? '', (m.addressedTo ?? []).map((id) => nameOf(id) ?? ''))}
              </Text>
              <Text variant="footnote" numberOfLines={6}>
                {m.text}
              </Text>
            </View>
          ))
        : null}
    </View>
  );
}

/** A message waiting in the offline outbox (queued, sending, or refused). */
export function QueuedMessage({
  item,
  onSendAgain,
}: {
  item: OutboxItem;
  onSendAgain: (text: string, extras?: SendExtras) => Promise<string | null>;
}) {
  const status = outboxStatus(item);
  const actions =
    item.state === 'failed'
      ? [
          // A new message with a new question_id; the refused one is dropped
          // only once the new one is accepted, so a failed resend loses nothing.
          {
            label: 'Send again',
            onPress: () =>
              void onSendAgain(item.userText, extrasOf(item)).then((problem) => {
                if (problem === null) return outboxDrainer.remove(item.questionId);
              }),
          },
          { label: 'Delete', onPress: () => void outboxDrainer.remove(item.questionId) },
        ]
      : item.state === 'queued'
        ? [
            { label: 'Retry now', onPress: () => void outboxDrainer.retryNow(item.questionId) },
            { label: 'Delete', onPress: () => void outboxDrainer.remove(item.questionId) },
          ]
        : [];
  return (
    <MessageBubble
      role="user"
      status={status.error ? null : status.text}
      error={status.error ? status.text : null}
      actions={<RowActions actions={actions} />}>
      {item.userText}
    </MessageBubble>
  );
}

/** The answer being written now: the thinking state, the streaming text with its caret, or why it stopped. */
export function LiveReply({
  live,
  author,
  avatar,
  onRetry,
  onReconnect,
  onDismiss,
  onOpenTool,
  usageAvailable,
  noticeExplains = false,
  activity = null,
}: {
  live: LiveTurn;
  author: string | null;
  avatar?: ReactNode;
  /** Null: a failed turn is not retried from here (the thread cannot take a message now). */
  onRetry: (() => void) | null;
  onReconnect: () => void;
  onDismiss: () => void;
  onOpenTool: (step: ToolStep) => void;
  /** Settings has a usage card (client contract 1.3). Older servers refuse on budget too, but have no usage to show. */
  usageAvailable: boolean;
  /** A control refused the turn and its blocked notice (under the answer) says why, so the failure line is short. */
  noticeExplains?: boolean;
  /**
   * What the answering agent does now (ADR-0061 decision 4c, client-core `activityLabel` from
   * the stream's `agent_state.activity`): "Running jira_get_issue", "Waiting for you". Text, so
   * it shows under reduced motion and data saver too, next to the avatar's still.
   */
  activity?: string | null;
}) {
  const { turn } = live;
  const waiting = turn.phase === 'sending' || (turn.phase === 'streaming' && turn.content === '');
  const status =
    turn.status ??
    (turn.stopped
      ? 'Stopped.'
      : turn.phase === 'paused'
        ? turn.pause
          ? 'Waiting for you.'
          : 'Paused. Continue it in the web app.'
        : turn.phase === 'sending'
          ? 'Sending…'
          : waiting
            ? 'Thinking…'
            : live.streamStatus === 'retrying'
              ? 'Reconnecting…'
              : null);
  const actions = [
    live.canReconnect ? { label: 'Reconnect', onPress: onReconnect } : null,
    turn.phase === 'failed' && turn.error?.retryable && onRetry ? { label: 'Retry', onPress: onRetry } : null,
    turn.phase === 'failed' && turn.error?.budget && usageAvailable ? { label: 'View usage', onPress: () => router.dismissTo('/settings') } : null,
    turn.phase === 'failed' ? { label: 'Dismiss', onPress: onDismiss } : null,
  ].filter((a): a is { label: string; onPress: () => void } => a !== null);
  const streaming = turn.phase === 'streaming' && turn.content !== '';
  // The notice and the sources follow a finished answer (a stopped one too), as on web.
  const settled = turn.phase === 'done' || turn.phase === 'paused';
  return (
    <MessageBubble
      role="assistant"
      author={author}
      meta={activity ? (author ? `${author} · ${activity}` : activity) : author}
      avatar={avatar}
      status={status}
      error={turn.phase === 'failed' ? (noticeExplains ? BLOCKED_STOPPED : (turn.error?.message ?? null)) : null}
      supportRef={turn.phase === 'failed' ? (turn.error?.supportRef ?? null) : null}
      actions={<RowActions actions={actions} />}
      footer={
        <>
          <ToolActivity steps={[...turn.tools, ...subAgentSteps(turn.subAgents, turn.phase !== 'streaming' && turn.phase !== 'sending')]} streaming={turn.phase === 'streaming'} onOpen={onOpenTool} />
          <DelegationNoticeCards notices={turn.delegationNotices} />
          {settled ? <SkippedCapabilitiesNotice skipped={skippedForAnswer(turn.skipped, turn.tools)} /> : null}
          {settled && turn.content !== '' ? <LiveAnswerSources text={turn.content} steps={turn.tools} /> : null}
        </>
      }>
      {turn.content !== '' ? <Markdown value={turn.content} streaming={turn.phase === 'streaming'} caret={streaming} /> : waiting && !turn.stopped ? <ThinkingDots /> : ''}
    </MessageBubble>
  );
}

const styles = StyleSheet.create({
  actions: { flexDirection: 'row', flexWrap: 'wrap', gap: 8 },
  notices: { alignSelf: 'stretch', gap: 4, paddingStart: 40, paddingEnd: 12, paddingVertical: 4 },
  notice: { paddingVertical: 2 },
  system: { alignSelf: 'center', maxWidth: '85%', paddingVertical: 6, paddingHorizontal: 12 },
  systemText: { textAlign: 'center' },
  side: { alignSelf: 'stretch', gap: 6, paddingStart: 40, paddingVertical: 4 },
  sideHeader: { alignSelf: 'flex-start', flexDirection: 'row', alignItems: 'center', gap: 6, minHeight: 32, paddingHorizontal: 10 },
  sideRow: { gap: 2, paddingStart: 10, borderStartWidth: 2 },
  sandbox: { flexDirection: 'row', alignItems: 'center', gap: 4, paddingVertical: 2 },
});
