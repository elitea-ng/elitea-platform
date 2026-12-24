/**
 * One `wikis_query` tool run from the browser (issue 3994 L3/L4): invoke, then
 * poll until it ends, then the text it answered.
 *
 * THE FACADE, NOT A NEW OPERATION. `search_wiki` and `search_symbols` are the
 * `wikis_query` toolkit's own tools, so the palette runs them the way an agent
 * does: `invokeDeepWikiTool` names the wiki toolkit by id
 * (`wikis_toolkit`), the facade expands that reference under the caller's own
 * project membership, and the engine searches the wiki's index. No synchronous
 * search route was added to the contract: the measured round trip (see
 * `POLL_DELAYS_MS`) is short enough for a debounced palette.
 *
 * NOT THE GENERATED HOOK. `useInvokeDeepWikiTool` is a query hook (orval's
 * `useQuery: true`), which would re-send the POST on refocus and reconnect;
 * the plain functions are the house convention (`wikiChatApi.ts`).
 *
 * A SHORT, GROWING POLL. A search answers in well under a second, so the
 * chat's fixed 2 s interval would be most of the wait. The first poll goes
 * out after 100 ms and the gap grows to 1 s; a run that has not ended after
 * `DEADLINE_MS` is abandoned (the palette shows its local hits regardless).
 */
import { invocationIdFrom, terminalOutcome, type InvocationPoll } from '@/entities/provider-run';
import { getDeepWikiInvocation, invokeDeepWikiTool } from '@/shared/api/generated/deepwiki/deepwiki';
import { unwrapBody } from '@/shared/api/unwrap';
import { wireId } from '@elitea/client-core/ids';

/** The wiki a query runs against: its toolkit, and the models its settings name. */
export interface WikiQueryTarget {
  readonly projectId: string;
  readonly toolkitId: string;
  /** The toolkit's chat model; the facade builds the engine's `llm_settings` (and its embedding grant) from it. */
  readonly llmModel: string;
  /** The toolkit's embedding model, as its settings store it; undefined when it names none. */
  readonly embeddingModel: unknown;
  /** The open version's cache pin (`chatPinsFor`): searches that version's index when it is one. */
  readonly repoIdentifierOverride?: string | undefined;
}

/** The provider's name for the read-only toolkit the two search tools belong to. */
const QUERY_TOOLKIT = 'wikis_query';
const POLL_DELAYS_MS = [100, 150, 250, 400, 600, 800, 1000] as const;
const DEADLINE_MS = 20_000;

function wait(ms: number, signal: AbortSignal | undefined): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(new DOMException('Aborted', 'AbortError'));
      return;
    }
    const onAbort = () => {
      clearTimeout(timer);
      reject(new DOMException('Aborted', 'AbortError'));
    };
    // The listener goes with the wait: a long poll must not pile one up per step.
    const timer = setTimeout(() => {
      signal?.removeEventListener('abort', onAbort);
      resolve();
    }, ms);
    signal?.addEventListener('abort', onAbort, { once: true });
  });
}

/** The configuration an invocation names its wiki by; the facade expands the reference. */
function configurationOf(target: WikiQueryTarget): Record<string, unknown> {
  return {
    wikis_toolkit: wireId(target.toolkitId),
    ...(target.llmModel === '' ? {} : { llm_model: target.llmModel }),
    ...(target.embeddingModel === undefined || target.embeddingModel === '' ? {} : { embedding_model: target.embeddingModel }),
  };
}

/**
 * The text a finished run answered. The facade's `result` is the composed
 * object list as JSON (`[{object_type, result_target, data}]`); an older or
 * fixture shape may be one object or the bare text.
 */
export function resultText(result: string): string {
  let parsed: unknown;
  try {
    parsed = JSON.parse(result);
  } catch {
    return result;
  }
  const items: readonly unknown[] = Array.isArray(parsed) ? (parsed as unknown[]) : [parsed];
  const texts = items
    .map((item) => (typeof item === 'object' && item !== null ? (item as { data?: unknown }).data : item))
    .filter((data): data is string => typeof data === 'string');
  return texts.length > 0 ? texts.join('\n') : typeof parsed === 'string' ? parsed : '';
}

/** Run `tool` with `parameters` and return its text; throws on a refusal, a failed run or the deadline. */
export async function runWikiQueryTool(
  target: WikiQueryTarget,
  tool: string,
  parameters: Record<string, unknown>,
  signal?: AbortSignal,
): Promise<string> {
  const projectId = wireId(target.projectId);
  const response = await invokeDeepWikiTool(
    projectId,
    QUERY_TOOLKIT,
    tool,
    {
      configuration: { parameters: configurationOf(target) },
      parameters: {
        ...parameters,
        ...(target.repoIdentifierOverride ? { repo_identifier_override: target.repoIdentifierOverride } : {}),
      },
    },
    signal === undefined ? undefined : { signal },
  );
  const id = invocationIdFrom(unwrapBody(response), 'The search was accepted but returned no invocation to follow.');
  const started = Date.now();
  for (let attempt = 0; Date.now() - started < DEADLINE_MS; attempt += 1) {
    await wait(POLL_DELAYS_MS[Math.min(attempt, POLL_DELAYS_MS.length - 1)] ?? 1000, signal);
    const poll = unwrapBody(
      await getDeepWikiInvocation(projectId, QUERY_TOOLKIT, tool, id, signal === undefined ? undefined : { signal }),
    ) as InvocationPoll | undefined;
    const outcome = terminalOutcome(poll, 'The search failed.');
    if (outcome?.kind === 'completed') return resultText(outcome.result);
    if (outcome?.kind === 'failed') throw new Error(outcome.message);
  }
  throw new Error('The search did not finish in time.');
}
