/**
 * The "wait for CI" card's states (ADR-0045 Amendment 1, story C3): waiting with no poll yet, with counts, check too
 * soon, not allowed, continue disabled, a kind with no wait behind it. None of them shows a generic answer button.
 */
import { useLayoutEffect, useState } from 'react';

import { act, fireEvent, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { waitFixture } from '../../__tests__/externalWaitFixtures';
import { NO_WAIT_STATE, type ExternalWaitCardState } from '../../lib/externalWait';
import { ExternalWaitCard, type ExternalWaitCardProps } from './ExternalWaitCard';

const state = (extra: Partial<ExternalWaitCardState> = {}): ExternalWaitCardState => ({ ...NO_WAIT_STATE, wait: waitFixture(), ...extra });

function renderCard(props: Partial<ExternalWaitCardProps> = {}) {
  const handlers = { onStop: vi.fn(), onCheck: vi.fn(), onContinue: vi.fn() };
  renderWithTheme(<ExternalWaitCard message="Waiting for CI to finish." state={state()} {...handlers} {...props} />);
  return handlers;
}

afterEach(() => vi.useRealTimers());

describe('ExternalWaitCard', () => {
  it('names the pull request, the commit, the last look and the running checks', () => {
    renderCard();
    expect(screen.getByText('Waiting for CI on #123 (0123abc)')).toBeInTheDocument();
    expect(screen.getByTestId('chat-external-wait-detail').textContent).toMatch(/^last checked .+ · 3 of 18 checks running$/u);
  });

  it('says "not checked yet" before the first poll, with no counts', () => {
    renderCard({ state: state({ wait: waitFixture({ checks: null, last_checked_at: null }) }) });
    expect(screen.getByTestId('chat-external-wait-detail')).toHaveTextContent('not checked yet');
  });

  it('says the checks finished when none is running, and handles one check', () => {
    renderCard({ state: state({ wait: waitFixture({ checks: { total: 1, running: 0, passed: 1, failed: 0 } }) }) });
    expect(screen.getByTestId('chat-external-wait-detail').textContent).toMatch(/1 check finished$/u);
  });

  it('falls back to the ref, then to the plain title, when there is no pull request', () => {
    const { unmount } = renderWithTheme(<ExternalWaitCard message="m" state={state({ wait: waitFixture({ pr_number: null, sha: null }) })} />);
    expect(screen.getByText('Waiting for CI on feature/ci')).toBeInTheDocument();
    unmount();
    renderWithTheme(<ExternalWaitCard message="m" state={state({ wait: waitFixture({ pr_number: null, sha: null, ref: null }) })} />);
    expect(screen.getByText('Waiting for CI to finish.')).toBeInTheDocument();
  });

  it('offers Stop, Check now and Continue now, and each calls its own handler once', () => {
    const { onStop, onCheck, onContinue } = renderCard();
    fireEvent.click(screen.getByTestId('chat-external-wait-stop'));
    fireEvent.click(screen.getByTestId('chat-external-wait-check'));
    fireEvent.click(screen.getByTestId('chat-external-wait-continue'));
    expect([onStop, onCheck, onContinue].map((handler) => handler.mock.calls.length)).toEqual([1, 1, 1]);
    expect(screen.queryByTestId('chat-hitl-actions')).toBeNull();
  });

  it('disables Continue now when the person may not continue, and Check now when the server will not check', () => {
    renderCard({ state: state({ wait: waitFixture({ can_continue: false, can_check: false }) }) });
    expect(screen.getByTestId('chat-external-wait-continue')).toBeDisabled();
    expect(screen.getByTestId('chat-external-wait-check')).toBeDisabled();
    expect(screen.getByTestId('chat-external-wait-stop')).toBeEnabled();
  });

  it('disables the buttons while a call is in flight and after Continue now was accepted', () => {
    const { unmount } = renderWithTheme(<ExternalWaitCard message="m" state={state({ busy: 'check' })} onStop={vi.fn()} />);
    expect(screen.getByTestId('chat-external-wait-check')).toBeDisabled();
    expect(screen.getByTestId('chat-external-wait-continue')).toBeDisabled();
    unmount();
    renderWithTheme(<ExternalWaitCard message="m" state={state({ continued: true })} onStop={vi.fn()} />);
    expect(screen.getByTestId('chat-external-wait-detail')).toHaveTextContent('Continuing…');
    expect(screen.getByTestId('chat-external-wait-continue')).toBeDisabled();
    expect(screen.getByTestId('chat-external-wait-stop')).toBeDisabled();
  });

  it('counts down a check that came too soon and enables Check now again when the seconds are up', () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-12-20T14:00:00Z'));
    renderCard({ state: state({ retryAt: Date.now() + 3000 }) });
    expect(screen.getByTestId('chat-external-wait-notice')).toHaveTextContent('You can check again in 3 s');
    expect(screen.getByTestId('chat-external-wait-check')).toBeDisabled();
    act(() => { vi.advanceTimersByTime(3000); });
    expect(screen.queryByTestId('chat-external-wait-notice')).toBeNull();
    expect(screen.getByTestId('chat-external-wait-check')).toBeEnabled();
  });

  it('shows the server\'s seconds in the first frame, however long the card was on screen before', () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-12-20T14:00:00Z'));
    const frames: (string | null | undefined)[] = [];
    function LongLivedCard() {
      const [retryAt, setRetryAt] = useState<number>();
      // A layout effect sees each committed frame before the card's own passive effects can correct it.
      useLayoutEffect(() => { if (retryAt !== undefined) frames.push(screen.getByTestId('chat-external-wait-notice').textContent); });
      return <ExternalWaitCard message="m" state={state({ retryAt })} onCheck={() => setRetryAt(Date.now() + 30_000)} />;
    }
    renderWithTheme(<LongLivedCard />);
    vi.setSystemTime(new Date('2026-12-20T14:00:05Z'));
    fireEvent.click(screen.getByTestId('chat-external-wait-check'));
    expect(frames[0]).toBe('You can check again in 30 s');
  });

  it('shows why a refused call did not go through', () => {
    renderCard({ state: state({ notice: 'forbidden' }) });
    expect(screen.getByTestId('chat-external-wait-notice')).toHaveTextContent('You are not allowed to do that for this run.');
  });

  it('with no wait behind it (an unknown kind, or the list not read yet) shows the card\'s own message and Stop only', () => {
    renderCard({ message: 'Waiting for the deploy window.', state: NO_WAIT_STATE });
    expect(screen.getByText('Waiting for the deploy window.')).toBeInTheDocument();
    expect(screen.getByTestId('chat-external-wait-stop')).toBeInTheDocument();
    expect(screen.queryByTestId('chat-external-wait-check')).toBeNull();
    expect(screen.queryByTestId('chat-external-wait-continue')).toBeNull();
  });

  it('shows no button at all where the view cannot stop the answer', () => {
    renderWithTheme(<ExternalWaitCard message="Waiting." state={NO_WAIT_STATE} />);
    expect(screen.queryAllByRole('button')).toHaveLength(0);
  });
});
