/**
 * The dynamic tool catalogue of a toolkit — the two routes every tool picker
 * in this app needs, and until #440 none of them called.
 *
 *   GET  /elitea_core/toolkit_available_tools/prompt_lib/{projectId}/{toolkitId}
 *   POST /elitea_core/toolkit_discover_tools/prompt_lib/{projectId}/{toolkitType}
 *
 * Both are registered in `services/elitea-main/internal/api/router.go`
 * (`toolkitHandler.AvailableTools` / `toolkitHandler.DiscoverTools`). Neither
 * is in `api/openapi/v2.yaml`, so orval generates no hook for them. This
 * module is the hand-written client `features/toolkits/indexes/api/
 * indexesApi.ts` already sets the pattern for, and both routes are recorded
 * in `shared/api/endpoints.manifest.json` per R-A5.
 *
 * WHY `entities/`, NOT `features/toolkits/api/`. Tool pickers in BOTH
 * `features/toolkits` and `features/pipelines` need the same catalogue, and
 * `no-sideways-features` forbids one feature slice to import another.
 * `ui/test-tools/TestToolSettings.tsx` and `ui/select/LoopToolSelect.tsx`
 * read it today; the deprecated pipeline nodes still do not — see
 * `ui/nodes/deprecated/useToolNodeEditing.ts`'s own header.
 *
 * FAILURE IS NOT EMPTINESS (#381, #440). Both handlers used to answer a
 * failed database read with `200 {"tools":[],"total":0}`. They now answer
 * 500, and `eliteaFetch` throws on it. `isError` is therefore a real signal
 * and every caller must render it as its own state: an empty picker means
 * "this toolkit offers no tools", never "the read failed".
 *
 * DISCOVERY OFF IS NOT A FAULT. A deployment that leaves
 * `ELITEA_RUNTIME_TOOLKIT_DISCOVERY_ENABLED` off answers the instance route
 * 503 with one fixed body (`TOOLKIT_DISCOVERY_DISABLED_ERROR` below). Retrying
 * cannot change that, so `useToolkitTools` reports it as `isDiscoveryDisabled`
 * and the pickers draw a message without a retry button.
 *
 * ENVELOPE. `eliteaFetch<T>` resolves orval's `{data, status, headers}`
 * envelope, not the body. Typing the call as the BODY is the recurring
 * defect (#132): every field reads back `undefined` on a 200. `fetchBody`
 * below is the single unwrap point.
 */
import { useCallback, useMemo, useRef } from 'react';

import { useQuery } from '@tanstack/react-query';

import { EliteaApiError, eliteaFetch } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';

/**
 * One row of `writeJSON(w, 200, {"tools": tools, "total": len(tools)})` —
 * `toolkits.Tool` in `internal/api/v2/toolkits/handler.go:21-28`.
 *
 * Intra-slice only. No caller outside this slice names the row type: pickers
 * read `useToolkitTools().tools` and let it infer. Export it, and add it to
 * `entities/toolkit/index.ts`, when a cross-slice caller needs the name.
 */
interface ToolkitTool {
  readonly id: string;
  readonly name: string;
  readonly type: string;
  readonly description?: string;
  readonly owner_id?: string;
  readonly settings?: Readonly<Record<string, unknown>>;
}

/** The body both handlers write. `total` is `len(tools)`, carried for parity; the pickers read `tools`. */
export interface ToolkitToolsPayload {
  readonly authorization_required?: unknown;
  readonly args_schemas?: Readonly<Record<string, Readonly<Record<string, unknown>>>>;
  readonly tools?: readonly ToolkitTool[];
  readonly total?: number;
}

/** The one place the `{data, status, headers}` envelope is opened — see the module header. */
async function fetchBody<T>(url: string, options?: RequestInit): Promise<T> {
  const envelope = await eliteaFetch<{ data: T }>(url, options);
  return envelope.data;
}

/**
 * The `error` of the 503 that `Handler.AvailableTools` writes when the
 * deployment composes no toolkit discovery
 * (`services/elitea-main/internal/api/v2/toolkits/handler.go`). The same route
 * answers other 503s for a runtime fault, which retry can fix, so the match is
 * on status AND this exact body. `scripts/lib/e2e-live-assumptions.mjs`
 * (`discoveryAbsentAnswer`) matches the same body for the e2e fixtures.
 */
const TOOLKIT_DISCOVERY_DISABLED_ERROR = 'toolkit discovery unavailable';

/**
 * A tool-list read the server refused for a stated reason (issue 3954): the
 * toolkit's server could not be reached, did not answer in time, the MCP has
 * no URL. Such a body carries a `reason` beside `error`; a 500 carries no
 * reason and keeps the generic "did not load" sentence.
 *
 * The sentence is the client's own, translated, for every reason it knows;
 * the server's English sentence is the fallback for a reason it does not.
 * `retryable` is false where reading again cannot change the answer: the
 * saved settings must change first.
 */
interface ToolListFailure {
  readonly message: string;
  readonly retryable: boolean;
}

function reasonSentence(reason: string): string | undefined {
  switch (reason) {
    case 'mcp_url_missing':
      return t('entities.toolkit.toolList.mcpUrlMissing', 'This MCP has no server URL. Add the URL in the configuration and save.');
    case 'discovery_failed':
      return t('entities.toolkit.toolList.discoveryFailed', "The tools could not be listed: the toolkit's server, or a service the run needs, did not answer. Check the server URL and that the server is running, then try again.");
    case 'discovery_timeout':
      return t('entities.toolkit.toolList.discoveryTimeout', 'The tools could not be listed in time. Try again; if it persists, check that the server is running.');
    case 'invalid_toolkit_settings':
      return t('entities.toolkit.toolList.invalidSettings', "The toolkit's saved settings could not be used to list its tools. Check the settings and save the toolkit again.");
    case 'authorization_failed':
      return t('entities.toolkit.toolList.authorizationFailed', "The tools could not be listed because the toolkit's credentials were refused. Check them or log in again.");
    case 'unsupported_tool':
      return t('entities.toolkit.toolList.unsupported', "This deployment's worker cannot list the tools of this toolkit.");
    case 'discovery_busy':
      return t('entities.toolkit.toolList.busy', "The platform is busy and could not list this toolkit's tools. Try again in a moment.");
    default:
      return undefined;
  }
}

/** Reasons a read again cannot fix: the saved settings, or this deployment, must change first. */
const SETTLED_REASONS: ReadonlySet<string> = new Set([
  'mcp_url_missing',
  'invalid_toolkit_settings',
  'unsupported_tool',
  'toolkit.mcp_host_unreachable',
  'toolkit.mcp_not_tls',
  'toolkit.mcp_tls_untrusted',
]);

function listFailure(error: unknown): ToolListFailure | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http') return undefined;
  const { body } = error.failure;
  if (typeof body !== 'object' || body === null) return undefined;
  const { reason, error: sentence, support_ref: ref } = body as { readonly reason?: unknown; readonly error?: unknown; readonly support_ref?: unknown };
  if (typeof reason !== 'string') return undefined;
  const text = reasonSentence(reason) ?? (typeof sentence === 'string' && sentence !== '' ? sentence : undefined);
  if (text === undefined) return undefined;
  const reference = typeof ref === 'string' && ref !== '' ? ` ${t('entities.toolkit.toolList.supportRef', 'Support reference: {{ref}}', { ref })}` : '';
  return { message: text + reference, retryable: !SETTLED_REASONS.has(reason) };
}

function isToolkitDiscoveryDisabled(error: unknown): boolean {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http' || error.failure.status !== 503) return false;
  const { body } = error.failure;
  return typeof body === 'object' && body !== null && (body as { readonly error?: unknown }).error === TOOLKIT_DISCOVERY_DISABLED_ERROR;
}

const TOOLKIT_TOOLS_QUERY_ROOT = ['toolkits', 'tools'] as const;

/** A payload with no `tools` key is a real empty list, not a failure: the handler always writes the key, and a body that lost it still means "no tools". */
function readTools(payload: ToolkitToolsPayload | undefined): readonly ToolkitTool[] {
  return payload?.tools ?? [];
}

export interface AvailableToolsParams {
  readonly authorizationReference?: string | undefined;
  readonly projectId: string;
  readonly toolkitId: string;
}

export async function fetchAvailableTools(params: AvailableToolsParams, signal?: AbortSignal): Promise<ToolkitToolsPayload> {
  return fetchBody<ToolkitToolsPayload>(
    `/elitea_core/toolkit_available_tools/prompt_lib/${params.projectId}/${params.toolkitId}`,
    { ...(signal ? { signal } : {}), ...(params.authorizationReference ? { headers: { "X-MCP-Authorization-Reference": params.authorizationReference } } : {}) },
  );
}

export interface DiscoverToolsParams {
  readonly projectId: string;
  readonly toolkitType: string;
}

export async function discoverToolkitTools(params: DiscoverToolsParams, signal?: AbortSignal): Promise<ToolkitToolsPayload> {
  return fetchBody<ToolkitToolsPayload>(
    `/elitea_core/toolkit_discover_tools/prompt_lib/${params.projectId}/${params.toolkitType}`,
    { method: 'POST', ...(signal ? { signal } : {}) },
  );
}

export interface UseToolkitToolsParams {
  readonly getAuthorizationReference?: (() => string | undefined) | undefined;
  /** The project that owns the toolkit. An empty value disables both queries. */
  readonly projectId: string | undefined;
  /** A saved toolkit instance. Present: read its own attached tools. */
  readonly toolkitId?: string | undefined;
  /** A toolkit type. Used when there is no instance id yet — a toolkit still being created. */
  readonly toolkitType?: string | undefined;
  /** Caller-side gate, ANDed with the checks above. */
  readonly enabled?: boolean;
}

export interface UseToolkitToolsResult {
  readonly authorizationRequired?: unknown;
  readonly authorize: (reference: string) => Promise<void>;
  readonly tools: readonly ToolkitTool[];
  readonly toolNames: readonly string[];
  readonly isFetching: boolean;
  /** The read failed. Render this as its own state — never as an empty list. */
  readonly isError: boolean;
  /** The read failed because this deployment turned tool discovery off. Retrying cannot help, so show it without a retry. */
  readonly isDiscoveryDisabled: boolean;
  /** A read the server refused for a stated reason (issue 3954); `undefined` otherwise. */
  readonly failure: ToolListFailure | undefined;
  /** The read ran, succeeded, and the toolkit offers no tools. Distinct from `isError`. */
  readonly isEmpty: boolean;
  readonly refetch: () => void;
}

/**
 * Reads the tool catalogue of one toolkit.
 *
 * The instance route wins when `toolkitId` is known, because the tools
 * attached to a saved toolkit are the exact set the user may run. The type
 * route is the fallback for a toolkit that has no id yet.
 */
function referenceFor(identity: string, value: { key: string; reference: string } | undefined, fallback?: () => string | undefined): string | undefined {
  return value?.key === identity ? value.reference : fallback?.();
}
function discoveryAuthorization(payload: ToolkitToolsPayload | undefined): unknown {
  return payload?.authorization_required;
}
function discoveryIsEmpty(success: boolean, tools: readonly ToolkitTool[], payload: ToolkitToolsPayload | undefined): boolean {
  return success && tools.length === 0 && payload?.authorization_required === undefined;
}
function authorizedRemount(reference?: () => string | undefined): true | 'always' {
  return reference?.() ? 'always' : true;
}

export function useToolkitTools(params: UseToolkitToolsParams): UseToolkitToolsResult {
  const { projectId, toolkitId, toolkitType, enabled = true } = params;
  const byInstance = toolkitId !== undefined && toolkitId !== '';
  const key = byInstance ? `id:${toolkitId}` : `type:${toolkitType ?? ''}`;
  const isAddressable = projectId !== undefined && projectId !== '' && (byInstance || (toolkitType !== undefined && toolkitType !== ''));

  const authorization = useRef<{ key: string; reference: string } | undefined>(undefined);
  const identity = `${projectId ?? ""}/${key}`;
  const query = useQuery({
    queryKey: [...TOOLKIT_TOOLS_QUERY_ROOT, projectId ?? '', key],
    queryFn: ({ signal }) =>
      byInstance
        ? fetchAvailableTools({ projectId: projectId ?? '', toolkitId: toolkitId ?? '', authorizationReference: referenceFor(identity, authorization.current, params.getAuthorizationReference) }, signal)
        : discoverToolkitTools({ projectId: projectId ?? '', toolkitType: toolkitType ?? '' }, signal),
    enabled: enabled && isAddressable,
    refetchOnMount: authorizedRemount(params.getAuthorizationReference),
    retry: false,
  });

  const tools = useMemo(() => readTools(query.data), [query.data]);
  const toolNames = useMemo(() => tools.map((tool) => tool.name).filter((name) => name !== ''), [tools]);

  // A stable identity: a caller passes this straight to a retry control, and
  // a fresh closure every render would invalidate any memo it lands in.
  const { refetch: refetchQuery } = query;
  const refetch = useCallback(() => {
    void refetchQuery();
  }, [refetchQuery]);

  const authorize = useCallback(async (reference: string) => {
    if (!/^[A-Za-z0-9_-]{43}$/.test(reference)) return;
    authorization.current = { key: identity, reference };
    await refetchQuery();
  }, [identity, refetchQuery]);

  return {
    authorizationRequired: discoveryAuthorization(query.data),
    authorize,
    tools,
    toolNames,
    isFetching: query.isFetching,
    isError: query.isError,
    isDiscoveryDisabled: isToolkitDiscoveryDisabled(query.error),
    failure: listFailure(query.error),
    isEmpty: discoveryIsEmpty(query.isSuccess, tools, query.data),
    refetch,
  };
}
