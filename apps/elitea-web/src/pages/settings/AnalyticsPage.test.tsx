/**
 * Analytics shows a tab for each platform flag that allows one, and builds only
 * the open tab. The matrix is: both flags, one of them, none.
 */
import { screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { AnalyticsTabs } from './AnalyticsPage';

const built: string[] = [];

function mount(tab: string, activityVisible: boolean, spendVisible: boolean) {
  renderWithTheme(
    <AnalyticsTabs
      tab={tab}
      onSelect={vi.fn()}
      activityVisible={activityVisible}
      spendVisible={spendVisible}
      renderActivity={() => {
        built.push('activity');
        return <p>activity screen</p>;
      }}
      renderSpend={() => {
        built.push('spend');
        return <p>spend screen</p>;
      }}
    />,
  );
}

const strip = () => screen.queryAllByRole('tab').map((entry) => entry.textContent);

beforeEach(() => {
  built.length = 0;
});

describe('Analytics tabs by platform flag', () => {
  it('both flags: Activity and Spend, Activity first', async () => {
    mount('', true, true);
    expect(await screen.findByText('activity screen')).toBeInTheDocument();
    expect(strip()).toEqual(['Activity', 'Spend']);
  });

  it('both flags: ?tab=spend opens Spend and never builds Activity', async () => {
    mount('spend', true, true);
    expect(await screen.findByText('spend screen')).toBeInTheDocument();
    expect(built).toEqual(['spend']);
  });

  it('only analytics_enabled: no Spend tab, and a link to Spend opens Activity', async () => {
    mount('spend', true, false);
    expect(await screen.findByText('activity screen')).toBeInTheDocument();
    expect(strip()).toEqual([]);
  });

  it('only cost_budgets_enabled: Spend alone, and a link to Activity opens Spend', async () => {
    mount('activity', false, true);
    expect(await screen.findByText('spend screen')).toBeInTheDocument();
    expect(strip()).toEqual([]);
  });

  it('neither flag: no strip, and a direct link answers as the old page did', async () => {
    mount('spend', false, false);
    expect(await screen.findByText('spend screen')).toBeInTheDocument();
    expect(strip()).toEqual([]);
  });
});
