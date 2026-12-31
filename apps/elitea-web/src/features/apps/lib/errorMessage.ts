import { readableErrorMessage } from '@/shared/api/serverErrorMessage';

/**
 * Renders a TanStack Query `error` (an `EliteaApiError`, per
 * `shared/api/generated/mutator.ts`) into a display string for a person.
 *
 * `EliteaApiError.message` is the `eliteaFetch: <status> from <url>`
 * diagnostic (`mutator.ts`'s `describeFailure`), which says nothing a person can
 * use. The shared `readableErrorMessage` reads the sentence of the server
 * instead, or a sentence for the kind of failure. It replaces the RTK-Query
 * dispatch table of the baseline `buildErrorMessage`: the Go backend answers
 * with a flat `{"error": "message"}` body, so no table is needed.
 */
export function appDetailErrorMessage(error: unknown): string {
  return readableErrorMessage(error);
}
