/**
 * The search worker (issue 3988): holds the index and answers queries off the
 * main thread, so typing never waits on a 200-page wiki.
 */
import { createSearchIndex } from './searchIndex';
import { answerSearchMessage, type SearchRequest } from './searchProtocol';

interface WorkerScope {
  onmessage: ((event: MessageEvent<SearchRequest>) => void) | null;
  postMessage: (message: unknown) => void;
}

const scope = globalThis as unknown as WorkerScope;
const index = createSearchIndex();

scope.onmessage = (event) => {
  const answer = answerSearchMessage(index, event.data);
  if (answer !== null) scope.postMessage(answer);
};
