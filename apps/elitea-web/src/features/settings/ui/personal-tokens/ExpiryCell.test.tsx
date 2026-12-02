/**
 * ExpiryCell on the shared StatusChip (ADR-0062 decision 4, #3100): each
 * expiry state maps to its tone and its legacy word, and only an expired
 * token's word is muted.
 */
import { act, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ExpiryCell } from './TokenRow';

const DAY = 24 * 60 * 60 * 1000;
const inDays = (days: number): string => new Date(Date.now() + days * DAY).toISOString();

describe('ExpiryCell', () => {
  it.each([
    ['never expires', null, 'Never', 'success'],
    ['expires in 30 days', inDays(30), 'Safe', 'success'],
    ['expires in 3 days', inDays(3), 'Warning', 'warning'],
    ['expired a day ago', inDays(-1), 'Expired', 'neutral'],
  ])('a token that %s shows "%s" in the %s tone', (_, expires, word, tone) => {
    renderWithTheme(<ExpiryCell expires={expires} />);
    const status = screen.getByText(word).parentElement as HTMLElement;
    expect(status).toHaveAttribute('data-tone', tone);
    // The legacy icon, not a dot.
    expect(status.querySelector('svg')).not.toBeNull();
  });

  it('mutes the word of an expired token only', () => {
    renderWithTheme(
      <>
        <ExpiryCell expires={inDays(-1)} />
        <ExpiryCell expires={null} />
      </>,
    );
    expect(getComputedStyle(screen.getByText('Expired')).color).toBe('var(--el-palette-role-textMuted)');
    expect(getComputedStyle(screen.getByText('Never')).color).toBe('var(--el-palette-role-text)');
  });

  it('turns from Warning to Expired while the page stays open', () => {
    vi.useFakeTimers();
    try {
      renderWithTheme(<ExpiryCell expires={new Date(Date.now() + 90_000).toISOString()} />);
      expect(screen.getByText('Warning')).toBeInTheDocument();
      // Two clock reads a minute apart: the first still in the warning days, the second past the end.
      for (let minute = 0; minute < 2; minute += 1) {
        act(() => {
          vi.advanceTimersByTime(60_000);
        });
      }
      expect(screen.getByText('Expired')).toBeInTheDocument();
    } finally {
      vi.useRealTimers();
    }
  });
});
