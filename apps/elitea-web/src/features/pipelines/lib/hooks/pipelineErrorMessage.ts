import { readableErrorMessage } from '@/shared/api/serverErrorMessage';

/**
 * The sentence for a person when a pipeline call fails: the sentence of the
 * server, or one for the kind of failure (`readableErrorMessage`). The
 * `message` of an `EliteaApiError` is a request line, not a sentence.
 */
export function pipelineErrorMessage(error: unknown): string {
  return readableErrorMessage(error);
}
