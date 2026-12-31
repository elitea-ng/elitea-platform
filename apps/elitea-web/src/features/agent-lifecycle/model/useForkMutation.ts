import { useMutation, type UseMutationResult } from '@tanstack/react-query';

import { forkEntityWithNested, type EntityExportDocument, type ForkOutcome } from '../api/lifecycleApi';

export interface ForkVariables {
  readonly targetProjectId: string;
  /** The document the dialog showed and the user chose from. */
  readonly document: EntityExportDocument;
}

/**
 * The write of a fork: the document goes to the TARGET project.
 *
 * The document is READ from the source project before (`useForkDocument`); the
 * server's fork route reads only its body, so a fork built from anything else
 * loses the parent pointers and every version variable. The same call serves an
 * agent (with what it nests), one skill and one toolkit: the last two are a
 * body with no agent in it.
 */
export function useForkMutation(sourceProjectId: string | undefined): UseMutationResult<ForkOutcome, Error, ForkVariables> {
  return useMutation<ForkOutcome, Error, ForkVariables>({
    mutationFn: ({ targetProjectId, document }) => forkEntityWithNested(sourceProjectId ?? '', targetProjectId, document),
  });
}
