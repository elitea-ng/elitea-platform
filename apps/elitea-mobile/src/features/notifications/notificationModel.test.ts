import { notificationsPage } from '@/api/__fixtures__/settings13';
import {
  MAX_FILTER_TYPES,
  applyFilter,
  describeNotification,
  notificationIcon,
  notificationLabel,
  filterOptions,
  mentionConversationRef,
} from '@/features/notifications/notificationModel';
import { signalRoute } from '@/linking/securitySignalLink';
import { gid } from '@/test/ids';

// meta exactly as the server writes it for client contract 1.1
// (repos/chat_mention_notification.go, documented on the Notification schema).
const typedMeta = {
  conversation_id: '6F1C2B9E-0A7D-4C3E-9B1A-2D4E6F8A0B1C',
  message_id: '0b7e5d3a-1c2f-4e6a-8b9d-0a1b2c3d4e5f',
  project_id: gid(7),
  sender_user_id: 9,
  sender: { id: gid(9), name: 'Alice Smith' },
};

// What a pre-Go deployment wrote: numeric conversation id, initiator_name, no sender.
const legacyMeta = { conversation_id: 1234, message_id: '0b7e5d3a-1c2f-4e6a-8b9d-0a1b2c3d4e5f', initiator_name: 'Bob' };

describe('describeNotification', () => {
  it('names the sender of a typed mention and links its conversation (uuid, lower-cased)', () => {
    expect(describeNotification({ event_type: 'chat_user_mentioned', meta: typedMeta })).toMatchObject({
      title: 'Alice Smith mentioned you',
      conversationRef: '6f1c2b9e-0a7d-4c3e-9b1a-2d4e6f8a0b1c',
    });
  });

  it('reads a legacy mention row: initiator_name, and an old numeric conversation id links nothing', () => {
    expect(describeNotification({ event_type: 'chat_user_mentioned', meta: legacyMeta })).toMatchObject({
      title: 'Bob mentioned you',
      conversationRef: null,
    });
  });

  it('copes with an unresolved sender and a missing or bad conversation id', () => {
    expect(describeNotification({ event_type: 'chat_user_mentioned', meta: { sender: { id: gid(9), name: '' } } })).toMatchObject({
      title: 'You were mentioned',
      conversationRef: null,
    });
    expect(mentionConversationRef({ conversation_id: '../../x' })).toBeNull();
    expect(mentionConversationRef({ conversation_id: -4 })).toBeNull();
    expect(mentionConversationRef(null)).toBeNull();
  });

  it('keeps a sender name to one bounded line', () => {
    const view = describeNotification({ event_type: 'chat_user_mentioned', meta: { sender: { id: gid(1), name: `A\n${'b'.repeat(200)}` } } });
    expect(view.title).toBe(`A ${'b'.repeat(78)} mentioned you`);
  });

  it('names who added the recipient to a chat and opens it (issue 3706)', () => {
    const view = describeNotification({
      event_type: 'chat_user_added',
      meta: {
        conversation_id: '6F1C2B9E-0A7D-4C3E-9B1A-2D4E6F8A0B1C',
        conversation_name: 'Release plan',
        project_id: gid(7),
        project_name: 'QA TEAM',
        actor: { id: gid(9), name: 'Alice Smith' },
        initiator_name: 'Alice Smith',
        message: 'Alice Smith added you to [Release plan]() in the QA TEAM project.',
      },
    });
    expect(view).toMatchObject({
      title: 'Alice Smith added you to a conversation',
      detail: 'Alice Smith added you to Release plan in the QA TEAM project.',
      icon: 'personAdd',
      conversationRef: '6f1c2b9e-0a7d-4c3e-9b1a-2d4e6f8a0b1c',
      target: { kind: 'conversation', ref: '6f1c2b9e-0a7d-4c3e-9b1a-2d4e6f8a0b1c' },
    });
  });

  it('reads an older chat_user_added row: initiator_name and no message', () => {
    expect(describeNotification({ event_type: 'chat_user_added', meta: { initiator_name: 'Bob', conversation_name: 'Ops' } })).toMatchObject({
      title: 'Bob added you to a conversation',
      detail: 'Ops',
      target: null,
    });
  });

  it('names how a run ended and opens its conversation', () => {
    const ref = '10000000-0000-4000-8000-000000000031';
    const run = (outcome: string) => describeNotification({ event_type: 'run_finished', meta: { outcome, conversation_uuid: ref } });
    expect(run('completed')).toMatchObject({ title: 'Run finished', icon: 'checkCircle', target: { kind: 'conversation', ref } });
    expect(run('failed')).toMatchObject({ title: 'Run failed', icon: 'error' });
    expect(run('waiting')).toMatchObject({ title: 'A run needs you' });
    expect(run('limit_reached')).toMatchObject({ title: 'Run stopped at a limit' });
    expect(run('constructor')).toMatchObject({ title: 'Run finished', detail: null });
    // No conversation: no promise of a chat to open.
    expect(describeNotification({ event_type: 'run_finished', meta: { outcome: 'failed' } })).toMatchObject({ title: 'Run failed', detail: null, target: null });
  });

  it('shows the note of a proactive agent and an approval request, and opens their conversation', () => {
    const ref = '10000000-0000-4000-8000-000000000032';
    expect(describeNotification({ event_type: 'agent_heartbeat', meta: { conversation_id: ref, agent_name: 'Release Watcher', text: 'Two builds are red.', message: 'Release Watcher: Two builds are red. [Open]()' } })).toMatchObject({
      title: 'Release Watcher left you a note',
      detail: 'Two builds are red.',
      target: { kind: 'conversation', ref },
    });
    expect(describeNotification({ event_type: 'agent_approval_required', meta: { conversation_uuid: ref } })).toMatchObject({ title: 'An agent waits for your approval', target: { kind: 'conversation', ref } });
  });

  it('says the recipient was added to a project, as text (issue 3707)', () => {
    expect(
      describeNotification({
        event_type: 'user_was_added_to_some_project_as_teammate',
        meta: { project_id: gid(21), project_name: 'QA TEAM', actor: { id: gid(9), name: 'Alice' }, message: 'You have been added to [QA TEAM]() project.' },
      }),
    ).toMatchObject({ title: 'You were added to a project', detail: 'You have been added to QA TEAM project.', icon: 'personAdd', target: null });
    expect(describeNotification({ event_type: 'user_was_added_to_some_project_as_teammate', meta: { project_name: 'Ops' } }).detail).toBe(
      'You have been added to Ops project.',
    );
  });

  it('leaves other notifications as they were, without a link', () => {
    expect(describeNotification({ event_type: 'agent_finished', meta: {} })).toMatchObject({ title: 'Agent finished', conversationRef: null });
  });
});

describe('the type filter (client contract 1.3 inbox)', () => {
  const rows = notificationsPage.rows;

  it('offers All plus one chip per type, labelled for people', () => {
    expect(filterOptions(rows)).toEqual([
      { value: 'all', label: 'All', count: 3 },
      { value: 'agent_finished', label: 'Agent finished', count: 1 },
      { value: 'chat_user_mentioned', label: 'Mentions', count: 1 },
      { value: 'moderation_approved', label: 'Moderation approved', count: 1 },
    ]);
  });

  it('offers no chips when every row has the same type', () => {
    expect(filterOptions([rows[0], rows[0]])).toEqual([]);
    expect(filterOptions([])).toEqual([]);
  });

  it('ranks the most frequent types first and keeps at most MAX_FILTER_TYPES', () => {
    const many = ['a', 'b', 'b', 'c', 'd', 'e', 'f', 'g', 'g', 'g'].map((event_type) => ({ event_type }));
    const options = filterOptions(many);
    expect(options).toHaveLength(MAX_FILTER_TYPES + 1);
    expect(options.slice(1, 3).map((o) => o.value)).toEqual(['g', 'b']);
  });

  it('filters by type; All keeps everything', () => {
    expect(applyFilter(rows, 'chat_user_mentioned').map((r) => r.id)).toEqual([gid(9)]);
    expect(applyFilter(rows, 'all')).toHaveLength(3);
  });
});

describe('icons, details and labels', () => {
  it('picks a symbol per kind, the bell otherwise', () => {
    expect(notificationIcon('chat_user_mentioned')).toBe('mention');
    expect(notificationIcon('moderation_approved')).toBe('checkCircle');
    expect(notificationIcon('moderation_rejected')).toBe('error');
    expect(notificationIcon('user_was_added_to_some_project_as_teammate')).toBe('personAdd');
    expect(notificationIcon('something_new')).toBe('bell');
  });

  it("shows the server's message as one bounded line", () => {
    const view = describeNotification({ event_type: 'x', meta: { message: `  a\n b ${'c'.repeat(300)}` } });
    expect(view.detail?.startsWith('a b c')).toBe(true);
    expect(view.detail!.length).toBe(160);
    // A value the contract does not allow (`message` is a string) still reads as no line.
    expect(describeNotification({ event_type: 'x', meta: JSON.parse('{"message": 7}') }).detail).toBeNull();
  });

  it('shows the Marketplace yank and update notices by their title and message', () => {
    expect(
      describeNotification({ event_type: 'marketplace_version_yanked', meta: { message: 'Writer v2 was yanked. Upgrade it.' } }),
    ).toMatchObject({ title: 'Marketplace version yanked', detail: 'Writer v2 was yanked. Upgrade it.', icon: 'bell' });
    expect(
      describeNotification({ event_type: 'marketplace_update_available', meta: { message: 'Writer v3 is available.' } }).title,
    ).toBe('Marketplace update available');
  });

  it('shows the delegation drift and closure notices by their title and message', () => {
    expect(
      describeNotification({
        event_type: 'delegation_grant_stale',
        meta: { message: 'Re-approval needed: Agent1 now holds more than Agent2 approved for it (git push).' },
      }),
    ).toMatchObject({
      title: 'Delegation grant stale',
      detail: 'Re-approval needed: Agent1 now holds more than Agent2 approved for it (git push).',
      icon: 'bell',
    });
    expect(
      describeNotification({ event_type: 'delegation_closure_grew', meta: { message: 'The delegation now reaches more agents.' } }).title,
    ).toBe('Delegation closure grew');
  });

  it('shows the notice of the delegations the migration left for review by its title and message', () => {
    expect(
      describeNotification({
        event_type: 'delegation_legacy_pending',
        meta: { message: 'Delegations awaiting review: Agent2 calls Agent1, which hold more than it does.' },
      }),
    ).toMatchObject({
      title: 'Delegation legacy pending',
      detail: 'Delegations awaiting review: Agent2 calls Agent1, which hold more than it does.',
      icon: 'bell',
    });
  });

  it('reads title, detail, age and unread', () => {
    expect(notificationLabel({ title: 'T', detail: 'D' }, '5m', true)).toBe('T, D, 5m, unread');
    expect(notificationLabel({ title: 'T', detail: null }, '', false)).toBe('T');
  });
});

describe('security_signal rows (ADR-0058 E5.6b, E5.16)', () => {
  const ID = '5c6d7e8f-9a0b-4c1d-8e2f-3a4b5c6d7e8f';
  // meta as services/elitea-main/internal/securitysignal/notify/bell.go writes it.
  const meta = (extra: Record<string, unknown> = {}) => ({
    kind: 'signal',
    signal_id: ID,
    signal_type: 'derived.prompt_attack_burst',
    severity: 'high',
    confidence: null,
    category: 'derived',
    project_id: gid(7),
    channels: ['bell'],
    scope: 'central',
    link: `/security/signals/${ID}?scope=central`,
    message: 'A burst of prompt attacks in project 7.',
    ...extra,
  });

  it('maps a signal to a row with its severity, the server sentence and the deep link', () => {
    const view = describeNotification({ event_type: 'security_signal', meta: meta() });
    expect(view).toMatchObject({ title: 'Pattern signal', detail: 'High security signal. A burst of prompt attacks in project 7.', icon: 'warning', conversationRef: null });
    expect(view.target).toEqual({ kind: 'signal', link: { signalId: ID, scope: { kind: 'central' } } });
    if (view.target?.kind === 'signal') expect(signalRoute(view.target.link)).toBe(`/security-signals/${ID}?scope=central`);
  });

  it('keeps a project scope, and leaves a row with no link or the "more signals" notice as text', () => {
    const project = describeNotification({ event_type: 'security_signal', meta: meta({ scope: 'project', link: `/security/signals/${ID}?scope=project&project=${gid(7)}` }) });
    expect(project.target).toEqual({ kind: 'signal', link: { signalId: ID, scope: { kind: 'project', projectId: gid(7) } } });
    // A row written with an old project number names no project: it stays text.
    expect(describeNotification({ event_type: 'security_signal', meta: meta({ scope: 'project', link: `/security/signals/${ID}?scope=project&project=7` }) }).target).toBeNull();
    expect(describeNotification({ event_type: 'security_signal', meta: meta({ scope: 'none', link: null }) }).target).toBeNull();
    const more = describeNotification({ event_type: 'security_signal', meta: { kind: 'more_signals', scope: 'central', link: '/security/signals?scope=central', message: 'More signals.' } });
    expect(more).toMatchObject({ title: 'More security signals', detail: 'More signals.', target: null });
    expect(describeNotification({ event_type: 'security_signal', meta: meta({ link: 'https://evil.example/security/signals/x' }) }).target).toBeNull();
  });

  it('does not break the list: a signal row sits beside the others and gets its own chip', () => {
    const rows = [{ event_type: 'security_signal' }, { event_type: 'chat_user_mentioned' }, { event_type: 'security_signal' }];
    expect(filterOptions(rows).map((o) => o.label)).toEqual(['All', 'Security signals', 'Mentions']);
    expect(applyFilter(rows, 'security_signal')).toHaveLength(2);
    expect(describeNotification({ event_type: 'security_signal', meta: {} })).toMatchObject({ title: 'Security signal', target: null });
  });
});
