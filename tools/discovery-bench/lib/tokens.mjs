// The tokens that Auto-discovery adds to a turn: the system prompt (preamble and
// list) and the tool definitions. With a model endpoint, the tokens are the ones
// the server reports for a request of one token of output, minus the same
// request without them (as tools/tool-surface-bench/measure-tokens.mjs does).
// Without one, they are an estimate: bytes / 4 for text, bytes x 3/8 for
// definitions, and the report says so.
import { entryOf, generateCatalogue } from './catalogue.mjs';
import { isGoverned, renderGovernedTurn } from './governed.mjs';
import { estimateTokens, estimateToolTokens, renderTurn } from './render.mjs';

export const TOKEN_SIZES = [5, 50, 500, 5000];
/** In the governed modes the list is dearest just before it goes from names to counts, which is at 48 items for the default seed (a test holds it). */
export const GOVERNED_TOKEN_SIZES = [5, 48, 50, 500, 5000];
export const tokenSizes = (mode) => (isGoverned(mode) ? GOVERNED_TOKEN_SIZES : TOKEN_SIZES);
const PROBE = 'Hello.';

/** The estimate of what a rendered turn adds. */
export function estimateAdded(turn) {
  if (turn.system === '' && turn.tools.length === 0) return { system: 0, tools: 0, total: 0 };
  const system = estimateTokens(turn.system);
  const tools = turn.tools.length === 0 ? 0 : estimateToolTokens(turn.tools);
  return { system, tools, total: system + tools };
}

async function promptTokens(chat, turn) {
  const messages = [...(turn.system === '' ? [] : [{ role: 'system', content: turn.system }]), { role: 'user', content: PROBE }];
  const answer = await chat({ messages, tools: turn.tools, maxTokens: 1, seed: 1 });
  const used = answer.usage?.prompt_tokens;
  if (!Number.isFinite(used)) throw new Error('the server reported no prompt tokens');
  return used;
}

/**
 * The added tokens per catalogue size, and for a project with nothing to find.
 * `chat` may be null (an estimate only).
 */
export async function measureTokens({ chat = null, seed = 20261231, mode = 'legacy', sizes = tokenSizes(mode), kinds }) {
  const off = renderTurn([], { enabled: false });
  const rows = [];
  let source = chat ? 'measured' : 'estimated';
  let base = 0;
  if (chat) {
    try {
      base = await promptTokens(chat, off);
    } catch {
      source = 'estimated';
    }
  }
  const added = async (entries) => {
    const turn = isGoverned(mode) ? renderGovernedTurn(entries) : renderTurn(entries);
    const est = estimateAdded(turn);
    const list = estimateTokens(turn.stage1);
    if (source === 'estimated') return { ...est, list };
    return { ...est, total: (await promptTokens(chat, turn)) - base, list };
  };
  for (const size of sizes) {
    const catalogue = generateCatalogue({ seed, size, kinds });
    rows.push({ size, ...(await added(catalogue.items.map(entryOf))) });
  }
  const nothing = await added([]);
  return { source, rows, nothing: nothing.total, off: 0 };
}

/** The measures of marks.mjs from `measureTokens`. */
export function tokenMeasures(result) {
  const worst = result.rows.reduce((a, b) => (b.total > a.total ? b : a));
  const sizes = result.rows.map((r) => `${r.size}: ${r.total}`).join(', ');
  return {
    added_tokens_on: { n: result.rows.length, value: worst.total, interval: null, detail: `${result.source}; by catalogue size ${sizes}` },
    added_tokens_idle: { n: 2, value: Math.max(result.off, result.nothing), interval: null, detail: `${result.source}; discovery off ${result.off}, nothing to find ${result.nothing}` },
  };
}
