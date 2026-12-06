import { render, screen } from '@testing-library/react-native';

import type { GuardrailNotice } from '@/api/queries/guardrailNotices';
import { BLOCKED_STOPPED, explainsFailure, noticeText } from '@/features/chat/guardrailNotice';
import { GuardrailNoticeRows, LiveReply } from '@/features/chat/ThreadRows';
import { sampleLive } from '@/features/designGallery/chatFixtures';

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

  it('only a block or an unavailable guardrail explains a failed turn', () => {
    expect(['blocked', 'unavailable', 'redacted', 'warned'].map((kind) => explainsFailure(notice({ kind })))).toEqual([true, true, false, false]);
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
