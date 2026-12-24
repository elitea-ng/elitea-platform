import { parseObjectId, type ObjectId } from '@elitea/client-core/ids';

/**
 * What a builder tool call changed, read from its result (#3743, #3744).
 *
 * Two tools write agents, pipelines and skills from chat:
 *
 * - `builder_apply` (the Agent & Pipeline Builder module) answers with a JSON
 *   object that names the entity: `{entity_type, entity_id, name, link, op}`;
 * - `create_or_update_skill` (the Skills Builder module) answers with text that
 *   holds a markdown link, `Created Skill: [name](/app/skills/all/<id>)`.
 *
 * Both are read into one `BuilderEntity`. The chip under the answer shows it,
 * and the stream invalidates the lists the entity appears in, so a new agent
 * is in `+ > Agents` without a reload.
 *
 * A stored output may arrive as an object, as JSON text, or JSON-encoded twice
 * (the native runtime persists a string output JSON-encoded), so each layer is
 * decoded until the shape is clear.
 */
export type BuilderEntityType = 'agent' | 'pipeline' | 'skill';

export interface BuilderEntity {
  readonly type: BuilderEntityType;
  readonly id: ObjectId;
  readonly name: string;
  readonly op: 'created' | 'updated' | undefined;
}

/**
 * Opens what the builder made in the editor beside the chat (#4106, #3936).
 * Resolves `false` when it cannot (no editor in this view, or the entity could
 * not be read), and the chip then follows its link instead.
 */
export type BuilderEntityOpener = (entity: BuilderEntity) => Promise<boolean>;

const BUILDER_TOOL_NAMES = ['builder_apply', 'create_or_update_skill'] as const;

const SEGMENT_TYPE: Readonly<Record<string, BuilderEntityType>> = { agents: 'agent', pipelines: 'pipeline', skills: 'skill' };
const LINK = /\[([^\]]{1,200})\]\((?:\/[\w-]+)?\/(agents|pipelines|skills)\/all\/([0-9a-fA-F-]{1,36})\)/;

/** Whether a tool name is a builder write (the MCP server may prefix it). */
export function isBuilderToolName(name: unknown): boolean {
  return typeof name === 'string' && BUILDER_TOOL_NAMES.some((tool) => name === tool || name.endsWith(`_${tool}`) || name.endsWith(`.${tool}`));
}

function decoded(raw: unknown): unknown {
  let value = raw;
  for (let depth = 0; depth < 3 && typeof value === 'string'; depth += 1) {
    try {
      value = JSON.parse(value) as unknown;
    } catch {
      break;
    }
  }
  return value;
}

/**
 * The text of a tool result envelope, if that is what this is. The worker hands
 * a text-only MCP result on as `{output: "<text>"}` (`call_result_value` in
 * `mcp_internal.rs`; #3936), an MCP server answers `{content: [{type: 'text', text}]}`.
 */
function envelopeText(value: unknown): unknown {
  if (value === null || typeof value !== 'object') return value;
  if ('output' in value && !('entity_type' in value)) return value.output;
  const content = (value as { content?: unknown }).content;
  if (!Array.isArray(content)) return value;
  const texts = content.flatMap((part: unknown) => {
    const text = part !== null && typeof part === 'object' ? (part as { text?: unknown }).text : undefined;
    return typeof text === 'string' ? [text] : [];
  });
  return texts.length === 0 ? value : texts.join('\n');
}

function readEntityId(raw: unknown): ObjectId | undefined {
  return parseObjectId(raw) ?? undefined;
}

function isEntityType(raw: unknown): raw is BuilderEntityType {
  return raw === 'agent' || raw === 'pipeline' || raw === 'skill';
}

function fromObject(value: Record<string, unknown>): BuilderEntity | undefined {
  const type = value['entity_type'];
  const id = readEntityId(value['entity_id']);
  if (!isEntityType(type) || id === undefined) return undefined;
  const name = typeof value['name'] === 'string' ? value['name'].trim() : '';
  const op = value['op'] === 'create' ? 'created' : value['op'] === 'update' ? 'updated' : undefined;
  return { type, id, name, op };
}

function fromText(text: string): BuilderEntity | undefined {
  const match = LINK.exec(text);
  const type = match?.[2] === undefined ? undefined : SEGMENT_TYPE[match[2]];
  const id = readEntityId(match?.[3]);
  if (match === null || type === undefined || id === undefined) return undefined;
  const lead = /^\s*(Created|Updated)\b/.exec(text)?.[1];
  return { type, id, name: (match[1] ?? '').trim(), op: lead === 'Created' ? 'created' : lead === 'Updated' ? 'updated' : undefined };
}

/**
 * The entity one builder call created or updated, or `undefined` when it wrote
 * none: a refusal, a proposal that was only staged, a delete, an output this
 * client cannot read.
 */
export function builderEntityOf(toolOutputs: unknown): BuilderEntity | undefined {
  const value = envelopeText(decoded(envelopeText(decoded(toolOutputs))));
  if (typeof value === 'string') return fromText(value);
  if (value !== null && typeof value === 'object' && !Array.isArray(value)) return fromObject(value as Record<string, unknown>);
  return undefined;
}

/** The tool-action fields read here (a `ToolActionDraft`). */
export interface BuilderToolAction {
  readonly id?: unknown;
  readonly name?: unknown;
  readonly status?: unknown;
  readonly toolOutputs?: unknown;
  readonly content?: unknown;
}

/** The finished builder calls of an answer, in call order. */
export function builderActions<T extends BuilderToolAction>(toolActions: readonly T[] | null | undefined, complete: unknown): readonly T[] {
  if (toolActions === null || toolActions === undefined) return [];
  return toolActions.filter((action) => isBuilderToolName(action.name) && action.status === complete);
}

/** The path segment of an entity's editor under the app base. */
export function builderEntityPath(entity: BuilderEntity): string {
  const segment = entity.type === 'agent' ? 'agents' : entity.type === 'pipeline' ? 'pipelines' : 'skills';
  return `/${segment}/all/${String(entity.id)}`;
}
