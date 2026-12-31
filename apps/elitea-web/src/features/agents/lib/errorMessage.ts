import { EliteaApiError } from '@/shared/api/generated/mutator';
import { readableErrorMessage, serverErrorSentence } from '@/shared/api/serverErrorMessage';

/**
 * The sentence for a person when an application call fails: the sentence of the
 * server, or one for the kind of failure (`readableErrorMessage`). The
 * `message` of an `EliteaApiError` is the `eliteaFetch: <status> from <url>`
 * request line, which says nothing a person can use.
 *
 * The baseline `buildErrorMessage` had a table for the RTK-Query error shape
 * and the pydantic per-field envelope. The Go backend answers with a flat
 * `{"error": "message"}` body, so no table is needed.
 */
export function applicationErrorMessage(error: unknown): string {
  return readableErrorMessage(error);
}

/**
 * `applicationErrorMessage(error) || fallback` — but honest about WHEN a
 * shape is genuinely parseable, unlike `applicationErrorMessage` alone.
 *
 * **Confirmed regression fix (A1-application-chat cluster, finding 3):**
 * `useApplicationChatStreaming.hooks.ts`'s `onDeleteMessage`/
 * `onDeleteAllMessages` port `useApplicationChat.hooks.js:627,669`'s
 * `buildErrorMessage(result.error) || 'Failed to delete the message, please
 * try again.'` — a pattern that only works if the left side can actually
 * come back falsy for a shape it can't meaningfully describe. Baseline's
 * `buildErrorMessage` (the old RTK-Query/pydantic-envelope parser) does that
 * for an unrecognised shape; `applicationErrorMessage` does NOT — for any
 * non-`Error`, non-`string` rejection (e.g. a plain object) it falls through
 * to `String(error)`, which degrades to the literal `"[object Object]"`
 * (always truthy), so the `||` never reaches the friendly fallback and the
 * user sees that literal string. This helper restores the baseline's actual
 * fallback behaviour without changing `applicationErrorMessage`'s own
 * documented, tested, "stringify anything" contract (used elsewhere for
 * genuinely-always-real-Error `EliteaApiError` rejections): only an `Error`
 * instance or a `string` counts as "parseable" here; anything else means
 * `fallback`.
 */
export function applicationErrorMessageOrFallback(error: unknown, fallback: string): string {
  return error instanceof Error || typeof error === 'string' ? applicationErrorMessage(error) || fallback : fallback;
}

/**
 * The SERVER's own explanation, when it sent one.
 *
 * #147. `applicationErrorMessage` above returns `EliteaApiError.message`,
 * which `mutator.ts`'s `describeFailure` builds as
 * `eliteaFetch: 400 from <url>`. That string is a diagnostic, not an
 * explanation, and putting it in front of a user is the same as saying
 * nothing. The application endpoints answer a refusal with a flat
 * `{"error": "message"}` body (the convention `applicationErrorMessage`'s own
 * doc comment cites), and `HttpFailure.body` holds it parsed. The delete
 * endpoint's refusal — "Unpublish first. Cannot delete a published
 * version." — reaches the user only through this function.
 *
 * The body is read by the shared `serverErrorSentence`
 * (`shared/api/serverErrorMessage.ts`, issue 1848), as every feature does.
 *
 * `applicationErrorMessage` keeps its contract unchanged; every existing
 * caller still gets exactly what it got.
 */
export function applicationServerErrorMessage(error: unknown, fallback: string): string {
  if (error instanceof EliteaApiError) {
    /* `fallback`, never `error.message`: for an `EliteaApiError` that message
       is always the `eliteaFetch: <status> from <url>` diagnostic. A refusal
       the server did not explain is better reported in the app's own words. */
    return error.failure.kind === 'http' ? (serverErrorSentence(error.failure.body) ?? fallback) : fallback;
  }
  return applicationErrorMessageOrFallback(error, fallback);
}

/** The `code` of the server's refusal of a bad `meta.context` block (ADR-0050 decision 9). */
const CONTEXT_BLOCK_INVALID = 'context_block_invalid';

/**
 * The server's text when a save was refused for the agent's `meta.context`
 * block (422 `context_block_invalid`), for the Conversation history field;
 * `undefined` for any other failure, which the page's banner reports.
 */
export function contextBlockRefusal(error: unknown): string | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http' || error.failure.status !== 422) return undefined;
  const body = error.failure.body;
  if (typeof body !== 'object' || body === null || (body as Record<string, unknown>)['code'] !== CONTEXT_BLOCK_INVALID) {
    return undefined;
  }
  return serverErrorSentence(body);
}
