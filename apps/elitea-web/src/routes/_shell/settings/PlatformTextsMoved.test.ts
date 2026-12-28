import { describe, expect, it } from 'vitest';

import { holdsPlatformTextsView, AI_INSTRUCTIONS_CONSOLE_PATH } from './PlatformTextsMoved';

describe('holdsPlatformTextsView', () => {
  it('is true only for a granted platform.texts.view', () => {
    expect(holdsPlatformTextsView([{ name: 'platform.texts.view', enabled: true }])).toBe(true);
    expect(holdsPlatformTextsView([{ name: 'platform.texts.view' }])).toBe(true);
    expect(holdsPlatformTextsView([{ name: 'platform.texts.view', enabled: false }])).toBe(false);
    expect(holdsPlatformTextsView([{ name: 'platform.texts.manage', enabled: true }])).toBe(false);
    expect(holdsPlatformTextsView(null)).toBe(false);
    expect(holdsPlatformTextsView({})).toBe(false);
  });
  it('points at the console page', () => {
    expect(AI_INSTRUCTIONS_CONSOLE_PATH).toBe('/console/ai-instructions');
  });
});
