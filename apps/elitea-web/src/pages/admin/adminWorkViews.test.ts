/**
 * The work views (`./adminWorkViews.ts`): the table that gives every page one
 * view, what each built-in role gets from it, and the rule that picks the view.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { afterEach, describe, expect, it } from 'vitest';

import { installWebStorageShim } from '../../test/webstorage';
import {
  adminConsoleNavItems,
  visibleConsoleNavAreas,
  type AdminConsoleNavItem,
  type ConsoleItemLevel,
} from './adminConsoleAreas';
import {
  readLastPageOfWorkView,
  readRememberedWorkView,
  rememberPageOfWorkView,
  rememberWorkView,
} from './adminWorkViewMemory';
import { adminWorkViews, chooseWorkView, itemIsReadOnly, visibleWorkViews, workViewOfPage } from './adminWorkViews';

installWebStorageShim();

const GOLDEN_DIR = join(process.cwd(), '../../services/elitea-main/internal/api/v2/adminaccess/testdata/console');

interface GoldenDocument {
  readonly areas: readonly { readonly items: readonly { readonly id: string; readonly level: 'read' | 'write' }[] }[];
}

/** The document of a built-in role held alone, as the level function the console reads. */
function levelOf(role: string): ConsoleItemLevel {
  const document = JSON.parse(readFileSync(join(GOLDEN_DIR, `${role}.golden.json`), 'utf8')) as GoldenDocument;
  const levels = new Map(document.areas.flatMap((area) => area.items).map((entry) => [entry.id, entry.level] as const));
  return (id) => levels.get(id) ?? null;
}

/** The pages of a table that no view holds, or that two views hold. */
function pagesWithoutExactlyOneView(items: readonly AdminConsoleNavItem[]): string[] {
  const views = adminWorkViews();
  return items
    .filter((entry) => views.filter((view) => view.pages.includes(entry.id)).length !== 1)
    .map((entry) => entry.id);
}

afterEach(() => {
  window.localStorage.clear();
  window.sessionStorage.clear();
});

describe('the table of work views', () => {
  it('holds each of the 32 pages of the console in exactly one view', () => {
    const items = adminConsoleNavItems();
    expect(items).toHaveLength(32);
    expect(pagesWithoutExactlyOneView(items)).toEqual([]);
  });

  it('names five views, in menu order, and no page that the table of pages lacks', () => {
    const views = adminWorkViews();
    expect(views.map((view) => view.id)).toEqual(['people_projects', 'models_spend', 'agents', 'security', 'platform']);
    const known = new Set(adminConsoleNavItems().map((entry) => entry.id));
    for (const page of views.flatMap((view) => view.pages)) expect(known.has(page), page).toBe(true);
    expect(views.map((view) => view.pages.length)).toEqual([6, 7, 7, 4, 8]);
  });

  it('fails for a page that is added without a view, and for one in two views', () => {
    const [first] = adminConsoleNavItems();
    expect(pagesWithoutExactlyOneView([...adminConsoleNavItems(), { ...first!, id: 'new-page' }])).toEqual(['new-page']);
    expect(workViewOfPage('new-page')).toBeUndefined();
    expect(workViewOfPage('kill-switch')).toBe('agents');
  });
});

/** The views each built-in role can open, with the pages in each. */
const ROLE_VIEWS: Record<string, Record<string, readonly string[]>> = {
  super_admin: {
    people_projects: ['users', 'projects', 'app-requests', 'access', 'identity-providers', 'scim'],
    models_spend: [
      'providers-models',
      'models-pricing',
      'tool-prices',
      'usage',
      'logs',
      'llm-governance',
      'budgets-alerts',
    ],
    agents: [
      'agent-registry',
      'connector-requests',
      'delegation-review',
      'toolkits',
      'credential-inventory',
      'kill-switch',
      'agent-policies',
    ],
    security: ['security-signals', 'audit-trail', 'break-glass', 'data-retention'],
    platform: [
      'configuration',
      'branding',
      'email',
      'ai-instructions',
      'schedules-tasks',
      'service-descriptors',
      'secrets',
      'client-applications',
    ],
  },
  llm_manager: {
    people_projects: ['projects'],
    models_spend: [
      'providers-models',
      'models-pricing',
      'tool-prices',
      'usage',
      'logs',
      'llm-governance',
      'budgets-alerts',
    ],
    // Agent rules holds the circuit breaker, which this role reads and saves (issue 4788).
    agents: ['agent-policies'],
  },
  project_administrator: {
    people_projects: ['projects', 'app-requests', 'scim'],
    models_spend: ['budgets-alerts'],
  },
  security_auditor: { people_projects: ['access'], security: ['security-signals', 'audit-trail', 'break-glass'] },
  emergency_access: { security: ['break-glass'] },
};
ROLE_VIEWS.admin = ROLE_VIEWS.super_admin!;

/** The view each role's menu shows with nothing remembered and no page in the address. */
const DEFAULT_VIEW: Record<string, string> = {
  super_admin: 'people_projects',
  admin: 'people_projects',
  // Projects is at read; Providers and models is the first page it can change.
  llm_manager: 'models_spend',
  project_administrator: 'people_projects',
  // Access is at read; Security signals is read too, and Break-glass is the first change.
  security_auditor: 'security',
  emergency_access: 'security',
};

describe('what each built-in role gets', () => {
  for (const role of Object.keys(ROLE_VIEWS)) {
    it(`${role}: the views it can open, their pages, and the view it opens in`, () => {
      const level = levelOf(role);
      const views = visibleWorkViews(visibleConsoleNavAreas(level));
      expect(Object.fromEntries(views.map((view) => [view.id, view.items.map((entry) => entry.id)]))).toEqual(
        ROLE_VIEWS[role],
      );
      expect(chooseWorkView(views, { pageId: undefined, remembered: undefined, level })?.id).toBe(DEFAULT_VIEW[role]);
    });
  }

  it('marks the pages a role can only read and another role can change', () => {
    const level = levelOf('security_auditor');
    const views = visibleWorkViews(visibleConsoleNavAreas(level));
    const readOnly = views.flatMap((view) => view.items).filter((entry) => itemIsReadOnly(entry, level)).map((entry) => entry.id);
    expect(readOnly).toEqual(['access']);
  });

  it('marks no page of a super administrator', () => {
    const level = levelOf('super_admin');
    const views = visibleWorkViews(visibleConsoleNavAreas(level));
    expect(views.flatMap((view) => view.items).filter((entry) => itemIsReadOnly(entry, level))).toEqual([]);
  });
});

describe('the view the menu shows', () => {
  const level = levelOf('super_admin');
  const views = visibleWorkViews(visibleConsoleNavAreas(level));

  it('follows the address, over the remembered view', () => {
    expect(chooseWorkView(views, { pageId: 'secrets', remembered: 'security', level })?.id).toBe('platform');
  });

  it('is the remembered view where the address gives none', () => {
    expect(chooseWorkView(views, { pageId: undefined, remembered: 'agents', level })?.id).toBe('agents');
  });

  it('skips a remembered view the person can no longer open', () => {
    const narrow = levelOf('security_auditor');
    const open = visibleWorkViews(visibleConsoleNavAreas(narrow));
    expect(chooseWorkView(open, { pageId: undefined, remembered: 'platform', level: narrow })?.id).toBe('security');
  });

  it('is the first view with a page the person can change, else the first they can open', () => {
    const readOnly: ConsoleItemLevel = (id) => (id === 'users' || id === 'logs' ? 'read' : id === 'secrets' ? 'write' : null);
    const open = visibleWorkViews(visibleConsoleNavAreas(readOnly));
    expect(chooseWorkView(open, { pageId: undefined, remembered: undefined, level: readOnly })?.id).toBe('platform');
    const allRead: ConsoleItemLevel = (id) => (id === 'logs' || id === 'users' ? 'read' : null);
    const reading = visibleWorkViews(visibleConsoleNavAreas(allRead));
    expect(chooseWorkView(reading, { pageId: undefined, remembered: undefined, level: allRead })?.id).toBe('people_projects');
  });
});

describe('what the menu remembers', () => {
  it('keeps the view in the browser and the last page of each view in the session', () => {
    expect(readRememberedWorkView()).toBeUndefined();
    rememberWorkView('agents');
    expect(readRememberedWorkView()).toBe('agents');
    expect(readLastPageOfWorkView('agents')).toBeUndefined();
    rememberPageOfWorkView('agents', 'toolkits');
    rememberPageOfWorkView('security', 'audit-trail');
    expect(readLastPageOfWorkView('agents')).toBe('toolkits');
    expect(readLastPageOfWorkView('security')).toBe('audit-trail');
  });
});
