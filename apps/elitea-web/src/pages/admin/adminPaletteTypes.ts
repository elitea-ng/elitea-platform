/**
 * What the admin command palette lists (issue 4202): entries in groups, each
 * with the console item that opens it and where it goes.
 */
import { t } from '@/shared/i18n';

/** The groups, in the order the palette draws them. */
export const PALETTE_GROUPS = [
  'pages',
  'tabs',
  'settings',
  'users',
  'projects',
  'models',
  'toolkits',
  'roles',
  'tokens',
] as const;

export type PaletteGroupId = (typeof PALETTE_GROUPS)[number];

/** The groups whose rows come from the list APIs, capped, with an "all results" row. */
export type PaletteEntityGroup = Extract<PaletteGroupId, 'users' | 'projects' | 'models' | 'toolkits' | 'roles' | 'tokens'>;

export const ENTITY_GROUPS: readonly PaletteEntityGroup[] = ['users', 'projects', 'models', 'toolkits', 'roles', 'tokens'];

/** Where a row goes: a route of the console, and what to show there. */
export interface PaletteTarget {
  readonly to: string;
  readonly search?: Readonly<Record<string, string>>;
  readonly hash?: string;
}

export interface PaletteEntry {
  /** Stable across answers: the recent list and the active row are keyed by it. */
  readonly key: string;
  readonly group: PaletteGroupId;
  readonly label: string;
  /** The second line: the work view of a page, the section of a field, an owner. */
  readonly detail?: string;
  /** The work view of a page entry: Home-style grouping of an empty search. */
  readonly view?: string;
  /** Text matched but not shown: a field's key, a section's id. */
  readonly extras?: readonly string[];
  /** The console item whose document level opens the entry. */
  readonly gate: string;
  readonly target: PaletteTarget;
}

/** The heading of a group. */
export function paletteGroupLabel(group: PaletteGroupId): string {
  switch (group) {
    case 'pages':
      return t('pages.admin.palette.group.pages', 'Pages');
    case 'tabs':
      return t('pages.admin.palette.group.tabs', 'Tabs');
    case 'settings':
      return t('pages.admin.palette.group.settings', 'Settings');
    case 'users':
      return t('pages.admin.palette.group.users', 'Users');
    case 'projects':
      return t('pages.admin.palette.group.projects', 'Projects');
    case 'models':
      return t('pages.admin.palette.group.models', 'Models');
    case 'toolkits':
      return t('pages.admin.palette.group.toolkits', 'Toolkit types');
    case 'roles':
      return t('pages.admin.palette.group.roles', 'Roles');
    case 'tokens':
      return t('pages.admin.palette.group.tokens', 'Tokens');
  }
}
