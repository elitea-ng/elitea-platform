import { describe, expect, it } from 'vitest';

import { ANALYTICS_TABS, WEBHOOK_TABS, resolveTab } from './settingsTabs';

describe('resolveTab', () => {
  it('opens the asked part when it is visible, with a strip', () => {
    expect(resolveTab('incoming', WEBHOOK_TABS, WEBHOOK_TABS)).toEqual({ active: 'incoming', showStrip: true });
  });

  it('opens the first part for no tab, a malformed tab or an unknown one', () => {
    for (const asked of ['', 'bogus', 'INCOMING', '__proto__']) {
      expect(resolveTab(asked, WEBHOOK_TABS, WEBHOOK_TABS).active, asked).toBe('outgoing');
    }
  });

  it('a part the person may not see is absent: the first visible part opens instead', () => {
    expect(resolveTab('activity', ['spend'], ANALYTICS_TABS)).toEqual({ active: 'spend', showStrip: false });
    expect(resolveTab('spend', ['activity'], ANALYTICS_TABS)).toEqual({ active: 'activity', showStrip: false });
  });

  it('with no visible part a direct link answers as the old page did, without a strip', () => {
    expect(resolveTab('spend', [], ANALYTICS_TABS)).toEqual({ active: 'spend', showStrip: false });
    expect(resolveTab('', [], ANALYTICS_TABS)).toEqual({ active: 'activity', showStrip: false });
  });
});
