import { describe, expect, it } from 'vitest';

import { adminConsoleNavAreas, visibleConsoleNavAreas } from './adminConsoleAreas';
import { missingPageCount, missingPagesByView } from './adminMissingPages';
import { consoleGolden } from './__tests__/consoleActions';

function openAreasOf(role: string) {
  const document = consoleGolden(role);
  return visibleConsoleNavAreas((id) => {
    for (const area of document.areas) {
      const found = area.items.find((item) => item.id === id);
      if (found !== undefined) return found.level;
    }
    return null;
  });
}

describe('the pages a caller\'s roles do not open', () => {
  it('lists none for a role that opens every page', () => {
    expect(missingPagesByView(openAreasOf('super_admin'))).toEqual([]);
  });

  it('lists every closed page by work view, once, and counts them', () => {
    const missing = missingPagesByView(openAreasOf('project_administrator'));
    const ids = missing.flatMap((view) => view.pages.map((page) => page.id));
    expect(new Set(ids).size).toBe(ids.length);
    expect(ids).toContain('kill-switch');
    expect(ids).not.toContain('projects');
    expect(ids).not.toContain('app-requests');
    const table = adminConsoleNavAreas().flatMap((area) => area.items).filter((entry) => entry.available);
    expect(missingPageCount(missing)).toBe(table.length - 4);
  });

  it('groups the closed pages by work view, in the view order, naming each view', () => {
    const missing = missingPagesByView(openAreasOf('project_administrator'));
    expect(missing.map((view) => view.id)).toEqual(['people_projects', 'models_spend', 'agents', 'security', 'platform']);
    expect(missing.find((view) => view.id === 'agents')?.pages.map((page) => page.id)).toContain('kill-switch');
    expect(missing.every((view) => view.label !== '')).toBe(true);
  });

  it('leaves out a page this build cannot show', () => {
    const table = adminConsoleNavAreas().map((area) => ({
      ...area,
      items: area.items.map((entry) => (entry.id === 'kill-switch' ? { ...entry, available: false } : entry)),
    }));
    const ids = missingPagesByView([], table).flatMap((view) => view.pages.map((page) => page.id));
    expect(ids).not.toContain('kill-switch');
  });
});
