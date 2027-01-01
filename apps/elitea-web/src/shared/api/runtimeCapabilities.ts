import { useContext } from 'react';

import { QueryClient, QueryClientContext } from '@tanstack/react-query';

import { useGetRuntimeCapabilities } from '@/shared/api/generated/toolkits/toolkits';
import type { RuntimeCapabilities } from '@/shared/api/generated/model';
import { parseObjectId, type ProjectId } from '@elitea/client-core/ids';

const standaloneClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

/**
 * Which worker this deployment runs, and what it cannot do (#865, #866).
 *
 * Kept `shared/`, not feature-local: `features/agents` (the internal-tool
 * toggles, `features/agents/lib/internalTools.ts`) and `features/toolkits`
 * (the toolkit type picker, `ToolkitTypeSelector.tsx`) both need it, and
 * `no-sideways-features` forbids one feature importing the other's hooks —
 * the same reason `useIsMcpVisible` documents for staying feature-local
 * versus this module's cross-feature placement.
 *
 * Before this endpoint existed, neither surface had any signal for which
 * worker was deployed at all. A toolkit type the worker could not
 * build was OMITTED from the type picker with no explanation
 * (`toolkitTypeMenuEntries`'s `metadata['hidden'] !== true` filter), and an
 * internal tool the worker could not run answered as if nothing had
 * happened. This hook is what both surfaces now read instead.
 */
export function useRuntimeCapabilities(projectId?: ProjectId): RuntimeCapabilities | undefined {
  // The app always mounts a provider; a surface rendered on its own (the
  // pipeline add-node menu in a unit test) reads through this private client
  // instead of throwing.
  //
  // Client contract 1.147: with a project the answer is about that project of the caller (an image model the
  // project holds itself turns image generation on). A project that is not a GUID (an old number a stale page still holds) is no project and is never sent.
  const project = parseObjectId(projectId) ?? undefined;
  const params = project === undefined ? undefined : { project_id: project };
  const client = useContext(QueryClientContext) ?? standaloneClient;
  const projectQuery = useGetRuntimeCapabilities(params, { query: { enabled: params !== undefined } }, client);
  // A member whose role cannot read the project's configuration is refused the project's answer; they still get the
  // deployment's, so no tool flag falls back to its default because the project asked.
  const deploymentQuery = useGetRuntimeCapabilities(undefined, { query: { enabled: params === undefined || projectQuery.isError } }, client);
  const query = params !== undefined && !projectQuery.isError ? projectQuery : deploymentQuery;
  // Same unwrap contract useIsMcpVisible.ts documents: `eliteaFetch` throws
  // rather than resolving with the error-envelope variant `.data.data`'s
  // declared type still carries, so the cast below is never reached on the
  // error branch in practice.
  return query.data?.data as RuntimeCapabilities | undefined;
}

/**
 * Whether the CONFIGURED worker runs one of the toggleable internal chat
 * tools (`features/agents/lib/internalTools.ts`'s `INTERNAL_TOOLS_LIST`
 * names) for real, per #866. What the Rust worker skips (`image_generation`,
 * `internal_mcp`, `swarm`) reads unavailable.
 *
 * Returns `true` — available — for a tool name this deployment's
 * capabilities response does not mention at all (any tool this endpoint has
 * not been taught yet) and while the query has
 * not resolved, matching this app's existing "unset means offered, not
 * withheld" convention (`ToolkitCapabilitySource`'s own nil case, the
 * generated `metadata.hidden` default) — never disable a toggle on missing
 * data.
 */
export function isInternalToolAvailable(
  capabilities: RuntimeCapabilities | undefined,
  toolName: string,
): boolean {
  const available = capabilities?.internal_tools?.[toolName];
  return available ?? true;
}

/** The set of catalogued toolkit type keys the configured worker cannot build (#865). Empty — never withholding a type — while the query has not resolved. */
export function hiddenToolkitTypes(capabilities: RuntimeCapabilities | undefined): ReadonlySet<string> {
  return new Set(capabilities?.hidden_toolkit_types ?? []);
}

const LEGACY_INTERNAL_MCP_ALIASES: ReadonlySet<string> = new Set([
  'skills_builder',
  'project_context_builder',
  'skill_builder',
  'elitea_builder',
]);

/**
 * Normalizes stored `meta.internal_tools` entries, folding legacy separate
 * builder aliases into the unified `internal_mcp` toggle without duplicates.
 */
export function normalizeInternalToolNames(raw: unknown): string[] {
  if (!Array.isArray(raw)) return [];
  const seen = new Set<string>();
  const normalizedTools: string[] = [];
  for (const entry of raw) {
    if (typeof entry !== 'string') continue;
    const canonical = LEGACY_INTERNAL_MCP_ALIASES.has(entry) ? 'internal_mcp' : entry;
    if (!seen.has(canonical)) {
      seen.add(canonical);
      normalizedTools.push(canonical);
    }
  }
  return normalizedTools;
}

/**
 * Whether the deployment serves a code sandbox, so a pipeline's Code node can
 * run (#3780). `code_sandbox_languages` is an empty list when it does not.
 * Returns `true` while the query has not resolved and when the list is absent:
 * never withhold a node on missing data (the "unset means offered" rule above).
 */
export function isCodeSandboxAvailable(capabilities: RuntimeCapabilities | undefined): boolean {
  // Main only withholds the sandbox from a deployment that states the Rust
  // worker; any other worker reports an empty list but is not refused.
  if (capabilities?.worker !== 'rust') return true;
  const languages = capabilities.code_sandbox_languages;
  return languages === undefined || languages.length > 0;
}

/**
 * Whether the chat's Auto-discovery (the Orchestrator toggle) is available for
 * the project the capabilities were asked about. `true` while the query has
 * not resolved and when the deployment states no answer: never withhold the
 * toggle on missing data (the "unset means offered" rule above).
 */
export function isChatDiscoveryAvailable(capabilities: RuntimeCapabilities | undefined): boolean {
  return capabilities?.chat_discovery?.available ?? true;
}
