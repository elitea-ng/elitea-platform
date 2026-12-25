import { render, screen } from '@testing-library/react-native';

import type { GuardrailNotice } from '@/api/queries/guardrailNotices';
import { BLOCKED_STOPPED, noticeText } from '@/features/chat/guardrailNotice';
import { toChatMessages } from '@/features/chat/messageModel';
import { GuardrailNoticeRows, LiveReply, PersistedMessage } from '@/features/chat/ThreadRows';
import { __resetStoredBlockedNoticesForTests } from '@/features/chat/useStoredBlockedNotices';
import { sampleLive } from '@/features/designGallery/chatFixtures';
import { gid } from '@/test/ids';

const notice = (over: Partial<GuardrailNotice> = {}): GuardrailNotice => ({
  kind: 'redacted', stage: 'input', action: 'mask', guardrail: 'pii', detector: 'personal_data',
  labels: ['email'], requests: 1, first_seen_at: '2026-11-13T10:00:00Z', ...over,
});

describe('noticeText (issue 2012)', () => {
  it('names the guardrail and what it found, never a value', () => {
    expect(noticeText(notice())).toBe('Parts of your message were redacted by the guardrail "pii" before they reached the model.');
    expect(noticeText(notice({ stage: 'output' }))).toBe('Parts of the answer were redacted by the guardrail "pii".');
    expect(noticeText(notice({ kind: 'warned', action: 'warn', labels: ['email', 'iban'] }))).toBe(
      'The guardrail "pii" warns that your message holds sensitive content (email, iban). It was sent unchanged.',
    );
  });

  it('a refusal names the stage only, never the guardrail entry, the detector or the labels (ADR-0058 E6.6)', () => {
    const blocked = noticeText(notice({ kind: 'blocked', guardrail: 'keys', labels: ['github-token'] }));
    expect(blocked).toBe('Your message was blocked by a content guardrail.');
    expect(noticeText(notice({ kind: 'blocked', stage: 'output', guardrail: 'keys' }))).toBe('The answer was blocked by a content guardrail.');
    const unavailable = noticeText(notice({ kind: 'unavailable', guardrail: 'cloud', labels: [] }));
    expect(unavailable).toBe('Your message was blocked by a content guardrail.');
    for (const text of [blocked, unavailable]) {
      for (const leak of ['keys', 'cloud', 'personal_data', 'github-token']) expect(text).not.toContain(leak);
    }
  });

  it('names no data when there are no labels, with no empty parentheses', () => {
    const text = noticeText(notice({ kind: 'warned', action: 'warn', labels: [] }));
    expect(text).toBe('The guardrail "pii" warns that your message holds sensitive content. It was sent unchanged.');
    expect(text).not.toContain('()');
  });
});

describe('the thread rows', () => {
  it('draws one line per notice under the answer', async () => {
    await render(<GuardrailNoticeRows notices={[notice(), notice({ kind: 'warned', guardrail: 'heads-up', action: 'warn' })]} />);
    expect(screen.getByTestId('guardrail-notice-redacted')).toBeTruthy();
    expect(screen.getByTestId('guardrail-notice-warned')).toBeTruthy();
    expect(screen.getByText(/redacted by the guardrail "pii"/)).toBeTruthy();
  });

  it('a failed live turn whose notice says why shows a short line instead of the failure text', async () => {
    const base = sampleLive('thinking');
    const failed = { ...base, failure: 'turn' as const, turn: { ...base.turn, phase: 'failed' as const, error: { message: 'The agent could not finish this reply.', retryable: false } } };
    const props = { live: failed, author: 'Research', onRetry: jest.fn(), onReconnect: jest.fn(), onDismiss: jest.fn(), onOpenTool: jest.fn(), usageAvailable: true } as const;
    const view = await render(<LiveReply {...props} />);
    expect(screen.queryByText(BLOCKED_STOPPED)).toBeNull();
    await view.rerender(<LiveReply {...props} noticeExplains />);
    expect(screen.getByText(BLOCKED_STOPPED)).toBeTruthy();
  });
});

describe('a stored failed answer (ADR-0058 E6.6)', () => {
  const participants = [{ id: gid(2), entity_name: 'application', entity_meta: { id: gid(9) }, meta: { name: 'Research' } }];
  const answer = (meta: Record<string, unknown>, extra: Record<string, unknown> = {}) =>
    toChatMessages({
      participants,
      message_groups: [{ id: gid(38), uuid: 'f', author_participant_id: gid(2), content: '', is_streaming: false, created_at: '2026-12-06 10:00:00', message_items: [], meta, ...extra }],
    } as never)[0];
  const props = { onActions: jest.fn(), highlight: { people: [] as string[], agents: [] as string[] }, opening: null, onOpenFile: null, tools: [], onOpenTool: jest.fn() };

  beforeEach(() => __resetStoredBlockedNoticesForTests());

  it('a cap stop without a run id still shows its notice under the short line', async () => {
    const message = answer({ is_error: true, error_code: 'CAP_REACHED', cap: 'max_tool_calls', error: 'The run stopped at the cap.' });
    expect(message.runId).toBeUndefined();
    await render(<PersistedMessage {...props} message={message} projectId={gid(7)} showNotices />);
    expect(screen.getByTestId('blocked-notice-cap_reached')).toBeTruthy();
    expect(screen.getByText('Limit: maximum number of tool calls')).toBeTruthy();
    expect(screen.getByText(BLOCKED_STOPPED)).toBeTruthy();
  });

  it('keeps the failure text and draws no notice footer while no notice is known', async () => {
    const message = answer({ is_error: true, error_code: 'MODEL_ACCESS_DENIED', error: 'Access was denied.' });
    await render(<PersistedMessage {...props} message={message} projectId={null} showNotices />);
    expect(screen.getByText('Access was denied.')).toBeTruthy();
    expect(screen.queryByTestId('blocked-notices')).toBeNull();
    expect(screen.queryByText(BLOCKED_STOPPED)).toBeNull();
  });

  it('the turn just watched shows nothing here: its own row has the notice', async () => {
    const message = answer({ is_error: true, error_code: 'CAP_REACHED', error: 'The run stopped at the cap.' });
    await render(<PersistedMessage {...props} message={message} projectId={gid(7)} showNotices={false} />);
    expect(screen.queryByTestId('blocked-notice-cap_reached')).toBeNull();
    expect(screen.getByText('The run stopped at the cap.')).toBeTruthy();
  });
});
