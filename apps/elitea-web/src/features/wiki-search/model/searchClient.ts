/**
 * The page's handle on the search index (issue 3988).
 *
 * A WEB WORKER where one starts, so building the index and answering a query
 * never block typing. Where none can start (no `Worker`, or one that fails to
 * load) the same `answerSearchMessage` runs in-thread: slower on a big wiki,
 * never broken.
 */
import { createSearchIndex } from '../lib/searchIndex';
import { answerSearchMessage, type SearchRequest, type SearchResponse } from '../lib/searchProtocol';
import type { SearchSection } from '../lib/pageSections';
import type { ContentHit } from '../lib/searchIndex';

export interface SearchClient {
  reset: () => void;
  add: (sections: readonly SearchSection[]) => void;
  /** The hits for `text`; a query overtaken by a newer one resolves with null. */
  query: (text: string, limit: number) => Promise<readonly ContentHit[] | null>;
  dispose: () => void;
}

type Send = (message: SearchRequest) => void;

function startWorker(onAnswer: (answer: SearchResponse) => void, onFail: () => void): Worker | null {
  if (typeof Worker === 'undefined') return null;
  try {
    const worker = new Worker(new URL('../lib/search.worker.ts', import.meta.url), { type: 'module' });
    worker.onmessage = (event: MessageEvent<SearchResponse>) => {
      onAnswer(event.data);
    };
    worker.onerror = () => {
      onFail();
    };
    return worker;
  } catch {
    return null;
  }
}

export function createSearchClient(): SearchClient {
  let latest = 0;
  const waiting = new Map<number, (hits: readonly ContentHit[] | null) => void>();
  const sent: SearchRequest[] = [];
  let lastQuery: SearchRequest | null = null;
  const local = createSearchIndex();

  const settle = (answer: SearchResponse) => {
    const resolve = waiting.get(answer.id);
    waiting.delete(answer.id);
    resolve?.(answer.id === latest ? answer.hits : null);
  };
  const inThread: Send = (message) => {
    const answer = answerSearchMessage(local, message);
    if (answer !== null) queueMicrotask(() => {
      settle(answer);
    });
  };

  let send: Send = inThread;
  // A worker that fails to load falls back in-thread, replaying what it was sent.
  const worker = startWorker(settle, () => {
    worker?.terminate();
    send = inThread;
    for (const message of sent) inThread(message);
    sent.length = 0;
    // The query in flight is answered too: the worker never will.
    if (lastQuery !== null) inThread(lastQuery);
  });
  if (worker !== null) {
    send = (message) => {
      if (message.kind === 'query') lastQuery = message;
      else if (message.kind === 'reset') sent.length = 0;
      else sent.push(message);
      worker.postMessage(message);
    };
  }

  return {
    reset: () => {
      send({ kind: 'reset' });
    },
    add: (sections) => {
      send({ kind: 'add', sections });
    },
    query: (text, limit) => {
      latest += 1;
      const id = latest;
      // Every earlier query is overtaken: its caller gets null, not stale hits.
      for (const [pending, resolve] of waiting) if (pending !== id) resolve(null);
      waiting.clear();
      return new Promise((resolve) => {
        waiting.set(id, resolve);
        send({ kind: 'query', id, text, limit });
      });
    },
    dispose: () => {
      worker?.terminate();
      waiting.clear();
    },
  };
}
