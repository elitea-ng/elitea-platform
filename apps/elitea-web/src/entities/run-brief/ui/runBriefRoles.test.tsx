/** The goal check of a run takes its colours from the theme roles (ADR-0062 stage 4). */
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import type { GoalCheckView } from '../model/runBrief';
import { GoalCheckNotice } from './GoalCheckNotice';

const colour = (role: string): string => `color: var(--el-palette-role-${role});`;

function noticeOf(outcome: GoalCheckView['outcome']): { icon: string; text: string } {
  renderWithTheme(<GoalCheckNotice check={{ outcome, conditions: [], met: 0, total: 2, reason: 'No access to the repo' }} />);
  const notice = screen.getByTestId('goal-check-notice');
  return { icon: rulesOf(notice.querySelector('svg') as Element), text: rulesOf(notice.querySelector('svg + *') as Element) };
}

describe('GoalCheckNotice', () => {
  it('has the success role on the icon of a goal that is met, and the text role on its words', () => {
    const { icon, text } = noticeOf('met');
    expect(icon).toContain(colour('success'));
    expect(text).toContain(colour('text'));
  });

  it('has the danger role on the icon and on the words of a blocked goal', () => {
    const { icon, text } = noticeOf('blocked');
    expect(icon).toContain(colour('danger'));
    expect(text).toContain(colour('danger'));
  });
});
