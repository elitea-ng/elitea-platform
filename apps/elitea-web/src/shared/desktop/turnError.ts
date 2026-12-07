/**
 * A desktop turn's failure as the host sends it (IPC.md `error`), and the support reference it may carry
 * (ADR-0058 E8.13b, issue 2450).
 */

/**
 * A turn's failure (IPC.md `error`). A gateway refusal that maps to a blocked notice kind (ADR-0058 E6.5) has a neutral
 * `message` and, when the gateway sent them, the guardrail `stage` and the support `reference` (32 lower-case hex
 * characters); a throttle has its `retry_after` in seconds. `execution_id` is the turn's, for the guardrail notices
 * route. `support_ref` is the failed call's support reference (E8.13b). All of them are optional: an older host sends
 * `{code, message}` only.
 */
export interface TurnErrorPayload {
  code: string;
  message: string;
  stage?: string;
  reference?: string;
  retry_after?: number;
  execution_id?: string;
  /**
   * The platform's support reference of the call that failed (ADR-0058 E8.13b): a platform answer's
   * `X-Elitea-Support-Ref`, or the model call's. Absent for a failure on the computer alone, and from an older host.
   */
  support_ref?: string;
}

const MAX_SUPPORT_REF_LENGTH = 128;
const SAFE_SUPPORT_REF = /^[A-Za-z0-9_.:-]+$/;

/**
 * The support reference of a turn's failure when it can be shown and copied: a plain identifier (letters, digits,
 * `_ . : -`) of at most 128 characters, trimmed. Anything else from the host is dropped; absent: `undefined`.
 */
export function turnSupportRef(error: Pick<TurnErrorPayload, 'support_ref'>): string | undefined {
  const value = error.support_ref;
  if (typeof value !== 'string') return undefined;
  const trimmed = value.trim();
  if (trimmed === '' || trimmed.length > MAX_SUPPORT_REF_LENGTH || !SAFE_SUPPORT_REF.test(trimmed)) return undefined;
  return trimmed;
}
