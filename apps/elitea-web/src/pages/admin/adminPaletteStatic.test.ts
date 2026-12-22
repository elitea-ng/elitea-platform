import { describe, expect, it } from 'vitest';

import { visibleConsoleNavAreas, type ConsoleItemLevel } from './adminConsoleAreas';
import { pageEntries, settingEntries, tabEntries } from './adminPaletteStatic';
import { consoleGolden } from './__tests__/consoleActions';
import type { AdminConfigSection } from './api/adminConfigurationApi';

function levelOf(role: string): ConsoleItemLevel {
  const document = consoleGolden(role);
  return (id) => {
    for (const area of document.areas) {
      const found = area.items.find((item) => item.id === id);
      if (found !== undefined) return found.level;
    }
    return null;
  };
}

const SECTIONS: readonly AdminConfigSection[] = [
  { id: 'chat_limits', title: 'Chat limits', fields: [{ key: 'chat_max_upload_count', type: 'integer', title: 'Maximum uploads' }] },
  { id: 'agent_budget', title: 'Agent budget', page: 'agent_policies', fields: [{ key: 'limit', type: 'integer', title: 'Limit' }] },
  { id: 'withheld', title: 'Withheld', unavailable_reason: 'not served here' },
];

describe('the palette entries a persona is offered', () => {
  it('lists the pages and tabs of the items the document opens, and no others', () => {
    const level = levelOf('security_auditor');
    const areas = visibleConsoleNavAreas(level);
    const pages = pageEntries(areas).map((entry) => entry.gate);
    expect(pages).toContain('audit-trail');
    expect(pages).not.toContain('users');
    expect(pages).not.toContain('configuration');
    expect(pages).not.toContain('models-pricing');

    const tabs = tabEntries(areas, level, () => true).map((entry) => entry.label);
    expect(tabs).toContain('Access history');
  });

  it('offers a section only on a page the document opens, and a field under its section', () => {
    const everything = levelOf('super_admin');
    const found = settingEntries(SECTIONS, everything);
    expect(found.map((entry) => entry.key)).toEqual([
      'setting:chat_limits',
      'setting:chat_limits:chat_max_upload_count',
      'setting:agent_budget',
      'setting:agent_budget:limit',
    ]);
    expect(found[1]).toMatchObject({ label: 'Maximum uploads', detail: 'Configuration › Chat limits', target: { to: '/configuration', hash: 'chat_limits' } });
    expect(found[3]?.target).toEqual({ to: '/agent-policies', hash: 'agent_budget' });

    expect(settingEntries(SECTIONS, levelOf('security_auditor'))).toEqual([]);
    expect(settingEntries(undefined, everything)).toEqual([]);
  });
});
