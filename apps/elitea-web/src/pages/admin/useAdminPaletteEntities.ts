/**
 * The palette's entity groups (issue 4202): users, projects, models, toolkit
 * types, roles and tokens, through the lists the console already reads.
 *
 * A group is QUERIED only when the capability document opens the page that
 * owns it and the term has two characters: a persona with only Security items
 * sends no request to the Users, Models or Configuration APIs. Users, projects
 * and models are searched by the server (`search` / `q`); toolkit types, roles
 * and tokens are filtered here over the list their page already caches.
 */
import { useGetAccessRoleDefinitions, useListAdministrationAccessTokens } from '@/shared/api/generated/admin/admin';
import type { AccessRoleDefinition, AdministrationAccessToken } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { visibleAccessTabs } from './accessTabs';
import { definitionLabel } from './AccessRoles';
import { ADMIN_ITEM } from './adminItemIds';
import { itemIsOpen } from './adminPaletteStatic';
import { rankMatches } from './adminPaletteMatch';
import type { PaletteEntityGroup, PaletteEntry, PaletteTarget } from './adminPaletteTypes';
import type { ConsoleItemLevel } from './adminConsoleAreas';
import { useAdminLlmModels } from './api/adminLlmProxyApi';
import { useAdminProjects } from './api/adminProjectsApi';
import { useAdminToolkitTypes } from './api/adminToolkitTypesApi';
import { useAdminUsers } from './api/adminUsersApi';
import type { HoldsAction } from './breakGlassPermissions';

/** Rows a group shows. */
const ENTITY_ROWS = 5;
/** One more than shown, so a group knows there are more. */
const FETCH_ROWS = ENTITY_ROWS + 1;
/** Tokens are filtered here: the first page is the cached one's reach. */
const TOKEN_FETCH_LIMIT = 100;

export interface EntityGroupResult {
  readonly group: PaletteEntityGroup;
  readonly entries: readonly PaletteEntry[];
  /** Where the "all results" row goes: the owning page, prefilled where it has a search box. */
  readonly all: PaletteTarget;
  readonly pending: boolean;
}

export interface EntityArgs {
  readonly open: boolean;
  /** The debounced, trimmed query; `''` below two characters. */
  readonly term: string;
  readonly itemLevel: ConsoleItemLevel;
  readonly holds: HoldsAction;
}

function entry(
  group: PaletteEntityGroup,
  id: string | number,
  label: string,
  gate: string,
  target: PaletteTarget,
  detail?: string,
): PaletteEntry {
  return { key: `${group}:${String(id)}`, group, label, gate, target, ...(detail === undefined || detail === '' ? {} : { detail }) };
}

function useUsers(enabled: boolean, term: string): EntityGroupResult {
  const query = useAdminUsers({ limit: FETCH_ROWS, offset: 0, search: term }, { enabled });
  const entries = (enabled ? (query.data?.rows ?? []) : []).slice(0, ENTITY_ROWS).map((row) => {
    const label = row.name !== '' ? row.name : row.email;
    return entry('users', row.id, label, ADMIN_ITEM.users, { to: '/users', search: { q: label } }, row.name !== '' ? row.email : '');
  });
  return { group: 'users', entries, all: { to: '/users', search: { q: term } }, pending: enabled && query.isFetching };
}

function useProjects(enabled: boolean, term: string): EntityGroupResult {
  const query = useAdminProjects({ limit: FETCH_ROWS, offset: 0, search: term }, { enabled });
  const entries = (enabled ? (query.data?.rows ?? []) : []).slice(0, ENTITY_ROWS).map((row) =>
    entry('projects', row.id, row.name, ADMIN_ITEM.projects, { to: '/projects', search: { q: row.name } }, row.owner_name),
  );
  return { group: 'projects', entries, all: { to: '/projects', search: { q: term } }, pending: enabled && query.isFetching };
}

function useModels(enabled: boolean, term: string): EntityGroupResult {
  const query = useAdminLlmModels('24h', term, { enabled });
  const entries = (enabled ? (query.data?.items ?? []) : []).slice(0, ENTITY_ROWS).map((row) =>
    entry('models', row.id, row.model_name, ADMIN_ITEM.modelsPricing, { to: '/models/pricing', search: { q: row.model_name } }, row.provider),
  );
  return { group: 'models', entries, all: { to: '/models/pricing', search: { q: term } }, pending: enabled && query.isFetching };
}

function useToolkits(enabled: boolean, term: string): EntityGroupResult {
  const query = useAdminToolkitTypes({ enabled });
  const matched = rankMatches(term, (enabled ? query.data?.types : undefined) ?? [], (row) => ({ title: row.label, extras: [row.type, row.category] }));
  const entries = matched
    .slice(0, ENTITY_ROWS)
    .map((row) => entry('toolkits', row.type, row.label, ADMIN_ITEM.toolkits, { to: '/toolkits' }, row.category));
  return { group: 'toolkits', entries, all: { to: '/toolkits' }, pending: enabled && query.isFetching };
}

function roleRows(response: { readonly status: number; readonly data?: unknown }): readonly AccessRoleDefinition[] {
  return response.status === 200 ? ((response.data as { roles: readonly AccessRoleDefinition[] }).roles) : [];
}

function useRoles(enabled: boolean, term: string): EntityGroupResult {
  const target: PaletteTarget = { to: '/access', search: { tab: 'roles' } };
  const query = useGetAccessRoleDefinitions({ query: { enabled, select: roleRows } });
  const matched = rankMatches(term, (enabled ? query.data : undefined) ?? [], (role) => ({ title: definitionLabel(role), extras: [role.name] }));
  const entries = matched
    .slice(0, ENTITY_ROWS)
    .map((role) => entry('roles', role.name, definitionLabel(role), ADMIN_ITEM.access, target));
  return { group: 'roles', entries, all: target, pending: enabled && query.isFetching };
}

function tokenRows(response: { readonly status: number; readonly data?: unknown }): readonly AdministrationAccessToken[] {
  return response.status === 200 ? ((response.data as { rows: readonly AdministrationAccessToken[] }).rows) : [];
}

function useTokens(enabled: boolean, term: string): EntityGroupResult {
  const target: PaletteTarget = { to: '/access', search: { tab: 'tokens' } };
  const query = useListAdministrationAccessTokens(
    { limit: TOKEN_FETCH_LIMIT, offset: 0 },
    { query: { enabled, select: tokenRows } },
  );
  const unnamed = t('pages.admin.access.tokens.unnamed', 'Unnamed token');
  const matched = rankMatches(term, (enabled ? query.data : undefined) ?? [], (token) => ({
    title: token.name ?? unnamed,
    extras: [token.owner_name, token.owner_email],
  }));
  const entries = matched
    .slice(0, ENTITY_ROWS)
    .map((token) =>
      entry('tokens', token.id, token.name ?? unnamed, ADMIN_ITEM.access, target, token.owner_name === '' ? token.owner_email : token.owner_name),
    );
  return { group: 'tokens', entries, all: target, pending: enabled && query.isFetching };
}

/** The groups that have rows or are still being asked, in group order. */
export function useAdminPaletteEntities({ open, term, itemLevel, holds }: EntityArgs): readonly EntityGroupResult[] {
  const asking = open && term !== '';
  const opens = (itemId: string): boolean => asking && itemIsOpen(itemLevel, itemId);
  const accessTabs = visibleAccessTabs(holds);
  const groups = [
    useUsers(opens(ADMIN_ITEM.users), term),
    useProjects(opens(ADMIN_ITEM.projects), term),
    useModels(opens(ADMIN_ITEM.modelsPricing), term),
    useToolkits(opens(ADMIN_ITEM.toolkits), term),
    useRoles(opens(ADMIN_ITEM.access) && accessTabs.includes('roles'), term),
    useTokens(opens(ADMIN_ITEM.access) && accessTabs.includes('tokens'), term),
  ];
  return groups.filter((group) => group.entries.length > 0 || group.pending);
}
