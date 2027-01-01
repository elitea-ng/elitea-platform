#!/usr/bin/env node
// Client contract 2.0 (ADR-0068, stories #4473 and #4684): every id of an object
// in services/elitea-main/api/openapi/v2.yaml becomes a string with format uuid.
//
// The result is a function of the spec on main and of two sets of rules, so it
// can be redone when main changes v2.yaml: contract-2.rules.json (projects,
// chats, agents, toolkits, skills, teams and versions) and, laid over it,
// contract-2.second.rules.json (users, messages and every other object):
//
//   node scripts/guid-switch/contract-2.mjs             rewrite v2.yaml
//   node scripts/guid-switch/contract-2.mjs --check     fail if a rewrite would change it
//   node scripts/guid-switch/contract-2.mjs --report    one line per id and its decision
//
// It works on the text of the file and changes only the nodes it names, so
// comments, descriptions and the order of keys stay. It needs the `yaml`
// package, from scripts/ci/node_modules, like the other scripts in scripts/ci.
//
// An id that no rule classifies stops the run (exit 1) with its pointer. Add a
// rule to the rules file; do not make the script guess. Names stay.
//
// What a rule can say, in the order it is read:
//   contexts  a decision for a pointer (and optionally a name): the exceptions;
//   ids       the `id` of a schema: every schema that has one needs a line;
//   names     exact names (after camelCase to snake_case) and their plural;
//   patterns  regular expressions on the name, first match wins;
//   stay      names and patterns that keep their number;
//   collect   names that do not end in `id` and hold ids in some places (`from`,
//             `targets`); a context or a name rule says where;
//   textFixes exact text of the result that a type rule cannot say (a field that
//             holds a number or a GUID, a description, one example). `from` must
//             occur once, or `to` must already be there; `{{guid:kind:n}}` in `to`
//             is the GUID of that kind and number.

import { createHash } from 'node:crypto';
import { readFileSync, writeFileSync } from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
// `yaml` is installed for scripts/ci only (npm ci --prefix scripts/ci); a bare
// import from here would not find it, so it is loaded from that folder.
const YAML = createRequire(path.join(HERE, '../ci/package.json'))('yaml');
const { isMap, isScalar, isSeq } = YAML;

export const SPEC_PATH = path.resolve(HERE, '../../services/elitea-main/api/openapi/v2.yaml');
export const RULES_PATH = path.join(HERE, 'contract-2.rules.json');
// The second set: users, roles, messages, participants, configurations, releases, listings,
// notifications, folders and the long tail (epic #4672).
export const SECOND_RULES_PATH = path.join(HERE, 'contract-2.second.rules.json');
export const CONTRACT_VERSION = '2.10';

// Keywords of a number or of a digit string: wrong for a uuid string.
const NUMERIC_KEYWORDS = ['minimum', 'maximum', 'exclusiveMinimum', 'exclusiveMaximum', 'multipleOf', 'pattern', 'minLength', 'maxLength'];

// ---------------------------------------------------------------------------
// Names and rules
// ---------------------------------------------------------------------------

/** snake turns projectID, conversationUUID, app-id and id[] into project_id, ... and id */
export function snake(name) {
  return name
    .replace(/\[\]$/, '')
    .replace(/([a-z0-9])([A-Z])/g, '$1_$2')
    .replace(/([A-Z]+)([A-Z][a-z])/g, '$1_$2')
    .replace(/[-\s]/g, '_')
    .toLowerCase();
}

const ID_LIKE = /(^|_)(id|ids)$/;

/** isIdName: the name says it is an identifier (and not, say, `identifier`). */
export function isIdName(name) {
  return ID_LIKE.test(snake(name));
}

// The person who did something: created_by, approved_by. As a string it can be another thing
// (sort_by), so only an integer, or a name with a rule, counts.
const PERSON_LIKE = /_by$/;

/** singular: project_ids -> project_id, ids -> id. */
function singular(name) {
  return name.endsWith('_ids') ? name.slice(0, -1) : name === 'ids' ? 'id' : name;
}

export function loadRules(file = RULES_PATH, { second = true } = {}) {
  const rules = second ? mergeSecond(JSON.parse(readFileSync(file, 'utf8')), readSecond()) : JSON.parse(readFileSync(file, 'utf8'));
  return {
    contexts: (rules.contexts ?? []).map((rule) => ({ ...rule, regex: new RegExp(rule.pointer) })),
    ids: rules.ids ?? {},
    names: rules.names ?? {},
    patterns: (rules.patterns ?? []).map((rule) => ({ ...rule, regex: new RegExp(rule.match) })),
    stay: new Set(rules.stay?.names ?? []),
    stayPatterns: (rules.stay?.patterns ?? []).map((pattern) => new RegExp(pattern)),
    collect: new Set(rules.collect ?? []),
    textFixes: rules.textFixes ?? [],
  };
}

const readSecond = () => JSON.parse(readFileSync(SECOND_RULES_PATH, 'utf8'));

/**
 * mergeSecond lays the second rule set over the first. What it says wins: its contexts and
 * patterns are read first, its names and ids replace the line of the first set, and what it lists
 * under `unstay` is taken out of the names and patterns that keep a number. The first set is not
 * changed.
 */
export function mergeSecond(first, second) {
  const unstayNames = new Set(second.unstay?.names ?? []);
  const unstayPatterns = new Set(second.unstay?.patterns ?? []);
  return {
    ...first,
    contexts: [...(second.contexts ?? []), ...(first.contexts ?? [])],
    ids: { ...(first.ids ?? {}), ...(second.ids ?? {}) },
    names: { ...(first.names ?? {}), ...(second.names ?? {}) },
    patterns: [...(second.patterns ?? []), ...(first.patterns ?? [])],
    stay: {
      names: [...(first.stay?.names ?? []).filter((name) => !unstayNames.has(name)), ...(second.stay?.names ?? [])],
      patterns: [...(first.stay?.patterns ?? []).filter((pattern) => !unstayPatterns.has(pattern)), ...(second.stay?.patterns ?? [])],
    },
    collect: [...(first.collect ?? []), ...(second.collect ?? [])],
    textFixes: [...(first.textFixes ?? []), ...(second.textFixes ?? [])],
  };
}

/**
 * classify decides one id. It returns { decision: 'guid' | 'stay', kind, why }
 * or null when no rule says anything.
 */
export function classify(rules, { name, pointer }) {
  const key = snake(name);
  for (const rule of rules.contexts) {
    if ((rule.name === undefined || rule.name === key) && rule.regex.test(pointer)) {
      return { decision: rule.decision, kind: rule.kind, why: `context: ${rule.why ?? rule.pointer}` };
    }
  }
  if (key === 'id') {
    const schema = pointer.match(/^#\/components\/schemas\/([^/]+)\/properties\/id$/)?.[1];
    const entry = schema && rules.ids[schema];
    if (!entry) return null;
    return entry === 'stay'
      ? { decision: 'stay', why: `ids: ${schema}` }
      : { decision: 'guid', kind: entry, why: `ids: ${schema}` };
  }
  const base = singular(key);
  if (rules.stay.has(base) || rules.stayPatterns.some((regex) => regex.test(base))) {
    return { decision: 'stay', why: 'stay' };
  }
  if (rules.names[base]) return { decision: 'guid', kind: rules.names[base], why: `name ${base}` };
  for (const pattern of rules.patterns) {
    if (pattern.regex.test(base)) return { decision: 'guid', kind: pattern.kind, why: `pattern ${pattern.match}` };
  }
  return null;
}

// ---------------------------------------------------------------------------
// The example values
// ---------------------------------------------------------------------------

// The kinds of the second set have readable example ids: the kind in the first three of the last
// twelve digits, the number in the other nine (user 9 is 00000000-0000-4000-8000-001000000009).
const EXAMPLE_KINDS = ['user', 'role', 'message', 'participant', 'configuration', 'release', 'listing', 'notification', 'folder', 'object'];

/** guidFor maps (kind, number) to the same GUID every time. Version 4 in form. */
export function guidFor(kind, value) {
  const readable = EXAMPLE_KINDS.indexOf(kind) + 1;
  if (readable > 0) return `00000000-0000-4000-8000-${String(readable).padStart(3, '0')}${String(value).padStart(9, '0')}`;
  const hex = createHash('sha256').update(`${kind}:${value}`).digest('hex').slice(0, 32).split('');
  hex[12] = '4';
  hex[16] = '89ab'[Number.parseInt(hex[16], 16) % 4];
  const text = hex.join('');
  return `${text.slice(0, 8)}-${text.slice(8, 12)}-${text.slice(12, 16)}-${text.slice(16, 20)}-${text.slice(20)}`;
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

// ---------------------------------------------------------------------------
// Reading the document
// ---------------------------------------------------------------------------

const escapePointer = (part) => String(part).replaceAll('~', '~0').replaceAll('/', '~1');
const pointerOf = (trail) => `#/${trail.map(escapePointer).join('/')}`;

const getPair = (map, key) => map.items.find((pair) => isScalar(pair.key) && pair.key.value === key);
const getValue = (map, key) => getPair(map, key)?.value;
const scalarOf = (map, key) => {
  const value = getValue(map, key);
  return isScalar(value) ? value.value : undefined;
};

/** typeOf: 'integer', 'string', ... or 'array<integer>' for an array of them. */
function typeOf(schema) {
  const type = scalarOf(schema, 'type');
  if (type === 'array') {
    const items = getValue(schema, 'items');
    return items && isMap(items) ? `array<${typeOf(items)}>` : 'array<?>';
  }
  if (type) return type;
  const branches = getValue(schema, 'oneOf');
  if (isSeq(branches)) {
    const types = branches.items.map((branch) => (isMap(branch) ? scalarOf(branch, 'type') : undefined));
    // "a string or an integer" is what a writer once sent; it is one uuid string now.
    if (types.includes('integer') && types.every((type) => type === 'integer' || type === 'string')) return 'integer-or-string';
  }
  return getPair(schema, '$ref') ? 'ref' : '?';
}

/** elementOf: the schema that carries the type of the id (the items of an array). */
const elementOf = (schema) => (scalarOf(schema, 'type') === 'array' && isMap(getValue(schema, 'items')) ? getValue(schema, 'items') : schema);

/**
 * collect finds every id candidate: a property or a parameter whose name says
 * it is an identifier or a person, or is one of the `extra` names. Returns
 * [{ name, pointer, schema, parameter }].
 */
export function collect(document, extra = new Set()) {
  const found = [];
  const wanted = (name) => isIdName(name) || PERSON_LIKE.test(snake(name)) || extra.has(snake(name));
  const walk = (node, trail) => {
    if (isMap(node)) {
      const name = scalarOf(node, 'name');
      const where = scalarOf(node, 'in');
      const schema = getValue(node, 'schema');
      if (typeof name === 'string' && typeof where === 'string' && isMap(schema) && !getPair(node, 'properties')) {
        if (wanted(name)) found.push({ name, pointer: pointerOf([...trail, 'schema']), schema, parameter: true, where });
      }
      for (const pair of node.items) {
        const key = pair.key?.value;
        if (key === 'properties' && isMap(pair.value)) {
          for (const property of pair.value.items) {
            const propertyName = String(property.key.value);
            if (isMap(property.value) && wanted(propertyName)) {
              found.push({ name: propertyName, pointer: pointerOf([...trail, 'properties', propertyName]), schema: property.value, parameter: false });
            }
          }
        }
        walk(pair.value, [...trail, key]);
      }
    } else if (isSeq(node)) {
      node.items.forEach((item, index) => walk(item, [...trail, index]));
    }
  };
  walk(document.contents, []);
  return found;
}

// ---------------------------------------------------------------------------
// Edits
// ---------------------------------------------------------------------------

function lineStart(text, offset) {
  return text.lastIndexOf('\n', offset - 1) + 1;
}

function lineEnd(text, offset) {
  const end = text.indexOf('\n', offset);
  return end < 0 ? text.length : end;
}

/** editsForSchema changes `type: integer` to `type: string, format: uuid`. */
function editsForSchema(text, schema, edits) {
  const element = elementOf(schema);
  const oneOf = getPair(element, 'oneOf');
  if (oneOf && !getPair(element, 'type')) {
    // oneOf: [string, integer] is replaced where it stands by the one type.
    const indent = oneOf.key.range[0] - lineStart(text, oneOf.key.range[0]);
    let end = oneOf.value.range[1];
    while (end > oneOf.key.range[0] && /\s/.test(text[end - 1])) end -= 1;
    edits.push({ start: oneOf.key.range[0], end, text: `type: string${element.flow ? ', ' : `\n${' '.repeat(indent)}`}format: uuid` });
    return;
  }
  const typePair = getPair(element, 'type');
  if (!typePair || !isScalar(typePair.value)) return;
  if (element.flow) {
    // { type: integer, format: int64 } is rewritten whole, keeping other keys.
    const kept = element.items
      .filter((pair) => !['type', 'format', ...NUMERIC_KEYWORDS].includes(pair.key.value))
      .map((pair) => text.slice(pair.key.range[0], pair.value ? pair.value.range[1] : pair.key.range[1]));
    edits.push({ start: element.range[0], end: element.range[1], text: `{ type: string, format: uuid${kept.length ? `, ${kept.join(', ')}` : ''} }` });
    return;
  }
  const [typeStart, typeEnd] = typePair.value.range;
  if (typePair.value.value !== 'string') edits.push({ start: typeStart, end: typeEnd, text: 'string' });
  const formatPair = getPair(element, 'format');
  if (formatPair && isScalar(formatPair.value)) {
    if (formatPair.value.value !== 'uuid') edits.push({ start: formatPair.value.range[0], end: formatPair.value.range[1], text: 'uuid' });
  } else if (!formatPair) {
    const indent = typePair.key.range[0] - lineStart(text, typePair.key.range[0]);
    edits.push({ start: lineEnd(text, typeEnd), end: lineEnd(text, typeEnd), text: `\n${' '.repeat(indent)}format: uuid` });
  }
  for (const keyword of NUMERIC_KEYWORDS) {
    const pair = getPair(element, keyword);
    if (!pair) continue;
    edits.push({ start: lineStart(text, pair.key.range[0]), end: lineEnd(text, pair.value.range[1]) + 1, text: '' });
  }
}

/** The scalar of an example becomes the GUID of its number. */
function exampleEdit(scalar, kind, problems, where) {
  const value = scalar.value;
  if (value === null || value === undefined) return null;
  if (typeof value === 'string' && UUID.test(value)) return null;
  const number = typeof value === 'number' ? value : typeof value === 'string' && /^\d+$/.test(value) ? Number(value) : null;
  if (number === null) {
    problems.push(`${where}: example ${JSON.stringify(value)} is neither a number nor a uuid`);
    return null;
  }
  // 0 was the platform, or no object: contract 2.0 says null.
  const text = number === 0 ? 'null' : `"${guidFor(kind, number)}"`;
  return { start: scalar.range[0], end: scalar.range[1], text };
}

// ---------------------------------------------------------------------------
// The examples, followed along their schema
// ---------------------------------------------------------------------------

function resolver(document) {
  return (node) => {
    let current = node;
    for (let hops = 0; hops < 20 && isMap(current); hops += 1) {
      const ref = scalarOf(current, '$ref');
      if (typeof ref !== 'string' || !ref.startsWith('#/')) return current;
      current = document.getIn(ref.slice(2).split('/').map((part) => part.replaceAll('~1', '/').replaceAll('~0', '~')), true);
    }
    return current;
  };
}

/**
 * fits: whether an example can be of this branch of a oneOf. A branch whose own `enum` (its `kind`,
 * say) does not list the example's value is another kind of object.
 */
function fits(value, branch, resolve) {
  const node = resolve(branch);
  if (!isMap(value) || !isMap(node)) return true;
  for (const [name, property] of propertiesOf(node, resolve)) {
    const allowed = isMap(property) ? getValue(property, 'enum') : undefined;
    const own = scalarOf(value, name);
    if (own !== undefined && isSeq(allowed) && !allowed.items.some((item) => isScalar(item) && item.value === own)) return false;
  }
  return true;
}

/** propertiesOf merges `properties` over allOf, oneOf and anyOf; `value` leaves out the branches it is not of. */
function propertiesOf(schema, resolve, seen = new Set(), value = undefined) {
  const out = new Map();
  const node = resolve(schema);
  if (!isMap(node) || seen.has(node)) return out;
  seen.add(node);
  const own = getValue(node, 'properties');
  if (isMap(own)) for (const pair of own.items) out.set(String(pair.key.value), pair.value);
  for (const combinator of ['allOf', 'oneOf', 'anyOf']) {
    const list = getValue(node, combinator);
    if (isSeq(list)) {
      for (const branch of list.items) {
        if (value && combinator !== 'allOf' && !fits(value, branch, resolve)) continue;
        for (const [key, property] of propertiesOf(branch, resolve, seen, value)) if (!out.has(key)) out.set(key, property);
      }
    }
  }
  return out;
}

function followExample(value, schema, ctx, depth = 0) {
  if (!value || !schema || depth > 12) return;
  const resolved = ctx.resolve(schema);
  if (!isMap(resolved)) return;
  const whole = depth === 0 ? ctx.converted.get(schema) : undefined;
  if (whole) {
    // The example of a parameter that is an id, or a list of ids.
    convertValue(value, whole, ctx, ctx.where);
    return;
  }
  if (isMap(value)) {
    const properties = propertiesOf(resolved, ctx.resolve, new Set(), value);
    const additional = getValue(resolved, 'additionalProperties');
    for (const pair of value.items) {
      const key = String(pair.key.value);
      const property = properties.get(key) ?? (isMap(additional) ? additional : undefined);
      if (!property) {
        // A free-form object (a stored definition passed through): only the
        // name can say what a key is, and `id` alone says nothing.
        const verdict = scalarOf(resolved, 'additionalProperties') === true && key !== 'id'
          ? classify(ctx.rules, { name: key, pointer: ctx.where })
          : null;
        if (verdict?.decision === 'guid') convertValue(pair.value, verdict.kind, ctx, `${ctx.where}/${key}`);
        continue;
      }
      const kind = ctx.converted.get(property) ?? ctx.converted.get(ctx.resolve(property));
      if (kind) convertValue(pair.value, kind, ctx, `${ctx.where}/${key}`);
      else followExample(pair.value, property, ctx, depth + 1);
    }
  } else if (isSeq(value)) {
    const items = getValue(resolved, 'items');
    for (const item of value.items) followExample(item, items, ctx, depth + 1);
  }
}

function convertValue(node, kind, ctx, where) {
  if (isScalar(node)) {
    const edit = exampleEdit(node, kind, ctx.problems, where);
    if (edit) ctx.edits.push(edit);
  } else if (isSeq(node)) {
    for (const item of node.items) convertValue(item, kind, ctx, where);
  }
}

/** examplesOf yields [value, schema, where] for every example next to a schema. */
function* examplesOf(document, resolve) {
  const seen = new Set();
  const visit = function* (node, trail) {
    if (isMap(node)) {
      const schema = getValue(node, 'schema');
      const example = getValue(node, 'example');
      const examples = getValue(node, 'examples');
      if (isMap(schema) || ['type', 'properties', 'allOf', 'oneOf', 'anyOf'].some((key) => getPair(node, key))) {
        const owner = isMap(schema) ? schema : node;
        if (example && !seen.has(example)) {
          seen.add(example);
          yield [example, owner, pointerOf([...trail, 'example'])];
        }
        if (isMap(examples) && isMap(schema)) {
          for (const pair of examples.items) {
            const value = resolve(pair.value);
            const inner = isMap(value) ? getValue(value, 'value') : undefined;
            if (inner && !seen.has(inner)) {
              seen.add(inner);
              yield [inner, schema, pointerOf([...trail, 'examples', pair.key.value])];
            }
          }
        }
      }
      for (const pair of node.items) yield* visit(pair.value, [...trail, pair.key?.value]);
    } else if (isSeq(node)) {
      for (const [index, item] of node.items.entries()) yield* visit(item, [...trail, index]);
    }
  };
  yield* visit(document.contents, []);
}

// ---------------------------------------------------------------------------
// The run
// ---------------------------------------------------------------------------

/** apply sorts the edits from the end, refuses overlaps, and returns the text. */
export function apply(text, edits) {
  const unique = new Map();
  for (const edit of edits) unique.set(`${edit.start}:${edit.end}:${edit.text}`, edit);
  const sorted = [...unique.values()].sort((a, b) => b.start - a.start || b.end - a.end);
  let out = text;
  let limit = Number.POSITIVE_INFINITY;
  for (const edit of sorted) {
    if (edit.end > limit) throw new Error(`two edits overlap near offset ${edit.start}`);
    out = out.slice(0, edit.start) + edit.text + out.slice(edit.end);
    limit = edit.start;
  }
  return out;
}

/** applyFixes runs the textFixes of the rules over the new text. */
export function applyFixes(text, fixes, problems) {
  let out = text;
  for (const fix of fixes) {
    const to = fix.to.replace(/\{\{guid:([a-z_]+):(\d+)\}\}/g, (_, kind, number) => guidFor(kind, Number(number)));
    const count = out.split(fix.from).length - 1;
    if (count === 1) out = out.replace(fix.from, () => to);
    else if (!(count === 0 && out.includes(to))) problems.push(`textFix "${fix.why}": its text occurs ${count} times, not once`);
  }
  return out;
}

/**
 * transform returns { text, decisions, problems }. `problems` are the ids no
 * rule classifies and the examples it cannot convert; text is unchanged when
 * there are any.
 */
export function transform(source, rules) {
  const document = YAML.parseDocument(source);
  if (document.errors.length) throw new Error(`v2.yaml does not parse: ${document.errors[0].message}`);
  const resolve = resolver(document);
  const problems = [];
  const decisions = [];
  const converted = new Map();
  const edits = [];

  for (const candidate of collect(document, rules.collect)) {
    const type = typeOf(candidate.schema);
    const verdict = classify(rules, candidate);
    const integer = !rules.collect?.has(snake(candidate.name))
      && ['integer', 'array<integer>', 'integer-or-string', 'array<integer-or-string>'].includes(type);
    if (!verdict) {
      // A string or an object that no rule names is not an id of ours. Only
      // an integer, and the `id` of anything, must be said.
      if (integer || snake(candidate.name) === 'id') {
        problems.push(`${candidate.pointer}  ${candidate.name}: ${type} has no rule`);
      }
      continue;
    }
    decisions.push({ ...candidate, type, ...verdict });
    if (verdict.decision !== 'guid') continue;
    if (['ref', '?', 'object', 'array<?>', 'array<ref>'].includes(type)) {
      problems.push(`${candidate.pointer}  ${candidate.name}: type ${type} cannot become a uuid string`);
      continue;
    }
    converted.set(candidate.schema, verdict.kind);
    const element = elementOf(candidate.schema);
    for (const keyword of ['default', 'enum']) {
      if (getPair(element, keyword)) problems.push(`${candidate.pointer}  ${candidate.name}: has \`${keyword}\`, decide by hand`);
    }
    editsForSchema(source, candidate.schema, edits);
    // The example of the node itself.
    const own = getValue(candidate.schema, 'example');
    if (own) convertValue(own, verdict.kind, { edits, problems }, candidate.pointer);
  }

  const ctx = { edits, problems, converted, resolve, rules, where: '' };
  for (const [value, schema, where] of examplesOf(document, resolve)) {
    ctx.where = where;
    followExample(value, schema, ctx);
  }

  const contract = getValue(getValue(document.contents, 'info'), 'x-elitea-client-contract');
  if (isScalar(contract) && contract.value !== CONTRACT_VERSION) {
    edits.push({ start: contract.range[0], end: contract.range[1], text: `"${CONTRACT_VERSION}"` });
  }
  if (problems.length) return { text: source, decisions, problems };
  const text = applyFixes(apply(source, edits), rules.textFixes ?? [], problems);
  if (problems.length) return { text: source, decisions, problems };
  return { text, decisions, problems };
}

function main() {
  const args = process.argv.slice(2);
  const specPath = args.includes('--spec') ? path.resolve(args[args.indexOf('--spec') + 1]) : SPEC_PATH;
  const source = readFileSync(specPath, 'utf8');
  const { text, decisions, problems } = transform(source, loadRules());
  if (problems.length) {
    console.error(`contract 2.0: ${problems.length} id(s) the rules do not settle:`);
    for (const problem of problems) console.error(`  ${problem}`);
    console.error('Add a line to scripts/guid-switch/contract-2.second.rules.json.');
    return 1;
  }
  if (args.includes('--report')) {
    for (const d of decisions) console.log(`${d.decision.padEnd(5)} ${(d.kind ?? '').padEnd(12)} ${d.type.padEnd(16)} ${d.name.padEnd(26)} ${d.pointer}  [${d.why}]`);
    return 0;
  }
  const guid = decisions.filter((d) => d.decision === 'guid').length;
  if (args.includes('--check')) {
    if (text !== source) {
      console.error('contract 2.0: v2.yaml is not what the script writes. Run: node scripts/guid-switch/contract-2.mjs');
      return 1;
    }
    console.log(`contract 2.0: v2.yaml is current (${guid} ids are uuid strings, ${decisions.length - guid} keep their type)`);
    return 0;
  }
  if (text !== source) writeFileSync(specPath, text);
  console.log(`contract 2.0: ${guid} ids are uuid strings, ${decisions.length - guid} keep their type${text === source ? ' (nothing changed)' : ''}`);
  return 0;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  process.exit(main());
}
