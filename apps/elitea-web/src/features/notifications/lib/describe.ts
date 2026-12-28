import { chatPath } from '@/shared/lib/chatAddress';
import { t } from '@/shared/i18n';

import type { FullNotificationMeta, NormalizedNotification } from '../api/normalize';
import { mentionSender, mentionTarget } from './mention';
import { parseNotificationMessage, notificationBaseUrl, resolveNotificationHref } from './routes';
import { runFinishedTarget, runFinishedText } from './runFinished';
import { securitySignalPerson, securitySignalTarget } from './securitySignal';
import { signalTypeName } from './signalNames';

export type NotificationSeverity = 'critical' | 'warning' | 'info' | 'success';
export type NotificationKind = 'security' | 'agents' | 'conversations' | 'account' | 'data';

/** Where a row leads: a page of this app (a path, no base) or another page (a full address). */
export type NotificationTarget =
  | { readonly kind: 'app'; readonly path: string }
  | { readonly kind: 'page'; readonly href: string };

export interface NotificationDescription {
  /** What happened, plainly. Never a raw type name. */
  readonly title: string;
  /** The title is the stored sentence of a type this build does not know. */
  readonly titleIsMessage?: true;
  /** One line on where or what it means. */
  readonly detail?: string;
  readonly severity: NotificationSeverity;
  /** The word shown beside the icon, so severity is never colour alone. */
  readonly severityLabel: string;
  readonly kind: NotificationKind;
  readonly target: NotificationTarget | null;
  /** The visible name of the main action ("Open the conversation"). */
  readonly actionLabel?: string;
}

interface Part {
  readonly title: string;
  readonly titleIsMessage?: true;
  readonly detail?: string | undefined;
  readonly severity?: NotificationSeverity;
  readonly severityLabel?: string;
  readonly kind?: NotificationKind;
  readonly target?: NotificationTarget | null;
  readonly actionLabel?: string;
}

type Describer = (n: NormalizedNotification) => Part;

const IN_DESKTOP_APP = import.meta.env.MODE === 'desktop';

function severityWord(severity: NotificationSeverity): string {
  switch (severity) {
    case 'critical':
      return t('notifications.severity.critical', 'Critical');
    case 'warning':
      return t('notifications.severity.attention', 'Needs attention');
    case 'success':
      return t('notifications.severity.done', 'Done');
    case 'info':
      return t('notifications.severity.info', 'Info');
  }
}

function plain(message: string | undefined): string | undefined {
  const text = parseNotificationMessage(message)
    .map((segment) => segment.text)
    .join('')
    .replace(/\s+/g, ' ')
    .trim();
  return text === '' ? undefined : text;
}

/** A readable name for a type this build does not know ("some_new_type" reads "Some new type"). */
export function humanizeType(eventType: string): string {
  const words = eventType.replace(/[_.-]+/g, ' ').trim();
  return words === '' ? t('notifications.row.fallbackTitle', 'Notification') : words.charAt(0).toUpperCase() + words.slice(1);
}

function appTarget(path: string): NotificationTarget {
  return { kind: 'app', path };
}

/** The in-app path of an address the router helpers built (with the origin and base in front), else the address. */
function fromAbsolute(href: string | null): NotificationTarget | null {
  if (href === null) return null;
  const base = notificationBaseUrl();
  return href.startsWith(base) ? appTarget(href.slice(base.length) || '/') : { kind: 'page', href };
}

function resolved(n: NormalizedNotification): NotificationTarget | null {
  return fromAbsolute(resolveNotificationHref(n.eventType, n.meta, n.projectId));
}

const OPEN = {
  conversation: () => t('notifications.action.openConversation', 'Open the conversation'),
  chat: () => t('notifications.action.openChat', 'Open the chat'),
  signal: () => t('notifications.action.openSignal', 'Open the signal'),
  signals: () => t('notifications.action.openSignals', 'Open the signals'),
  thread: () => t('notifications.action.openThread', 'Open the thread'),
  tokens: () => t('notifications.action.openTokens', 'Manage tokens'),
  index: () => t('notifications.action.openIndex', 'Open the index'),
  artifacts: () => t('notifications.action.openArtifacts', 'Open artifacts'),
  project: () => t('notifications.action.openProject', 'Open the project'),
};

function conversationPath(n: NormalizedNotification, conversation: string | undefined, messageId?: string): NotificationTarget | null {
  const meta: FullNotificationMeta | undefined = n.meta;
  if (conversation === undefined || conversation === '') return null;
  const project = meta?.projectId ?? n.projectId;
  const base = chatPath(project, conversation);
  return appTarget(messageId === undefined || messageId === '' ? base : `${base}?message_id=${encodeURIComponent(messageId)}`);
}

function runFinished(n: NormalizedNotification): Part {
  const { title, body } = runFinishedText(n.meta?.outcome);
  const target = runFinishedTarget(n.meta, n.projectId, IN_DESKTOP_APP);
  const outcome = n.meta?.outcome;
  const severity: NotificationSeverity =
    outcome === 'failed' ? 'critical' : outcome === 'refused' || outcome === 'waiting' || outcome === 'limit_reached' ? 'warning' : 'success';
  const base = { title, detail: body, severity, kind: 'agents' as const };
  if (target === null) return { ...base, target: null };
  if (target.kind === 'thread') {
    return { ...base, target: appTarget(`/workspaces?conversation=${encodeURIComponent(target.threadId)}`), actionLabel: OPEN.thread() };
  }
  return { ...base, target: appTarget(chatPath(target.projectId, target.conversationUuid)), actionLabel: OPEN.conversation() };
}

const SIGNAL_SEVERITY: Readonly<Record<string, { readonly severity: NotificationSeverity; readonly label?: () => string }>> = {
  critical: { severity: 'critical' },
  high: { severity: 'warning', label: () => t('notifications.severity.high', 'High') },
  medium: { severity: 'warning', label: () => t('notifications.severity.medium', 'Medium') },
  low: { severity: 'warning', label: () => t('notifications.severity.low', 'Low') },
  info: { severity: 'info' },
};

function signalWhere(n: NormalizedNotification): string {
  const meta = n.meta;
  const where = n.scope === 'project' || meta?.projectId !== undefined
    ? t('notifications.signal.where.project', 'In a project')
    : t('notifications.signal.where.platform', 'On the platform');
  const person = securitySignalPerson(meta);
  return person === null ? where : t('notifications.signal.where.person', '{{where}}, involving {{person}}', { where, person });
}

function moreSignals(target: NotificationTarget | null): Part {
  return {
    title: t('notifications.securitySignal.more.title', 'More security signals'),
    detail: t('notifications.securitySignal.more.body', 'More signals arrived this hour than this route sends.'),
    severity: 'warning',
    kind: 'security',
    target,
    actionLabel: OPEN.signals(),
  };
}

function signalTarget(link: ReturnType<typeof securitySignalTarget>): NotificationTarget | null {
  if (link.kind === 'console') return { kind: 'page', href: link.href };
  return link.kind === 'project' ? appTarget(link.path) : null;
}

function securitySignal(n: NormalizedNotification): Part {
  const meta = n.meta;
  const link = securitySignalTarget(meta);
  const target = signalTarget(link);
  if (meta?.kind === 'more_signals') return moreSignals(target);
  const level = SIGNAL_SEVERITY[meta?.severity ?? ''];
  return {
    title: signalTypeName(meta?.signalType, meta?.category),
    detail: signalWhere(n),
    severity: level?.severity ?? 'warning',
    ...(level?.label === undefined ? {} : { severityLabel: level.label() }),
    kind: 'security',
    target,
    actionLabel: OPEN.signal(),
  };
}

function mention(n: NormalizedNotification): Part {
  const sender = mentionSender(n.meta);
  const link = mentionTarget(n.meta, n.projectId);
  return {
    title: sender === undefined ? t('notifications.mention.anonymous', 'You were mentioned') : t('notifications.mention.bySender', '{{sender}} mentioned you', { sender }),
    detail: t('notifications.mention.where', 'In a conversation'),
    kind: 'conversations',
    target: link === null ? null : appTarget(`${chatPath(link.projectId, link.conversationId)}${link.messageId === undefined ? '' : `?message_id=${encodeURIComponent(link.messageId)}`}`),
    actionLabel: OPEN.chat(),
  };
}

function indexChanged(n: NormalizedNotification): Part {
  const failed = typeof n.meta?.error === 'string' && n.meta.error.trim() !== '';
  const title = failed
    ? t('notifications.index.failed', 'An index failed')
    : n.meta?.reindex === true
      ? t('notifications.index.reindexed', 'An index was refreshed')
      : t('notifications.index.created', 'An index is ready');
  return { title, detail: n.meta?.indexName, severity: failed ? 'critical' : 'success', kind: 'data', target: resolved(n), actionLabel: OPEN.index() };
}

function withMessage(title: () => string, severity: NotificationSeverity, kind: NotificationKind, extra: Partial<Part> = {}): Describer {
  return (n) => ({ title: title(), detail: plain(n.meta?.message), severity, kind, ...extra });
}

function conversationBased(title: () => string, severity: NotificationSeverity, kind: NotificationKind): Describer {
  return (n) => ({
    title: title(),
    detail: plain(n.meta?.message),
    severity,
    kind,
    target: conversationPath(n, n.meta?.conversationUuid ?? n.meta?.conversationId, n.meta?.messageId),
    actionLabel: OPEN.conversation(),
  });
}

function workspace(title: () => string, severity: NotificationSeverity): Describer {
  return (n) => ({
    title: title(),
    detail: plain(n.meta?.message),
    severity,
    kind: 'data',
    target: n.meta?.conversationId === undefined ? null : appTarget(`/workspaces?conversation=${encodeURIComponent(n.meta.conversationId)}`),
    actionLabel: OPEN.thread(),
  });
}

const DESCRIBERS: Readonly<Record<string, Describer>> = {
  run_finished: runFinished,
  security_signal: securitySignal,
  chat_user_mentioned: mention,
  index_data_changed: indexChanged,
  agent_approval_required: conversationBased(() => t('notifications.type.agent_approval_required', 'An agent waits for your approval'), 'warning', 'agents'),
  agent_breaker_tripped: withMessage(() => t('notifications.type.agent_breaker_tripped', 'An agent was stopped by its breaker'), 'warning', 'agents'),
  agent_heartbeat: (n) => ({
    title: t('notifications.type.agent_heartbeat', 'An agent left you a note'),
    detail: plain(n.meta?.message),
    kind: 'agents',
    target: resolved(n),
    actionLabel: OPEN.conversation(),
  }),
  agent_workforce_changed: withMessage(() => t('notifications.type.agent_workforce_changed', 'A proposal for an agent changed'), 'info', 'agents'),
  artifact_bucket_expiring: (n) => ({
    title: t('notifications.type.artifact_bucket_expiring', 'A bucket will start deleting files'),
    detail: t('notifications.type.artifact_bucket_expiring.detail', 'Files go by the retention policy of the bucket.'),
    severity: 'warning',
    kind: 'data',
    target: n.projectId === undefined ? null : appTarget(`/${n.projectId}/artifacts`),
    actionLabel: OPEN.artifacts(),
  }),
  chat_user_added: (n) => ({
    title: t('notifications.type.chat_user_added', 'You were added to a conversation'),
    detail: plain(n.meta?.message),
    kind: 'conversations',
    target: resolved(n),
    actionLabel: OPEN.conversation(),
  }),
  user_was_added_to_some_project_as_teammate: (n) => ({
    title: t('notifications.type.user_was_added_to_some_project_as_teammate', 'You were added to a project'),
    detail: plain(n.meta?.message),
    kind: 'account',
    target: resolved(n),
    actionLabel: OPEN.project(),
  }),
  personal_access_token_expiring: (n) => ({
    title: t('notifications.type.personal_access_token_expiring', 'A personal token expires soon'),
    detail: n.meta?.tokenName ?? plain(n.meta?.message),
    severity: 'warning',
    kind: 'account',
    target: resolved(n),
    actionLabel: OPEN.tokens(),
  }),
  credential_stale: withMessage(() => t('notifications.type.credential_stale', 'A credential has not been used'), 'warning', 'account'),
  credential_revoked_stale: withMessage(() => t('notifications.type.credential_revoked_stale', 'A credential was revoked'), 'warning', 'account'),
  permission_trimming_candidates: withMessage(() => t('notifications.type.permission_trimming_candidates', 'Some permissions could be removed'), 'info', 'account'),
  delegation_closure_grew: withMessage(() => t('notifications.type.delegation_closure_grew', 'A delegation reaches more agents'), 'warning', 'agents'),
  delegation_grant_stale: withMessage(() => t('notifications.type.delegation_grant_stale', 'A delegation needs approval again'), 'warning', 'agents'),
  delegation_legacy_pending: withMessage(() => t('notifications.type.delegation_legacy_pending', 'Delegations wait for review'), 'warning', 'agents'),
  inbound_webhook_suspended: withMessage(() => t('notifications.type.inbound_webhook_suspended', 'A webhook was suspended'), 'warning', 'agents'),
  inbound_webhook_grant_ended: withMessage(() => t('notifications.type.inbound_webhook_grant_ended', 'A webhook grant ended'), 'info', 'agents'),
  inbound_webhook_grant_limit: withMessage(() => t('notifications.type.inbound_webhook_grant_limit', 'A webhook grant reached a limit'), 'warning', 'agents'),
  inbound_webhook_grant_uses: withMessage(() => t('notifications.type.inbound_webhook_grant_uses', 'Daily use of a webhook grant'), 'info', 'agents'),
  marketplace_update_available: withMessage(() => t('notifications.type.marketplace_update_available', 'An update is available'), 'info', 'agents'),
  marketplace_upgrade_applied: withMessage(() => t('notifications.type.marketplace_upgrade_applied', 'An agent was upgraded'), 'success', 'agents'),
  marketplace_upgrade_needs_approval: withMessage(() => t('notifications.type.marketplace_upgrade_needs_approval', 'An upgrade needs your approval'), 'warning', 'agents'),
  marketplace_version_yanked: withMessage(() => t('notifications.type.marketplace_version_yanked', 'A version was withdrawn'), 'warning', 'agents'),
  moderation_approved: withMessage(() => t('notifications.type.moderation_approved', 'A moderation request was approved'), 'success', 'account'),
  moderation_rejected: withMessage(() => t('notifications.type.moderation_rejected', 'A moderation request was rejected'), 'warning', 'account'),
  workspace_idle_expiring: workspace(() => t('notifications.type.workspace_idle_expiring', 'A cloud copy will be erased soon'), 'warning'),
  workspace_reclaim_requested: workspace(() => t('notifications.type.workspace_reclaim_requested', 'A work thread was asked back'), 'info'),
};

function unknownType(n: NormalizedNotification, eventType: string): Part {
  // A type this build does not know: the stored sentence is the title; a
  // sentence-less row reads as its type in words.
  const message = plain(n.meta?.message);
  return {
    title: message ?? humanizeType(eventType),
    ...(message === undefined ? {} : { titleIsMessage: true as const }),
    kind: 'account',
    target: resolved(n),
  };
}

function finish(part: Part): NotificationDescription {
  const severity = part.severity ?? 'info';
  const target = part.target ?? null;
  return {
    title: part.title,
    severity,
    severityLabel: part.severityLabel ?? severityWord(severity),
    kind: part.kind ?? 'account',
    target,
    ...(part.titleIsMessage === true ? { titleIsMessage: true as const } : {}),
    ...(part.detail === undefined || part.detail === '' ? {} : { detail: part.detail }),
    ...(target === null ? {} : { actionLabel: part.actionLabel ?? t('notifications.action.open', 'Open') }),
  };
}

/** Everything a row shows, from the stored notification. Never throws; an unknown type reads as its message. */
export function describeNotification(n: NormalizedNotification): NotificationDescription {
  const eventType = String(n.eventType);
  const describer = DESCRIBERS[eventType];
  return finish(describer === undefined ? unknownType(n, eventType) : describer(n));
}
