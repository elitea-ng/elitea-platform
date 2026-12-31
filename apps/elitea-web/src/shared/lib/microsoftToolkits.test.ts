import { describe, expect, it } from 'vitest';

import { usesMicrosoftLogin } from './microsoftToolkits';

describe('usesMicrosoftLogin', () => {
  it('sends Outlook, Calendar and Teams to the sign-in of their credential, and no other type', () => {
    expect(['outlook', 'outlook_calendar', 'teams'].map(usesMicrosoftLogin)).toEqual([true, true, true]);
    expect(['sharepoint', 'slack', undefined].map(usesMicrosoftLogin)).toEqual([false, false, false]);
  });
});
