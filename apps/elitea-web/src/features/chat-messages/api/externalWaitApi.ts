/**
 * api/externalWaitApi.ts — the "wait for CI" routes of ADR-0045 Amendment 1
 * (story C3, issue 4122), through the same mutator the generated client uses.
 *
 *   GET  /elitea_core/task/prompt_lib/{projectId}/{responseMessageId}/external-waits
 *   POST …/external-waits/{waitId}/check      ("Check now")
 *   POST …/external-waits/{waitId}/continue   ("Continue now")
 *
 * TODO(contract): hand-written until the v2.yaml PR for these three operations
 * lands. Then this module switches to the generated operations and the
 * `externalWaits.*` entries of `endpoints.manifest.json` become `generated`.
 *
 * Every answer becomes a value: nothing here throws or retries on its own. A
 * 409 `external_wait_not_open` is quiet (the wait ended elsewhere; the caller
 * refreshes), a 429 carries the seconds to wait. Path segments are ids the
 * server minted and are checked before use, so no value can address another
 * route.
 */
import { EliteaApiError, eliteaFetch } from '@/shared/api/generated/mutator';

import {
  EXTERNAL_WAIT_UUID as UUID,
  ExternalWaitCheckAnswerSchema as CheckAnswerSchema,
  ExternalWaitContinueAnswerSchema as ContinueAnswerSchema,
  ExternalWaitListSchema as WaitListSchema,
  type ExternalWait,
  type ExternalWaitCheckAnswer,
} from '../lib/externalWait';

const PROJECT_ID = /^[1-9][0-9]{0,18}$/u;
/** Seconds to wait when a 429 names none. */
const DEFAULT_RETRY_AFTER_SECONDS = 10;

export type ExternalWaitRefusal = 'invalid' | 'forbidden' | 'not_found' | 'unavailable';

export type ExternalWaitCheckOutcome =
  | { readonly kind: 'checked'; readonly answer: ExternalWaitCheckAnswer }
  | { readonly kind: 'closed' }
  | { readonly kind: 'too_soon'; readonly retryAfterSeconds: number }
  | { readonly kind: 'refused'; readonly reason: ExternalWaitRefusal };

export type ExternalWaitContinueOutcome =
  | { readonly kind: 'continued'; readonly replay: boolean }
  | { readonly kind: 'closed' }
  | { readonly kind: 'refused'; readonly reason: ExternalWaitRefusal };

interface Envelope {
  readonly data: unknown;
}

function prefix(projectId: string | number | undefined, responseMessageId: string): string | undefined {
  const project = String(projectId ?? '');
  if (!PROJECT_ID.test(project) || !UUID.test(responseMessageId)) return undefined;
  return `/elitea_core/task/prompt_lib/${project}/${responseMessageId}/external-waits`;
}

function errorCodeOf(body: unknown): string {
  const code = typeof body === 'object' && body !== null ? (body as { error?: unknown }).error : undefined;
  return typeof code === 'string' ? code : '';
}

/** The `Retry-After` seconds of a 429, else the body's `retry_after_seconds`, else the default. */
function retryAfterOf(failure: { readonly retryAfterSeconds?: number | undefined; readonly body?: unknown }): number {
  if (failure.retryAfterSeconds !== undefined && failure.retryAfterSeconds > 0) return failure.retryAfterSeconds;
  const fromBody = typeof failure.body === 'object' && failure.body !== null ? (failure.body as { retry_after_seconds?: unknown }).retry_after_seconds : undefined;
  return typeof fromBody === 'number' && Number.isInteger(fromBody) && fromBody > 0 ? fromBody : DEFAULT_RETRY_AFTER_SECONDS;
}

/** The refusal an error is, or `closed` for `external_wait_not_open`, or `too_soon` for a 429. */
type Classified =
  | { readonly kind: 'closed' }
  | { readonly kind: 'too_soon'; readonly retryAfterSeconds: number }
  | { readonly kind: 'refused'; readonly reason: ExternalWaitRefusal };

function classify(error: unknown): Classified {
  if (!(error instanceof EliteaApiError)) return { kind: 'refused', reason: 'unavailable' };
  const failure = error.failure;
  if (failure.kind === 'auth') return { kind: 'refused', reason: 'forbidden' };
  if (failure.kind !== 'http') return { kind: 'refused', reason: 'unavailable' };
  const code = errorCodeOf(failure.body);
  switch (failure.status) {
    case 409:
      return code === 'external_wait_not_open' ? { kind: 'closed' } : { kind: 'refused', reason: 'unavailable' };
    case 429:
      return code === 'external_wait_check_too_soon' || code === '' ? { kind: 'too_soon', retryAfterSeconds: retryAfterOf(failure) } : { kind: 'refused', reason: 'unavailable' };
    case 400:
      return { kind: 'refused', reason: 'invalid' };
    case 403:
      return { kind: 'refused', reason: 'forbidden' };
    case 404:
      return { kind: 'refused', reason: 'not_found' };
    default:
      return { kind: 'refused', reason: 'unavailable' };
  }
}

/** `eliteaFetch` answers the `{data, status, headers}` envelope cast to its type parameter: unwrap it in this one place. */
async function send(url: string, method: 'GET' | 'POST'): Promise<unknown> {
  const envelope = await eliteaFetch<Envelope>(url, { method });
  return envelope.data;
}

/** The open waits of one response, or `undefined` when they could not be read. */
export async function listExternalWaits(
  projectId: string | number | undefined,
  responseMessageId: string,
): Promise<readonly ExternalWait[] | undefined> {
  const base = prefix(projectId, responseMessageId);
  if (base === undefined) return undefined;
  try {
    const parsed = WaitListSchema.safeParse(await send(base, 'GET'));
    return parsed.success ? parsed.data.waits : undefined;
  } catch {
    return undefined;
  }
}

/** "Check now": poll the wait's pull request once, ahead of the schedule. */
export async function checkExternalWait(
  projectId: string | number | undefined,
  responseMessageId: string,
  waitId: string,
): Promise<ExternalWaitCheckOutcome> {
  const base = prefix(projectId, responseMessageId);
  if (base === undefined || !UUID.test(waitId)) return { kind: 'refused', reason: 'invalid' };
  try {
    const parsed = CheckAnswerSchema.safeParse(await send(`${base}/${waitId}/check`, 'POST'));
    return parsed.success ? { kind: 'checked', answer: parsed.data } : { kind: 'refused', reason: 'unavailable' };
  } catch (error) {
    return classify(error);
  }
}

/** "Continue now": end the wait and resume the run without waiting for CI. */
export async function continueExternalWait(
  projectId: string | number | undefined,
  responseMessageId: string,
  waitId: string,
): Promise<ExternalWaitContinueOutcome> {
  const base = prefix(projectId, responseMessageId);
  if (base === undefined || !UUID.test(waitId)) return { kind: 'refused', reason: 'invalid' };
  try {
    const parsed = ContinueAnswerSchema.safeParse(await send(`${base}/${waitId}/continue`, 'POST'));
    return parsed.success ? { kind: 'continued', replay: parsed.data.replay } : { kind: 'refused', reason: 'unavailable' };
  } catch (error) {
    const classified = classify(error);
    return classified.kind === 'too_soon' ? { kind: 'refused', reason: 'unavailable' } : classified;
  }
}
