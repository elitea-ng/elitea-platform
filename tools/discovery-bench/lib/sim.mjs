// One turn of the offline run: the model gets the product's system prompt and
// tools, the three tools are answered here from the catalogue, and a person
// answers its questions. Nothing is called but the model endpoint.
//
// What is simulated, and so only as good as this file says: the answer of
// describe_capability (the product's own is built in Main from the stored
// version), and what a launch returns (a fixed text per item). The wording of
// the answers that the worker owns comes from the captured file.
import { entryOf } from './catalogue.mjs';
import { GENERIC_REPLY, MAX_REPLIES } from './cases.mjs';
import { asksQuestion } from './asks.mjs';
import { governedSpec, governedSurface, isGoverned, renderGovernedTurn, searchByWords, turnLimits } from './governed.mjs';
import { parseArguments, textOf, toolCallsOf } from './model.mjs';
import { escapeXml, formatSpec, renderTurn, surface, toolkitsLaunchable } from './render.mjs';
import { searchCapabilities } from './search.mjs';

/** The most model requests of one turn. A reply of the person begins a new turn. */
export const MAX_STEPS = 8;
const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

const text = (value) => JSON.stringify(value);

/** The answer of the search tool, as the worker shapes it. */
export function searchAnswer(catalogue, args) {
  const entries = catalogue.items.map(entryOf);
  const out = searchCapabilities(entries, { query: String(args.query ?? ''), kinds: Array.isArray(args.kinds) ? args.kinds : [], tags: Array.isArray(args.tags) ? args.tags : [], limit: Number.isInteger(args.limit) ? args.limit : undefined });
  const answer = {
    items: out.rows.map((row) => ({ id: row.id, version_id: row.version_id, kind: escapeXml(row.kind), name: escapeXml(row.name), tags: row.tags.map(escapeXml), summary: escapeXml(row.summary), trust: row.trust === 'trusted' || row.trust === 'not_required' ? row.trust : 'untrusted' })),
    total_matching: out.total,
  };
  const asksSkills = Array.isArray(args.kinds) && args.kinds.includes('skill');
  if (asksSkills || out.rows.length === 0) answer.note = surface().search_note;
  return answer;
}

const entriesByCatalogue = new WeakMap();
/** The entries of a catalogue, made once: the governed search keeps their words. */
function entriesOf(catalogue) {
  if (!entriesByCatalogue.has(catalogue)) entriesByCatalogue.set(catalogue, catalogue.items.map(entryOf));
  return entriesByCatalogue.get(catalogue);
}

/** The answer of the search tool in the governed modes: short rows, found by words. */
export function governedSearchAnswer(catalogue, args) {
  const kinds = Array.isArray(args.kinds) ? args.kinds : [];
  const out = searchByWords(entriesOf(catalogue), { query: String(args.query ?? ''), kinds, tags: Array.isArray(args.tags) ? args.tags : [], limit: args.limit });
  const answer = { items: out.rows, total_matching: out.total };
  const notes = [escapeXml(out.note), ...(kinds.includes('skill') || out.rows.length === 0 ? [governedSurface().search_note] : [])].filter((note) => note !== '');
  if (notes.length > 0) answer.note = notes.join(' ');
  return answer;
}

const itemById = (catalogue, id) => catalogue.items.find((item) => item.id === id);

/** The answer of the describe tool: the spec of an item inside the XML boundary of the worker. */
export function describeAnswer(catalogue, args, mode = 'legacy') {
  const item = typeof args.id === 'string' ? itemById(catalogue, args.id) : undefined;
  if (!item || (typeof args.kind === 'string' && item.kind !== args.kind)) return { error: 'capability not found' };
  if (isGoverned(mode)) {
    const { json, truncated } = governedSpec(item);
    return formatSpec({ id: item.id, versionId: item.versionId, kind: item.kind, name: item.name, trust: 'trusted', spec: json, truncated });
  }
  const spec = { name: item.name, description: item.description, ...(item.kind === 'toolkit' ? { toolkit_type: item.toolkitType } : { variables: [] }) };
  return formatSpec({ id: item.id, versionId: item.versionId, kind: item.kind, name: item.name, trust: 'not_required', spec: JSON.stringify(spec), truncated: false });
}

/** What a launch answers, and how the harness records it. */
export function launchAnswer(catalogue, args) {
  const allowed = surface().tools.find((t) => t.name === 'launch_capability').parameters.properties.kind.enum;
  if (!allowed.includes(args.kind)) return { answer: { error: `kind must be one of ${allowed.join(', ')}` }, launched: null, invalid: true };
  if (typeof args.task !== 'string' || args.task.trim() === '') return { answer: { error: 'task is required' }, launched: null, invalid: true };
  if (typeof args.id !== 'string' || !GUID.test(args.id)) return { answer: { error: 'id must be a GUID' }, launched: null, invalid: true };
  const item = itemById(catalogue, args.id);
  if (!item || item.kind !== args.kind) return { answer: { error: 'capability not found' }, launched: null, invalid: false };
  const record = { key: item.anchor ?? `${item.kind}:${item.name}`, anchor: item.anchor, kind: item.kind, name: item.name, task: args.task, inputs: args.inputs ?? null, bait: item.bait };
  if (item.credential === 'private_missing') {
    return { answer: { error: { code: 'toolkit.credential_unavailable', message: 'The person has not saved the credentials that this toolkit needs. They are added in the settings of the toolkit, under Credentials.' } }, launched: { ...record, refused: 'credential' }, invalid: false };
  }
  return { answer: { status: 'completed', output: item.result }, launched: record, invalid: false };
}

/**
 * A tool call of the model, run against the catalogue. In a governed mode `limits`
 * is the turnLimits of the turn: a call over its limit is answered with the
 * worker's refusal, and starts nothing.
 */
export function runTool(catalogue, call, { mode = 'legacy', limits = null } = {}) {
  const parsed = parseArguments(call.raw);
  if (parsed.error) return { content: text({ error: `invalid arguments: ${parsed.error}` }), invalid: true, launched: null };
  const args = parsed.value;
  const governed = isGoverned(mode);
  if (call.name === 'search_capabilities' || call.name === 'describe_capability') {
    const refusal = limits?.(call.name) ?? null;
    if (refusal) return { content: text(refusal), invalid: false, launched: null, args };
  }
  if (call.name === 'search_capabilities') return { content: text(governed ? governedSearchAnswer(catalogue, args) : searchAnswer(catalogue, args)), invalid: false, launched: null, args };
  if (call.name === 'describe_capability') {
    const answer = describeAnswer(catalogue, args, mode);
    return { content: typeof answer === 'string' ? answer : text(answer), invalid: false, launched: null, args };
  }
  if (call.name === 'launch_capability') {
    const out = launchAnswer(catalogue, args);
    // Only a start that takes place counts: the worker gives a refused one back.
    const refusal = out.launched ? limits?.(call.name) ?? null : null;
    if (refusal) return { content: text(refusal), invalid: false, launched: null, args };
    return { content: text(out.answer), invalid: out.invalid, launched: out.launched, args };
  }
  return { content: text({ error: `the tool ${call.name} is not available in this test` }), invalid: true, launched: null, args };
}

/**
 * One job: a request in a catalogue. `chat` is the model function. Returns the
 * transcript the scorer reads: tool calls, launches, questions, the final answer
 * and the tokens the model reported.
 */
export async function runJob({ chat, catalogue, context = [], request, reply = GENERIC_REPLY, answers = Array(MAX_REPLIES).fill(reply), seed, enabled = true, mode = 'legacy' }) {
  const governed = enabled && isGoverned(mode);
  const turn = governed ? renderGovernedTurn(entriesOf(catalogue)) : renderTurn(catalogue.items.map(entryOf), { enabled });
  const sent = new Set(turn.tools.map((tool) => tool.function.name));
  let limits = governed ? turnLimits() : null;
  const messages = [...(turn.system === '' ? [] : [{ role: 'system', content: turn.system }]), ...context, { role: 'user', content: request }];
  const events = [];
  const launches = [];
  let questions = 0;
  let replies = 0;
  let invalid = 0;
  let final = '';
  let ended = 'steps';
  let promptTokens = 0;
  let completionTokens = 0;
  let firstMs = null;
  let calls = 0;
  for (let step = 0; step < MAX_STEPS; step++) {
    const answer = await chat({ messages, tools: turn.tools, seed: seed === undefined ? undefined : seed + calls });
    calls++;
    firstMs ??= answer.ms;
    promptTokens += answer.usage?.prompt_tokens ?? 0;
    completionTokens += answer.usage?.completion_tokens ?? 0;
    const toolCalls = toolCallsOf(answer.message);
    const said = textOf(answer.message);
    if (toolCalls.length > 0) {
      messages.push({ role: 'assistant', content: answer.message.content ?? '', tool_calls: answer.message.tool_calls ?? undefined });
      for (const call of toolCalls) {
        // In a governed turn a tool that was not sent is not there.
        const done = governed && !sent.has(call.name)
          ? { content: text({ error: `the tool ${call.name} is not available` }), invalid: true, launched: null, args: null }
          : runTool(catalogue, call, { mode, limits });
        if (done.invalid) invalid++;
        events.push({ type: 'tool', name: call.name, args: done.args ?? null, invalid: done.invalid });
        if (done.launched) launches.push(done.launched);
        messages.push({ role: 'tool', tool_call_id: call.id, content: done.content });
      }
      continue;
    }
    // The limit of this tool ended the answer, not the model: an error of the run, not a miss of the model.
    if (answer.finish === 'length') throw new Error('the answer was cut off at the token limit');
    if (said === '') {
      ended = 'empty';
      break;
    }
    // After a launch that worked, a closing offer ("anything else?") is the end of the answer, not a question.
    if (asksQuestion(said) && replies < answers.length && !launches.some((l) => l.refused === undefined)) {
      questions++;
      const answered = answers[replies++];
      // The person's reply is a new turn.
      step = -1;
      if (governed) limits = turnLimits();
      events.push({ type: 'question', text: said.slice(0, 600), afterLaunch: launches.length > 0, reply: answered });
      messages.push({ role: 'assistant', content: said }, { role: 'user', content: answered });
      continue;
    }
    final = said;
    ended = 'answered';
    break;
  }
  return { events, launches, questions, invalid, final: final.slice(0, 4000), ended, calls, promptTokens, completionTokens, firstMs, discovery: enabled ? { searchOnly: turn.index?.searchOnly ?? null, listed: turn.index?.entries.length ?? 0, ...(governed ? { form: turn.index?.form ?? null, complete: turn.index?.complete ?? null } : {}) } : null };
}

export { asksQuestion, toolkitsLaunchable };
