/**
 * A run's answer as it is written, for a consumer that keeps it as text
 * (issue #3975): the token stream and the poll's fragments merged into one
 * growing string (`createAnswerMerge` says why the longer copy wins).
 *
 * The consumer feeds the poll's fragments (`addPolled`), clears the text for
 * a new question (`reset`) and replaces it with the terminal document when
 * the run lands — the streamed text is never what is kept.
 */
import { useCallback, useRef, useState } from 'react';

import { createAnswerMerge } from './answerMerge';
import { useProviderTokenStream } from './useProviderTokenStream';
import type { ProjectId } from '@elitea/client-core/ids';

interface StreamedAnswer {
  /** The answer so far; '' before the first fragment. */
  readonly text: string;
  /** Start over for a new question. */
  readonly reset: () => void;
  /** The fragments one poll drained, in order. */
  readonly addPolled: (fragments: readonly string[]) => void;
  /** Stop taking the stream (the run was stopped). */
  readonly closeStream: () => void;
}

export function useStreamedAnswer(
  projectId: ProjectId | null | undefined,
  active: boolean,
  invocationId: string | null,
): StreamedAnswer {
  const [text, setText] = useState('');
  const merge = useRef(createAnswerMerge());
  const activeRef = useRef(active);
  activeRef.current = active;

  const append = useCallback((added: string) => {
    if (added !== '') setText((current) => current + added);
  }, []);

  useProviderTokenStream(projectId, active, invocationId, {
    onToken: (seq, fragment) => {
      // A frame that lands after the run settled adds nothing.
      if (activeRef.current) append(merge.current.fromStream(seq, fragment));
    },
  });

  const reset = useCallback(() => {
    merge.current = createAnswerMerge();
    setText('');
  }, []);

  const addPolled = useCallback(
    (fragments: readonly string[]) => {
      append(fragments.map((fragment) => merge.current.fromPoll(fragment)).join(''));
    },
    [append],
  );

  const closeStream = useCallback(() => {
    merge.current.closeStream();
  }, []);

  return { text, reset, addPolled, closeStream };
}
