/**
 * The server's own sentence for a refused call (issue 1848), read ONE way.
 *
 * `EliteaApiError.message` is the `eliteaFetch: <status> from <url>`
 * diagnostic `mutator.ts`'s `describeFailure` builds: a URL is not an
 * explanation, and putting it in front of a person says nothing. The Go
 * handlers answer a refusal with the flat `{"error": "…"}` body
 * (`pkg/apierr`), a few older routes with `{"message": "…"}` or a plain
 * string, and `HttpFailure.body` holds it parsed.
 *
 * Every feature used to carry its own copy of this reader (agents, agent
 * teams, webhooks, memories, proposals, agent memory, evaluation, model
 * configuration); the copies differed (some read `message` or a string body,
 * some did not), so the same refusal read differently across the app.
 */
import { t } from '@/shared/i18n';

import { EliteaApiError } from './generated/mutator';

/**
 * A plain-text body that only restates the status: Go's stock `net/http`
 * lines (`http.Error(w, http.StatusText(code), code)`, the default mux's
 * `404 page not found`). The caller's own translated sentence for the status
 * says more than these do.
 */
const STOCK_STATUS_LINE =
  /^(?:\d{3} page not found|bad request|unauthorized|forbidden|not found|method not allowed|conflict|gone|payload too large|request entity too large|unsupported media type|unprocessable entity|too many requests|internal server error|not implemented|bad gateway|service unavailable|gateway timeout)$/i;

/**
 * The sentence a refusal body carries: a plain-text body (a Go `http.Error`
 * line, trimmed), else the object's non-empty `error`, else its non-empty
 * `message`. `undefined` when the body says nothing readable — an empty body,
 * markup (a proxy's HTML error page is not a sentence for a person), or a
 * stock status line.
 */
export function serverErrorSentence(body: unknown): string | undefined {
  if (typeof body === 'string') {
    const text = body.trim();
    return text === '' || text.startsWith('<') || STOCK_STATUS_LINE.test(text) ? undefined : text;
  }
  if (typeof body !== 'object' || body === null) return undefined;
  const record = body as Record<string, unknown>;
  for (const key of ['error', 'message']) {
    const detail = record[key];
    if (typeof detail === 'string' && detail !== '') return detail;
  }
  return undefined;
}

/** The server's sentence for a failed call: an HTTP refusal whose body carries one. `undefined` for anything else (network, abort, a thrown `Error`). */
export function serverErrorOf(error: unknown): string | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http') return undefined;
  return serverErrorSentence(error.failure.body);
}

/** The server's sentence for a failed call, else `fallback` (never the `eliteaFetch` diagnostic). */
export function serverErrorMessage(error: unknown, fallback: string): string {
  return serverErrorOf(error) ?? fallback;
}

/**
 * A sentence for a person for ANY failed call (#4940), never the `eliteaFetch: <status> from <url>` diagnostic.
 *
 * The server's own sentence when the refusal body has one (it names the failing item, for example the skill in a
 * plugin ZIP). Else a sentence for the kind of failure. An error that is not an `EliteaApiError` keeps its own
 * message: it was written by our code, for a person.
 */
export function readableErrorMessage(error: unknown): string {
  const sentence = serverErrorOf(error);
  if (sentence !== undefined) return sentence;
  if (!(error instanceof EliteaApiError)) return error instanceof Error ? error.message : String(error);
  switch (error.failure.kind) {
    case 'http':
      return t('shared.apiError.refused', 'The server refused the request ({{status}}). Try again, or contact support if it keeps failing.', { status: error.failure.status });
    case 'auth':
      return t('shared.apiError.auth', 'Your session has ended. Sign in again.');
    case 'network':
      return t('shared.apiError.network', 'The server did not answer. Check your connection and try again.');
    case 'aborted':
      return t('shared.apiError.aborted', 'The request was cancelled.');
    default:
      return error.failure satisfies never;
  }
}
