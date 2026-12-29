import type { ApplicationVersionDetail } from '@/shared/api/generated/model';

/**
 * Port of `apps/elitea-ui/src/[fsd]/entities/compare-versions/lib/`
 * (`compareVersions.constants.js` + `compareVersions.helpers.js`) — the data
 * reshaping behind the side-by-side version diff.
 *
 * **The version data this needs is already served.** `GET /elitea_core/
 * version/prompt_lib/{projectId}/{applicationId}/{versionId}` is a generated
 * operation (`shared/api/generated/applications`'s
 * `getApplicationVersionDetail`) and returns `instructions`,
 * `welcome_message`, `conversation_starters` and `tools` on every version —
 * every field the three steps below compare. The version LIST the picker
 * reads is what the agent editor already fetched. Nothing new is added to
 * the contract.
 *
 * `extractSkillCompareData` is NOT ported: it reads
 * `versionDetail.version_details.instructions` off a SKILL version, and no
 * skill editor mounts a compare affordance in this app. Whichever unit
 * mounts one should add it there.
 */

export interface CompareStep {
  readonly key: 'instructions' | 'user-interaction' | 'tools-skills';
  readonly label: string;
}

export const AGENT_COMPARE_STEPS: readonly CompareStep[] = [
  { key: 'instructions', label: 'Instructions' },
  { key: 'user-interaction', label: 'User Interaction' },
  { key: 'tools-skills', label: 'Tools & Skills' },
];

/** One attached tool/skill/agent/pipeline, flattened for matching across two versions. */
export interface CompareDependency {
  readonly id: string;
  readonly name: string;
  readonly entityType: string;
  readonly description?: string | undefined;
  /** "Keep ready" of the link (ADR-0073): its definitions are always sent to the model. */
  readonly keepReady: boolean;
}

export interface AgentCompareData {
  readonly instructions: string;
  readonly welcomeMessage: string;
  readonly conversationStarters: readonly string[];
  readonly tools: readonly CompareDependency[];
  /** The built-in modules the version keeps ready (`meta.keep_ready_modules`). */
  readonly keepReadyModules: readonly string[];
}

type ToolRef = NonNullable<ApplicationVersionDetail['tools']>[number];

/**
 * The kind of attachment, from the tool itself. An `application` tool is an
 * AGENT unless its `agent_type` says pipeline; a skill or an MCP connection
 * names its own kind; anything else is a toolkit.
 *
 * Never the row's `entity_type` (issue 3467): on a version read that is
 * `entity_tool_mapping.entity_type`, the OWNER of the attachment (`agent`
 * for every toolkit on an agent version), so every toolkit read "agent".
 */
function resolveToolEntityType(tool: Record<string, unknown>): string {
  const type = typeof tool['type'] === 'string' ? tool['type'] : '';
  if (type === 'application') return tool['agent_type'] === 'pipeline' ? 'pipeline' : 'agent';
  // `skill` is never an owner value, so on `entity_type` it does name the kind.
  if (type === 'skill' || tool['entity_type'] === 'skill') return 'skill';
  return isMcpTool(tool, type) ? 'mcp' : 'toolkit';
}

/** The same MCP test the Tools panel's card applies (`useToolOptions`): the type, or the row's `meta.mcp` flag. */
function isMcpTool(tool: Record<string, unknown>, type: string): boolean {
  if (type === 'mcp' || type.startsWith('mcp_')) return true;
  const meta = tool['meta'];
  return meta !== null && typeof meta === 'object' && (meta as Record<string, unknown>)['mcp'] === true;
}

/** An id is a string; anything else is not an id. */
function idText(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

/**
 * What the attachment points at, so the same dependency on two versions
 * pairs into one row. An `application` tool is the APPLICATION
 * (`settings.application_id`); a toolkit is the toolkit INSTANCE
 * (`tool_id`; issue 3467). The row id is the fallback for a row that carries
 * neither.
 */
function resolveToolId(tool: Record<string, unknown>): string {
  if (tool['type'] === 'application') {
    const settings = tool['settings'];
    const applicationId =
      settings !== null && typeof settings === 'object' ? (settings as Record<string, unknown>)['application_id'] : undefined;
    const text = idText(applicationId);
    if (text !== '') return text;
  }
  const toolkitId = tool['type'] === 'application' ? '' : idText(tool['tool_id']);
  return toolkitId !== '' ? toolkitId : idText(tool['id']);
}

function toDependency(tool: ToolRef): CompareDependency {
  const record = tool as unknown as Record<string, unknown>;
  const description = record['description'];
  return {
    id: resolveToolId(record),
    name: typeof record['name'] === 'string' ? record['name'] : '',
    entityType: resolveToolEntityType(record),
    keepReady: record['keep_ready'] === true,
    ...(typeof description === 'string' ? { description } : {}),
  };
}

function keepReadyModulesOf(versionDetail: ApplicationVersionDetail | undefined): string[] {
  const listed = (versionDetail?.meta as Record<string, unknown> | undefined)?.['keep_ready_modules'];
  return Array.isArray(listed) ? listed.filter((name): name is string => typeof name === 'string') : [];
}

export function extractAgentCompareData(versionDetail: ApplicationVersionDetail | undefined): AgentCompareData {
  const starters = versionDetail?.conversation_starters;
  return {
    instructions: versionDetail?.instructions ?? '',
    welcomeMessage: versionDetail?.welcome_message ?? '',
    conversationStarters: Array.isArray(starters) ? starters.filter((entry): entry is string => typeof entry === 'string') : [],
    tools: (versionDetail?.tools ?? []).map(toDependency),
    keepReadyModules: keepReadyModulesOf(versionDetail),
  };
}

export interface MatchedDependency {
  readonly key: string;
  readonly left: CompareDependency | null;
  readonly right: CompareDependency | null;
}

/**
 * Pairs the two versions' attachments by `entityType:id`, keeping one row per
 * distinct dependency so the two columns line up: a row present on one side
 * only is the diff.
 */
export function matchDependencies(
  leftTools: readonly CompareDependency[],
  rightTools: readonly CompareDependency[],
): MatchedDependency[] {
  const keyOf = (dependency: CompareDependency): string => `${dependency.entityType}:${dependency.id}`;
  const keys = [...new Set([...leftTools.map(keyOf), ...rightTools.map(keyOf)])];
  return keys.map((key) => ({
    key,
    left: leftTools.find((dependency) => keyOf(dependency) === key) ?? null,
    right: rightTools.find((dependency) => keyOf(dependency) === key) ?? null,
  }));
}

/** Newest first — the order the compare picker offers versions in. */
export function sortVersionsNewestFirst<T extends { readonly created_at?: string | undefined }>(
  versions: readonly T[],
): T[] {
  return [...versions].sort((first, second) => {
    const firstTime = Date.parse(first.created_at ?? '');
    const secondTime = Date.parse(second.created_at ?? '');
    // A version with no timestamp sorts last rather than poisoning the
    // comparison with NaN (which would leave the array order undefined).
    if (Number.isNaN(firstTime)) return Number.isNaN(secondTime) ? 0 : 1;
    if (Number.isNaN(secondTime)) return -1;
    return secondTime - firstTime;
  });
}
