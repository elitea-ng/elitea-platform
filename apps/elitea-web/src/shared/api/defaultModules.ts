/**
 * Default Modules (#3716, #3717): which internal tools a NEW chat or a NEW
 * agent starts with.
 *
 * WHERE THEY LIVE. In the caller's own profile, as v1 kept them: one boolean
 * per module and surface in `social_users.personalization` (`GET`/`PUT
 * /social/author`), `default_<tool>_enabled` for chats and
 * `default_agent_<tool>_enabled` for agents. `personalization` is a free-form
 * object in the contract, so no new endpoint is needed. The values are the
 * user's: Settings › General shows them in the selected project, but a
 * teammate's choice never changes another member's chats.
 *
 * ABSENT IS OFF. A user who never opened the section gets no module switched
 * on, which is what a new chat and a new agent did before the section
 * existed. The old Agent & Pipeline Builder switch's
 * `default_internal_mcp_enabled` is not read (see `defaultModuleKey`).
 *
 * WHY THE WHOLE BLOB IS SENT. The PUT replaces `personalization` outright,
 * so {@link buildDefaultModuleUpdate} spreads the fetched blob under the one
 * changed key (the same rule `features/settings`' profile form follows).
 */
import { useMemo } from 'react';

import type { QueryClient } from '@tanstack/react-query';

import { getGetCurrentAuthorQueryOptions, useGetCurrentAuthor } from './generated/social/social';
import { unwrapBody } from './unwrap';

/**
 * The modules the section lists, in v1's order (`DefaultModulesSettings.jsx`'s
 * `MODULE_ORDER`). `internal_mcp` is v1's Elitea Builder, called Agent &
 * Pipeline Builder here. `web_search` is the Web search module (Main turns it
 * into a `web` toolkit when a run starts): it keeps v1's keys
 * `default_web_search_enabled` and `default_agent_web_search_enabled`, so a
 * `true` a person stored there takes effect for their new chats and agents as
 * soon as a search provider is connected, with no click (`seedableDefaultModules`
 * drops it while none is). Everyone else stays off: absent is off.
 */
export const DEFAULT_MODULE_ORDER: readonly string[] = [
  'image_generation',
  'web_search',
  'data_analysis',
  'internal_mcp',
  'ask_user',
  'planner',
  'pyodide',
  'swarm',
];

export type DefaultModuleSurface = 'chat' | 'agent';

/**
 * Agent & Pipeline Builder (`internal_mcp`) is stored under v1's current name
 * for the same module, `elitea_builder`. NOT under
 * `default_internal_mcp_enabled`, which the old standalone switch wrote: that
 * switch read ON when absent and applied to nothing, so many stored values
 * are not a choice anyone made for new chats. A fresh key starts everyone
 * off, as the rest of the table does.
 */
const STORED_NAME: Readonly<Record<string, string>> = { internal_mcp: 'elitea_builder' };

/** The `personalization` key holding one module's default on one surface. */
export function defaultModuleKey(toolName: string, surface: DefaultModuleSurface): string {
  const stored = STORED_NAME[toolName] ?? toolName;
  return surface === 'chat' ? `default_${stored}_enabled` : `default_agent_${stored}_enabled`;
}

interface AuthorWithPersonalization {
  readonly name?: string;
  readonly description?: string;
  readonly avatar?: string;
  readonly personalization?: unknown;
}

function readPersonalization(author: AuthorWithPersonalization | undefined): Record<string, unknown> {
  const raw = author?.personalization;
  return typeof raw === 'object' && raw !== null && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};
}

/** Whether one switch is on: only a stored `true` is. */
export function isDefaultModuleOn(
  author: AuthorWithPersonalization | undefined,
  toolName: string,
  surface: DefaultModuleSurface,
): boolean {
  return readPersonalization(author)[defaultModuleKey(toolName, surface)] === true;
}

/** The modules switched on for a surface, in {@link DEFAULT_MODULE_ORDER}. */
export function enabledDefaultModules(
  author: AuthorWithPersonalization | undefined,
  surface: DefaultModuleSurface,
): string[] {
  return DEFAULT_MODULE_ORDER.filter((name) => isDefaultModuleOn(author, name, surface));
}

/**
 * The defaults a new chat or agent is seeded with: only modules this
 * deployment offers AND can run (`offered`, `useAvailableInternalTools`'
 * answer). A default for a tool the deployment cannot run would be a module
 * switched on that never runs.
 */
export function seedableDefaultModules(
  defaults: readonly string[],
  offered: readonly { readonly name: string; readonly available: boolean }[],
): string[] {
  return defaults.filter((name) => offered.some((tool) => tool.name === name && tool.available));
}

/** The full `PUT /social/author` body for one switch: every other key carried forward. */
export function buildDefaultModuleUpdate(
  author: AuthorWithPersonalization | undefined,
  key: string,
  enabled: boolean,
): { name?: string; description?: string; avatar?: string; personalization: Record<string, unknown> } {
  return {
    ...(author?.name === undefined ? {} : { name: author.name }),
    ...(author?.description === undefined ? {} : { description: author.description }),
    ...(author?.avatar === undefined ? {} : { avatar: author.avatar }),
    personalization: { ...readPersonalization(author), [key]: enabled },
  };
}

/** The signed-in user's profile as the Default Modules readers need it (`undefined` until it is read). */
export function useAuthorPersonalization(enabled = true): AuthorWithPersonalization | undefined {
  const { data } = useGetCurrentAuthor({ query: { enabled } });
  return unwrapBody(data) as AuthorWithPersonalization | undefined;
}

/** The same defaults for a send that comes before the profile is read; no modules when it cannot be read, as the menu then shows. */
export async function fetchDefaultModules(queryClient: QueryClient, surface: DefaultModuleSurface): Promise<readonly string[]> {
  try {
    const response = await queryClient.query({ ...getGetCurrentAuthorQueryOptions(), staleTime: 'static' });
    return enabledDefaultModules(unwrapBody(response) as AuthorWithPersonalization | undefined, surface);
  } catch {
    return [];
  }
}

/**
 * The modules a new chat (`'chat'`) or a new agent (`'agent'`) starts with;
 * `undefined` until the profile is read. `enabled: false` reads nothing (an
 * existing conversation needs no defaults).
 */
export function useDefaultModules(surface: DefaultModuleSurface, enabled = true): readonly string[] | undefined {
  const author = useAuthorPersonalization(enabled);
  const key = author === undefined ? undefined : enabledDefaultModules(author, surface).join(',');
  return useMemo(() => (key === undefined ? undefined : key.split(',').filter((name) => name !== '')), [key]);
}
