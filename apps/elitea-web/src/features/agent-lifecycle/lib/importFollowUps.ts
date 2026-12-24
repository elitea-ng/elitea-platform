/**
 * What an import leaves for the person to do (issue 3137), read from the
 * document they imported and the server's answer:
 *  - the toolkits to connect: an import keeps a toolkit's non-secret settings
 *    only, so a toolkit that needed credentials lands unbound;
 *  - the memory seeds waiting for review (they import as pending entries);
 *  - the agents whose file configures a heartbeat schedule: the heartbeat
 *    itself is turned on per install, in the Heartbeat tab, after publishing;
 *  - the model each agent got (issue 3143): the one the file names when this
 *    install holds it, else the project's default, which the person is told.
 *
 * And the server's refusal of an invalid file (422 `import_invalid`), which
 * names the field it refused.
 */
import { EliteaApiError } from '@/shared/api/generated/mutator';

import type { EntityExportDocument } from '../api/lifecycleApi';

/** The model the server pinned one imported agent to (`ImportedAgent.model`). */
export interface ImportedAgentModelNotice {
  /** The agent's position in the answer: two agents may share a name. */
  readonly position: number;
  readonly agent: string;
  readonly model: string;
  readonly contextWindow: number | undefined;
  /** The file named no model this install holds; the agent got the project's default. */
  readonly defaulted: boolean;
  /** The model the file named, or `''`. */
  readonly requested: string;
}

export interface ImportFollowUps {
  /** `fields` are the settings the person fills in (`ImportedToolkit.dropped_settings`). */
  readonly toolkits: readonly { readonly name: string; readonly type: string; readonly fields: readonly string[] }[];
  /** Toolkits the import used from the project instead of creating them (`ImportedToolkit.reused`): their file settings were not applied (#4509). */
  readonly reusedToolkits: readonly string[];
  readonly memorySeeds: number;
  readonly heartbeatAgents: readonly string[];
  readonly models: readonly ImportedAgentModelNotice[];
}

type Rec = Record<string, unknown>;

/** A string field, or `''` for anything else. */
function text(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

function records(value: unknown): Rec[] {
  return Array.isArray(value) ? value.filter((item): item is Rec => typeof item === 'object' && item !== null) : [];
}

/**
 * The server marks each toolkit whose credentials or configuration references
 * it dropped (`needs_connection: true`, ImportedToolkit), so a toolkit list in
 * the answer is trusted: only the marked toolkits are named. Only when the
 * server answered no list is every toolkit of the file named, because the
 * import never carries credentials.
 */
function toolkitsOf(document: EntityExportDocument, result: unknown): ImportFollowUps['toolkits'] {
  const listed = (result as Rec | null | undefined)?.['toolkits'];
  // An `application` entry links an agent of the file and has no credentials to connect (#3464).
  const source = Array.isArray(listed)
    ? records(listed).filter((toolkit) => toolkit['needs_connection'] === true)
    : records(document.toolkits).filter((toolkit) => toolkit['type'] !== 'application');
  return source.map((toolkit) => {
    const dropped = toolkit['dropped_settings'];
    const fields = Array.isArray(dropped) ? dropped.filter((field): field is string => typeof field === 'string') : [];
    return { name: text(toolkit['name']), type: text(toolkit['type']), fields };
  });
}

function reusedOf(result: unknown): readonly string[] {
  return records((result as Rec | null | undefined)?.['toolkits'])
    .filter((toolkit) => toolkit['reused'] === true)
    .map((toolkit) => text(toolkit['name']));
}

function modelsOf(result: unknown): ImportFollowUps['models'] {
  return records((result as Rec | null | undefined)?.['agents']).flatMap((agent, position) => {
    const model = agent['model'];
    if (typeof model !== 'object' || model === null) return [];
    const resolved = model as Rec;
    const window = resolved['context_window'];
    return [
      {
        position,
        agent: text(agent['name']),
        model: text(resolved['name']),
        contextWindow: typeof window === 'number' && window > 0 ? window : undefined,
        defaulted: resolved['defaulted'] === true,
        requested: text(resolved['requested']),
      },
    ];
  });
}

function hasHeartbeat(entry: Rec): boolean {
  return records(entry['versions']).some((version) => {
    const proactivity = (version['meta'] as Rec | undefined)?.['proactivity'];
    return typeof proactivity === 'object' && proactivity !== null && (proactivity as Rec)['mode'] === 'heartbeat';
  });
}

export function importFollowUps(document: EntityExportDocument, result?: unknown): ImportFollowUps {
  const entries = records(document.applications);
  return {
    toolkits: toolkitsOf(document, result),
    reusedToolkits: reusedOf(result),
    memorySeeds: entries.reduce((sum, entry) => sum + records(entry['memory_seeds']).length, 0),
    heartbeatAgents: entries.filter(hasHeartbeat).map((entry) => text(entry['name'])),
    models: modelsOf(result),
  };
}

export interface ImportRefusal {
  readonly message: string;
  /** The path of the refused field, e.g. `applications[0].versions[0].meta.run_caps.max_tool_calls`. */
  readonly field: string | undefined;
  /** With a refused reuse of an existing toolkit: the file toolkit it was for (#4509). */
  readonly importUuid?: string | undefined;
}

const REUSE_REFUSALS: readonly unknown[] = ['toolkit_reuse_unavailable', 'toolkit_reuse_forbidden'];

/** The server's `import_invalid` refusal or its refusal to reuse an existing toolkit, else `undefined`. */
export function importRefusalOf(cause: unknown): ImportRefusal | undefined {
  if (!(cause instanceof EliteaApiError) || cause.failure.kind !== 'http') return undefined;
  const body = cause.failure.body as Rec | null | undefined;
  if (typeof body?.['error'] !== 'string') return undefined;
  if (REUSE_REFUSALS.includes(body['code'])) {
    return { message: body['error'], field: undefined, importUuid: typeof body['import_uuid'] === 'string' ? body['import_uuid'] : undefined };
  }
  if (body['code'] !== 'import_invalid') return undefined;
  return { message: body['error'], field: typeof body['field'] === 'string' && body['field'] !== '' ? body['field'] : undefined };
}
