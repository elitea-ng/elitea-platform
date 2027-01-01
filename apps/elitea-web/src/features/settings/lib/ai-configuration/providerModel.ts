/**
 * The AI Providers page as data. Pure functions only, so the page's rules
 * (where a model comes from, why it cannot be edited, what a status means,
 * which models hang under which provider) are checked without a router or a
 * server.
 *
 * Two kinds of configuration meet here:
 *  - a PROVIDER is a connection row of the section `ai_credentials`
 *    (`open_ai`, `anthropic`, `vllm` ...): an address and a key;
 *  - a MODEL is a row of one purpose section (`llm`, `embedding`,
 *    `image_generation`, `asr`, `tts`) that names its provider by title in
 *    `data.ai_credentials.elitea_title`.
 */
import type { StoredConnectionHealth } from './useStoredConnectionHealth';
import { toConfigurationId } from './useStoredConnectionHealth';
import { getConfigurationDisplayName, getIconTypeKey } from './configuration.helpers';

/** The purposes a model can have, in the order the page lists them. */
export type Purpose = 'llm' | 'embedding' | 'image_generation' | 'asr' | 'tts';

export const PURPOSES: readonly Purpose[] = ['llm', 'embedding', 'image_generation', 'asr', 'tts'];

/** Where a row is defined: this project, another project that shares it, or the platform's public project. */
export type Origin = 'own' | 'shared' | 'platform';

/** Why a row cannot be edited here. */
type ReadOnlyReason = 'permission' | 'origin';

export type RowStatus = 'ready' | 'checking' | 'failed' | 'unusable' | 'unchecked';

/** The icon family of a provider type; `DEFAULT` has no mark. */
type ProviderKey =
  | 'VERTEX_AI'
  | 'AI_DIAL'
  | 'OPEN_AI'
  | 'CLAUDE'
  | 'OLLAMA'
  | 'AMAZON_BEDROCK'
  | 'AMAZON'
  | 'HUGGING_FACE'
  | 'CHROMA'
  | 'AZURE'
  | 'DEFAULT';

/** Brand names are not translated; a provider type the page does not know shows its own type word. */
const TYPE_LABELS: Readonly<Record<string, string>> = {
  open_ai: 'OpenAI',
  azure_open_ai: 'Azure OpenAI',
  open_ai_azure: 'Azure OpenAI',
  ai_dial: 'AI DIAL',
  amazon_bedrock: 'Amazon Bedrock',
  vertex_ai: 'Google Vertex AI',
  ollama: 'Ollama',
  anthropic: 'Anthropic',
  vllm: 'vLLM',
};

function typeLabelOf(type: string): string {
  return TYPE_LABELS[type] ?? type.split('_').filter(Boolean).map((word) => word.charAt(0).toUpperCase() + word.slice(1)).join(' ');
}

interface RowBase {
  readonly id: string;
  readonly name: string;
  readonly origin: Origin;
  readonly ownerProjectId: string;
  readonly status: RowStatus;
  /** The provider's own words for a failed check. */
  readonly statusMessage?: string;
  readonly editable: boolean;
  readonly readOnlyReason?: ReadOnlyReason;
}

export interface ModelRow extends RowBase {
  /** The model's own name, as the catalogue and the defaults know it. */
  readonly modelName: string;
  readonly purpose: Purpose;
  /** `elitea_title` of the provider it names; empty when it names none. */
  readonly providerRef: string;
  readonly isDefault: boolean;
  readonly tiers: readonly ('high' | 'low')[];
  /** No other model of its purpose is visible to the project. */
  readonly onlyOfPurpose: boolean;
  /** Capability keys the catalogue declares (`function_calling`, `vision` ...). */
  readonly capabilities: readonly string[];
  /** Another model holds this one's name and is used instead; absent when this one is used or nothing is known. */
  readonly shadowedBy?: ShadowedBy;
}

/** The model that holds a name instead of the row, and whether it is the platform's. */
export interface ShadowedBy {
  readonly name: string;
  readonly shared: boolean;
}

export interface ProviderRow extends RowBase {
  readonly elitea_title: string;
  readonly type: string;
  readonly typeLabel: string;
  readonly iconKey: ProviderKey;
  /** The host of the provider's address, when it has one and it is not a secret. */
  readonly endpoint?: string;
}

export interface ProviderGroup {
  /** The title models name the provider by; empty for the group of models that name none. */
  readonly key: string;
  /** Absent when a model names a provider that this project cannot see, or none. */
  readonly provider?: ProviderRow;
  readonly models: readonly ModelRow[];
  readonly needAttention: number;
}

export interface BuildInput {
  readonly configurationsBySection: Readonly<Record<string, readonly Record<string, unknown>[]>>;
  readonly projectId: string;
  readonly publicProjectId: string;
  readonly canEdit: boolean;
  readonly health: Readonly<Record<string, StoredConnectionHealth>>;
  /** Per purpose, the default as `name<<>>projectId`. */
  readonly defaultValues: Readonly<Partial<Record<Purpose, string>>>;
  /** `name<<>>projectId` of a catalogue model to the capability keys it declares. */
  readonly capabilitiesByModel: ReadonlyMap<string, readonly string[]>;
  /** `name<<>>projectId` of a catalogue model to the model that holds its name instead. */
  readonly shadowedByModel?: ReadonlyMap<string, ShadowedBy>;
}

/**
 * What the catalogue says about a model another row has pushed aside. An older
 * server sends nothing, and a malformed answer is read as nothing: the row is
 * then drawn without a note, as it always was.
 */
export function shadowedByOf(model: { readonly shadowed_by?: unknown }): ShadowedBy | undefined {
  const by = model.shadowed_by;
  if (typeof by !== 'object' || by === null) return undefined;
  const record = by as Readonly<Record<string, unknown>>;
  const name = record['name'];
  if (typeof name !== 'string' || name.trim() === '') return undefined;
  return { name, shared: record['shared'] === true };
}

/** The catalogue's marks, keyed as the page keys a model: `name<<>>projectId`. */
export function shadowedByKey(
  items: readonly { readonly name: string; readonly project_id: unknown; readonly shadowed_by?: unknown }[],
): Map<string, ShadowedBy> {
  const marks = new Map<string, ShadowedBy>();
  for (const item of items) {
    const shadowed = shadowedByOf(item);
    if (shadowed !== undefined) marks.set(`${item.name}<<>>${String(item.project_id)}`, shadowed);
  }
  return marks;
}

/** A string or a number as text; anything else is not a value. */
const textOf = (value: unknown): string => (typeof value === 'string' || typeof value === 'number' ? String(value) : '');

const norm = (value: unknown): string => textOf(value).trim().toLowerCase();

export function originOf(ownerProjectId: unknown, projectId: string, publicProjectId: string): Origin {
  const owner = norm(ownerProjectId);
  if (owner !== '' && owner === norm(projectId)) return 'own';
  if (owner !== '' && owner === norm(publicProjectId)) return 'platform';
  return 'shared';
}

/** The live check, when there is one, wins over what the server stored. */
function liveStatusOf(health: StoredConnectionHealth | undefined): RowStatus | undefined {
  if (health?.status === 'checking') return 'checking';
  if (health?.status === 'ok') return 'ready';
  if (health?.status === 'unsupported') return 'unchecked';
  return undefined;
}

export function statusOf(
  configuration: Readonly<Record<string, unknown>>,
  health: StoredConnectionHealth | undefined,
): { readonly status: RowStatus; readonly message?: string } {
  if (health?.status === 'failed') {
    return health.message === undefined ? { status: 'failed' } : { status: 'failed', message: health.message };
  }
  const usable = health?.statusOk ?? configuration['status_ok'] !== false;
  if (!usable) return { status: 'unusable' };
  /* The stored flag says the server did not refuse the row, not that the provider answered: only a live check says "ready". */
  return { status: liveStatusOf(health) ?? 'unchecked' };
}

function readOnlyReasonOf(origin: Origin, canEdit: boolean): ReadOnlyReason | undefined {
  if (origin !== 'own') return 'origin';
  return canEdit ? undefined : 'permission';
}

function baseOf(configuration: Record<string, unknown>, input: BuildInput): RowBase | undefined {
  const id = toConfigurationId(configuration['id']);
  if (id === '') return undefined;
  const ownerProjectId = textOf(configuration['project_id']);
  const origin = originOf(ownerProjectId, input.projectId, input.publicProjectId);
  const { status, message } = statusOf(configuration, input.health[id]);
  const reason = readOnlyReasonOf(origin, input.canEdit);
  return {
    id,
    name: getConfigurationDisplayName(configuration),
    origin,
    ownerProjectId,
    status,
    ...(message === undefined ? {} : { statusMessage: message }),
    editable: reason === undefined,
    ...(reason === undefined ? {} : { readOnlyReason: reason }),
  };
}

/** The title a model names its provider by: `data.ai_credentials.elitea_title`, or the older `alita_title`. */
export function providerRefOf(data: Readonly<Record<string, unknown>>): string {
  const ref = data['ai_credentials'];
  if (typeof ref === 'string') return ref;
  if (typeof ref !== 'object' || ref === null) return '';
  const record = ref as Readonly<Record<string, unknown>>;
  const title = record['elitea_title'] ?? record['alita_title'];
  return typeof title === 'string' ? title : '';
}

function endpointOf(data: Readonly<Record<string, unknown>>): string | undefined {
  const raw = data['api_base'];
  if (typeof raw !== 'string' || raw.trim() === '') return undefined;
  try {
    return new URL(raw).host;
  } catch {
    return undefined;
  }
}

function toProvider(configuration: Record<string, unknown>, input: BuildInput): ProviderRow | undefined {
  const base = baseOf(configuration, input);
  if (base === undefined) return undefined;
  const data = (configuration['data'] ?? {}) as Record<string, unknown>;
  const type = textOf(configuration['type']);
  const endpoint = endpointOf(data);
  return {
    ...base,
    elitea_title: textOf(configuration['elitea_title']),
    type,
    typeLabel: typeLabelOf(type),
    iconKey: getIconTypeKey(configuration['name'] as string | undefined, type, configuration['label'] as string | undefined) as ProviderKey,
    ...(endpoint === undefined ? {} : { endpoint }),
  };
}

function toModel(configuration: Record<string, unknown>, purpose: Purpose, input: BuildInput): ModelRow | undefined {
  const base = baseOf(configuration, input);
  if (base === undefined) return undefined;
  const data = (configuration['data'] ?? {}) as Record<string, unknown>;
  const modelName = typeof data['name'] === 'string' ? data['name'] : '';
  const tiers: ('high' | 'low')[] = [];
  if (data['high_tier'] === true) tiers.push('high');
  if (data['low_tier'] === true) tiers.push('low');
  const key = `${modelName}<<>>${base.ownerProjectId}`;
  const shadowedBy = input.shadowedByModel?.get(key);
  return {
    ...base,
    modelName,
    purpose,
    providerRef: providerRefOf(data),
    isDefault: modelName !== '' && input.defaultValues[purpose] === `${modelName}<<>>${base.ownerProjectId}`,
    tiers,
    onlyOfPurpose: false,
    capabilities: input.capabilitiesByModel.get(key) ?? [],
    ...(shadowedBy === undefined ? {} : { shadowedBy }),
  };
}

export interface ProviderPageModel {
  readonly providers: readonly ProviderRow[];
  readonly models: readonly ModelRow[];
}

export function buildPageModel(input: BuildInput): ProviderPageModel {
  const providers = (input.configurationsBySection['ai_credentials'] ?? []).flatMap((c) => toProvider(c, input) ?? []);
  const found = PURPOSES.flatMap((purpose) => (input.configurationsBySection[purpose] ?? []).flatMap((c) => toModel(c, purpose, input) ?? []));
  const counts = countByPurpose(found);
  const models = found.map((model) => ({ ...model, onlyOfPurpose: counts[model.purpose] <= 1 }));
  return { providers, models };
}

export interface RowFilter {
  readonly query: string;
  readonly purpose: Purpose | 'all';
}

const isFiltering = (filter: RowFilter): boolean => filter.query.trim() !== '' || filter.purpose !== 'all';

const needsAttention = (row: RowBase): boolean => row.status === 'failed' || row.status === 'unusable';

/** The provider a model names: the one of its own project first, then any other that has that title. */
function resolveProvider(model: ModelRow, providers: readonly ProviderRow[]): ProviderRow | undefined {
  if (model.providerRef === '') return undefined;
  const sameTitle = providers.filter((provider) => provider.elitea_title === model.providerRef);
  return sameTitle.find((provider) => provider.ownerProjectId === model.ownerProjectId) ?? sameTitle[0];
}

function matchesQuery(parts: readonly string[], query: string): boolean {
  return query === '' || parts.join(' ').toLowerCase().includes(query);
}

function sortModels(models: readonly ModelRow[]): ModelRow[] {
  return [...models].sort((a, b) => Number(needsAttention(b)) - Number(needsAttention(a)) || a.name.localeCompare(b.name));
}

/** The models of one group that the filter lets through; a hit on the provider itself keeps all of its models. */
function visibleModels(members: readonly ModelRow[], providerParts: readonly string[], filter: RowFilter): ModelRow[] {
  const query = filter.query.trim().toLowerCase();
  const providerHit = matchesQuery(providerParts, query);
  return members.filter(
    (model) =>
      (filter.purpose === 'all' || model.purpose === filter.purpose) &&
      (providerHit || matchesQuery([model.name, model.modelName, ...model.capabilities], query)),
  );
}

/** Models split by the provider they resolve to; those that resolve to none are keyed by the title they name. */
function splitByProvider(page: ProviderPageModel): { readonly linked: Map<string, ModelRow[]>; readonly orphans: Map<string, ModelRow[]> } {
  const linked = new Map<string, ModelRow[]>();
  const orphans = new Map<string, ModelRow[]>();
  for (const model of page.models) {
    const provider = resolveProvider(model, page.providers);
    const target = provider === undefined ? orphans : linked;
    const key = provider === undefined ? model.providerRef : provider.id;
    target.set(key, [...(target.get(key) ?? []), model]);
  }
  return { linked, orphans };
}

function providerParts(provider: ProviderRow): string[] {
  return [provider.name, provider.typeLabel, provider.endpoint ?? ''];
}

/**
 * Providers with their models. A provider with no model stays in the list (it is where one is added) unless a
 * search or a purpose filter is active and nothing of it matches. Models that name no provider, or one this
 * project cannot see, form their own groups at the end.
 */
export function groupByProvider(page: ProviderPageModel, filter: RowFilter): ProviderGroup[] {
  const query = filter.query.trim().toLowerCase();
  const { linked, orphans } = splitByProvider(page);
  const groups: ProviderGroup[] = [];
  for (const provider of page.providers) {
    const models = visibleModels(linked.get(provider.id) ?? [], providerParts(provider), filter);
    const providerOnlyHit = query !== '' && filter.purpose === 'all' && matchesQuery(providerParts(provider), query);
    if (isFiltering(filter) && models.length === 0 && !providerOnlyHit) continue;
    groups.push({ key: provider.id, provider, models: sortModels(models), needAttention: models.filter(needsAttention).length });
  }
  /* What needs a person first, then what works, then the providers with no model; each by name. */
  const rank = (group: ProviderGroup): number => (group.needAttention > 0 ? 0 : group.models.length > 0 ? 1 : 2);
  groups.sort((a, b) => rank(a) - rank(b) || (a.provider?.name ?? '').localeCompare(b.provider?.name ?? ''));
  const orphanGroups = [...orphans.entries()]
    .map(([ref, members]): ProviderGroup => {
      const models = visibleModels(members, [ref], filter);
      return { key: ref === '' ? '' : `ref:${ref}`, models: sortModels(models), needAttention: models.filter(needsAttention).length };
    })
    .filter((group) => group.models.length > 0)
    .sort((a, b) => a.key.localeCompare(b.key));
  return [...groups, ...orphanGroups];
}

/** How many models a purpose has; the defaults row uses it to say "none yet". */
export function countByPurpose(models: readonly ModelRow[]): Record<Purpose, number> {
  const counts: Record<Purpose, number> = { llm: 0, embedding: 0, image_generation: 0, asr: 0, tts: 0 };
  for (const model of models) counts[model.purpose] += 1;
  return counts;
}

/** What else changes when a model goes: the facts the page already holds. */
export interface RemovalImpact {
  readonly isDefault: boolean;
  readonly isTier: boolean;
  readonly isOnlyOfPurpose: boolean;
}

export function modelRemovalImpact(model: ModelRow): RemovalImpact {
  return { isDefault: model.isDefault, isTier: model.tiers.length > 0, isOnlyOfPurpose: model.onlyOfPurpose };
}

/** A provider takes its models with it, so the dialog names them and the defaults among them. */
export function providerRemovalImpact(group: ProviderGroup): { readonly models: number; readonly defaults: number } {
  return { models: group.models.length, defaults: group.models.filter((model) => model.isDefault).length };
}

/** `function_calling` becomes `Function calling`, for a capability the page has no word for. */
export function capabilityKeyLabel(key: string): string {
  const spaced = key.replace(/_/g, ' ');
  return spaced.charAt(0).toUpperCase() + spaced.slice(1);
}
