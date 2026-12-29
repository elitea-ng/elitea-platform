import type { ToolkitChatMessage } from '../../lib/hooks/useToolkitChat.types';

/**
 * Pure helpers for `TestTools.tsx` (Wave-2 unit A4f) — split out purely to
 * keep that file under the §3.5 400-line-per-file/12-complexity budgets
 * (see its own module doc comment for the full citation list).
 *
 * `getMessageItemContent`/`getMessageContentForCopy` are a byte-for-byte
 * port of `IndexChat.tsx`'s own same-named helpers (unit A4a, same slice,
 * genuinely identical need — `TestTools.tsx`'s `chatHistory` is the same
 * `ToolkitChatMessage` union `IndexChat.tsx`'s `ChatDisplayMessage` covers).
 * `typeof content === 'string' ? content : ''` (not `String(content ?? '')`)
 * avoids `typescript/no-base-to-string` firing on a genuinely-`unknown`
 * `content` field that could be a non-primitive object.
 */
function getMessageItemContent(item: unknown): string {
  if (!item || typeof item !== 'object' || !('content' in item)) return '';
  const content = (item as { content?: unknown }).content;
  return typeof content === 'string' ? content : '';
}

export function getMessageContentForCopy(message: ToolkitChatMessage | undefined): string {
  if (!message) return '';
  if ('exception' in message && message.exception) return JSON.stringify(message.exception);
  if ('messageItems' in message && message.messageItems?.length) {
    return message.messageItems.map(getMessageItemContent).filter(Boolean).join('\n');
  }
  return message.content ?? '';
}

interface DefaultableProperty {
  readonly default?: unknown;
  readonly type?: string;
  readonly anyOf?: readonly { readonly type?: string; readonly default?: unknown }[];
}

/** The `anyOf`-branch half of `resolveDefaultValue` — split out to stay under the §3.5 complexity budget. */
function resolveAnyOfDefault(property: DefaultableProperty): unknown {
  const arraySchema = property.anyOf?.find((schema) => schema.type === 'array');
  if (arraySchema && arraySchema.default !== undefined) return arraySchema.default;
  if (property.anyOf?.find((schema) => schema.type === 'null')) return null;
  return undefined;
}

/** The type-keyed-fallback half of `resolveDefaultValue` — split out to stay under the §3.5 complexity budget. */
function resolveTypeDefault(type: string | undefined): unknown {
  switch (type) {
    case 'object':
      return {};
    case 'array':
      return [];
    case 'boolean':
      return false;
    case 'string':
      return '';
    case 'number':
    case 'integer':
      return null;
    case undefined:
    default:
      return '';
  }
}

/**
 * Port of `TestTools.jsx`'s `initializeDefaultConfigValues`'s per-property
 * default-value resolution (baseline lines 119-155): explicit
 * `property.default`, else an `anyOf`-branch default/null, else a
 * type-keyed fallback.
 */
export function resolveDefaultValue(property: DefaultableProperty): unknown {
  const defaultValue = property.default;
  if (defaultValue !== undefined) return defaultValue;

  const anyOfDefault = resolveAnyOfDefault(property);
  if (anyOfDefault !== undefined) return anyOfDefault;

  return resolveTypeDefault(property.type);
}

interface RunnableSchema {
  readonly properties?: Readonly<Record<string, DefaultableProperty | undefined>> | undefined;
  readonly required?: readonly string[] | undefined;
}

function declaredDefault(property: DefaultableProperty | undefined): unknown {
  if (property === undefined) return undefined;
  return property.default ?? property.anyOf?.find((branch) => branch.default !== undefined)?.default;
}

/** Whether an OPTIONAL field holds nothing the person chose: unset, empty or only blanks, an empty list or object, or an unticked box the schema gives no default for. */
function isLeftEmpty(value: unknown, property: DefaultableProperty | undefined): boolean {
  if (value === undefined || value === null) return true;
  if (typeof value === 'string') return value.trim() === '';
  if (Array.isArray(value)) return value.length === 0;
  if (typeof value === 'boolean') return !value && declaredDefault(property) === undefined;
  return typeof value === 'object' && Object.keys(value).length === 0;
}

/**
 * The arguments a tool run sends: the form's values without the optional
 * fields the person left empty. The form fills every field with a placeholder
 * (`''`, `[]`, `false`, `null`) so its inputs stay controlled; sent as they
 * are, a tool reads `""` as a value and refuses it. A required field is always
 * sent (its check is the form's), and so is a value the schema gives a default
 * to, unless the person emptied it.
 */
export function toolParamsToSend(schema: RunnableSchema | null | undefined, params: Readonly<Record<string, unknown>>): Record<string, unknown> {
  const required = new Set(schema?.required ?? []);
  const sent: Record<string, unknown> = {};
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || typeof value === 'function') continue;
    if (required.has(key) || !isLeftEmpty(value, schema?.properties?.[key])) sent[key] = value;
  }
  return sent;
}
