/**
 * ADR-0058 E6.3: one notice component for every kind of refusal, worded by
 * client-core, from the contract's examples. It never shows a detector, a
 * label or a score, and every field is plain text.
 */
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { BLOCKED_NOTICE_HEADLINES, BLOCKED_NOTICE_KINDS, BLOCKED_NOTICE_LINES, blockedNoticeKey, parseBlockedNotice } from '@elitea/client-core/stream';

import { blockedNoticeExampleValues, blockedNoticeExamplesByKind } from '@/test/blockedNoticeExamples';
import { BLOCKED_NOTICE_EXAMPLES } from '../../../../e2e/fixtures/blockedNoticeExamples';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { BlockedNotice, blockedNoticeSeverity } from './BlockedNotice';
import { blockedNoticeHeadline, blockedNoticeLine } from './blockedNoticeLine';

const examples = blockedNoticeExamplesByKind();

describe('BlockedNotice', () => {
  it('the journey serves the contract examples, unchanged', () => {
    expect(BLOCKED_NOTICE_EXAMPLES).toEqual(blockedNoticeExampleValues());
  });

  it('has a contract example for every kind', () => {
    expect([...examples.keys()].sort()).toEqual([...BLOCKED_NOTICE_KINDS].sort());
  });

  for (const kind of BLOCKED_NOTICE_KINDS) {
    it(`shows the ${kind} notice: its headline, its reference and the copy button`, () => {
      const notice = examples.get(kind);
      if (notice === undefined) throw new Error(`no example for ${kind}`);
      renderWithTheme(<BlockedNotice notice={notice} />);
      const card = screen.getByTestId('blocked-notice');
      expect(card).toHaveAttribute('data-kind', kind);
      expect(card).toHaveTextContent(BLOCKED_NOTICE_HEADLINES[blockedNoticeKey(notice)] ?? '');
      if (notice.reference === undefined) {
        expect(screen.queryByTestId('blocked-notice-copy')).toBeNull();
      } else {
        expect(screen.getByTestId('blocked-notice-reference')).toHaveTextContent(`Reference for your administrator: ${notice.reference}`);
        expect(screen.getByTestId('blocked-notice-copy')).toBeEnabled();
      }
      if (notice.policy !== undefined) expect(card).toHaveTextContent(`Control: ${notice.policy}`);
      if (notice.reported) expect(card).toHaveTextContent('Refusals are reported to your administrators.');
    });
  }

  it('says when to try again after a throttle, as information', () => {
    const notice = examples.get('rate_limited');
    if (notice === undefined) throw new Error('no rate_limited example');
    renderWithTheme(<BlockedNotice notice={notice} />);
    expect(screen.getByTestId('blocked-notice')).toHaveTextContent(`Try again in ${String(notice.retryAfter)} seconds.`);
    expect(blockedNoticeSeverity(notice)).toBe('info');
    expect(blockedNoticeSeverity({ ...notice, retryAfter: undefined } as never)).toBe('error');
    expect(blockedNoticeSeverity(examples.get('guardrail') as never)).toBe('error');
  });

  it('copies the reference without passing the click to a row around it', async () => {
    const user = userEvent.setup();
    const notice = examples.get('tool_denied');
    if (notice?.reference === undefined) throw new Error('no tool_denied reference');
    const rowClick = vi.fn();
    renderWithTheme(<BlockedNotice notice={notice} />);
    // A listener above the React root sees a click only when nothing stopped it.
    document.body.addEventListener('click', rowClick);
    await user.click(screen.getByTestId('blocked-notice-copy'));
    expect(await navigator.clipboard.readText()).toBe(notice.reference);
    document.body.removeEventListener('click', rowClick);
    expect(rowClick).not.toHaveBeenCalled();
  });

  it('renders the control name as plain text', () => {
    const notice = parseBlockedNotice({ kind: 'guardrail', stage: 'input', policy: '<img src=x onerror=alert(1)>', reported: false });
    renderWithTheme(<BlockedNotice notice={notice} />);
    const card = screen.getByTestId('blocked-notice');
    expect(within(card).getByText('Control: <img src=x onerror=alert(1)>')).toBeInTheDocument();
    expect(card.querySelector('img')).toBeNull();
  });

  it('renders nothing without a notice', () => {
    renderWithTheme(<BlockedNotice notice={undefined} />);
    expect(screen.queryByTestId('blocked-notice')).toBeNull();
  });

  it('words every client-core line with its client-core source', () => {
    for (const [key, source] of Object.entries(BLOCKED_NOTICE_HEADLINES)) {
      expect(blockedNoticeLine({ key, source, values: {} })).toBe(source);
    }
    for (const line of Object.values(BLOCKED_NOTICE_LINES)) {
      expect(blockedNoticeLine({ ...line, values: { policy: 'P', retry: '5', reference: 'R' } })).toBe(
        line.source.replace('<policy>', 'P').replace('<retry>', '5').replace('<reference>', 'R'),
      );
    }
    expect(blockedNoticeLine({ key: 'blockedNotice.future', source: 'A newer line.', values: {} })).toBe('A newer line.');
  });

  it('gives the headline alone for a one-line place, never the reference or the detail', () => {
    for (const kind of BLOCKED_NOTICE_KINDS) {
      const notice = { kind, reported: true, reference: '0123456789abcdef0123456789abcdef', policy: 'Named control' } as const;
      expect(blockedNoticeHeadline(notice)).toBe(BLOCKED_NOTICE_HEADLINES[blockedNoticeKey(notice)]);
    }
  });
});
