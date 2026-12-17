/**
 * What an Ask question sends and what its answer holds, apart from the hook
 * that drives the run (`useInventoryAsk`): the transcript types, the
 * `investigate` arguments (`history`, `llm_model`), and the readers for the
 * answer document (`citations`, `entities`). Pure, so each is tested alone.
 */
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { serverErrorOf } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';

/** The most history entries one question sends: the engine keeps this many. */
export const ASK_HISTORY_LIMIT = 10;

/** How elitea-main words a model outside the catalogue (providerhost/material). */
const MODEL_REFUSAL = /^model not available/i;

/** One thing an answer cites: an entity by name, or a source file. */
export type AskCitation =
  | { readonly kind: 'entity'; readonly name: string }
  | { readonly kind: 'file'; readonly source: string; readonly path: string };

/** One exchange, as the transcript holds it. */
export interface AskTurn {
  readonly question: string;
  /** Markdown, as the model wrote it. */
  readonly answer: string;
  /** What the agent said it used, deduplicated, in the engine's order. */
  readonly citations: readonly AskCitation[];
  /** A resumed turn the server stored as failed: `answer` is the reason. */
  readonly failed?: boolean;
  /** The ids of the graph entities the answer drew on (`entities`, #3970). */
  readonly entityIds?: readonly string[];
}

/** One entry of the `history` argument. */
export interface AskHistoryEntry {
  readonly role: 'user' | 'assistant';
  readonly content: string;
}

/**
 * The `history` a question sends: the completed turns it starts from, as
 * alternating user/assistant entries, oldest first, the last
 * `ASK_HISTORY_LIMIT` of them. A failed turn is dropped whole — its question
 * included, so the history still alternates.
 */
export function askHistory(turns: readonly AskTurn[]): readonly AskHistoryEntry[] {
  const entries: AskHistoryEntry[] = [];
  for (const turn of turns) {
    if (turn.failed === true || turn.answer.trim() === '') continue;
    entries.push({ role: 'user', content: turn.question }, { role: 'assistant', content: turn.answer });
  }
  return entries.slice(-ASK_HISTORY_LIMIT);
}

/** The ids `entities` lists, as text, without blanks or repeats. */
function answerEntityIds(document: Record<string, unknown> | undefined): readonly string[] {
  const raw = document?.['entities'];
  if (!Array.isArray(raw)) return [];
  const ids = (raw as readonly unknown[]).filter((id): id is string => typeof id === 'string' && id !== '');
  return [...new Set(ids)];
}

/** `entityIds` for a turn, only when the answer named any: a turn without stays as it was. */
export function entityIdsField(document: Record<string, unknown> | undefined): { readonly entityIds?: readonly string[] } {
  const ids = answerEntityIds(document);
  return ids.length === 0 ? {} : { entityIds: ids };
}

/**
 * The sentence for an invoke that was refused. A model outside the catalogue
 * gets its own message, naming what to do; any other refusal shows the
 * server's sentence, and a failure with none the generic one — never the
 * `eliteaFetch: 400 from …` diagnostic, which is a URL and not a reason.
 */
export function refusalText(reason: unknown): string {
  const sentence = serverErrorOf(reason);
  if (sentence !== undefined && MODEL_REFUSAL.test(sentence)) {
    return t(
      'inventory.ask.modelRefused',
      'The chosen model is not available in this project. Choose another model, or use the toolkit default.',
    );
  }
  if (sentence !== undefined) return sentence;
  // A failure of this app's own (an accepted invoke that named no
  // invocation) carries a sentence of its own; an HTTP one without a body
  // carries only the URL, which is not a reason.
  if (reason instanceof Error && !(reason instanceof EliteaApiError)) return reason.message;
  return t('inventory.ask.startFailed', 'The question could not be asked.');
}

function text(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

/** One `citations` item, or null when it names nothing usable. */
function citation(entry: unknown): AskCitation | null {
  if (typeof entry !== 'object' || entry === null) return null;
  const record = entry as Record<string, unknown>;
  const name = text(record['entity_name']);
  if (name !== '') return { kind: 'entity', name };
  const source = text(record['source_toolkit']);
  const path = text(record['file_path']);
  // A file citation without a path (the engine writes `null` when a
  // `Source:` line named a toolkit and nothing after it) points at nothing.
  return source !== '' && path !== '' ? { kind: 'file', source, path } : null;
}

/**
 * The citations the agent made, with the unusable and repeated ones dropped.
 * Also read for a resumed turn (`askHistoryApi`), so it shows the same chips.
 */
export function citedSources(document: Record<string, unknown> | undefined): readonly AskCitation[] {
  const raw = document?.['citations'];
  if (!Array.isArray(raw)) return [];
  const seen = new Set<string>();
  const citations: AskCitation[] = [];
  for (const entry of raw as readonly unknown[]) {
    const parsed = citation(entry);
    if (parsed === null) continue;
    const key = parsed.kind === 'entity' ? `entity:${parsed.name}` : `file:${parsed.source}:${parsed.path}`;
    if (seen.has(key)) continue;
    seen.add(key);
    citations.push(parsed);
  }
  return citations;
}

/** `investigate`'s arguments: `history` when there is one, `llm_model` when one was chosen. */
export function askParams(question: string, turns: readonly AskTurn[], model: string): Record<string, unknown> {
  const history = askHistory(turns);
  return {
    question,
    output_format: 'json',
    ...(history.length === 0 ? {} : { history }),
    ...(model === '' ? {} : { llm_model: model }),
  };
}
