/**
 * The code peek's read (issue 3994 L1): invoke `read_source`, poll it to its
 * end, and read the `source_file` object. MSW at the network boundary, as the
 * chat API's tests do.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { PEEK_CONTEXT_LINES, readSource, sourceFileOf, type SourceFile } from './readSourceApi';

const BASE = 'http://elitea.test/api/v2';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

const FILE: SourceFile = {
  path: 'src/storage.py',
  commit: '0123456789abcdef0123456789abcdef01234567',
  start_line: 3,
  end_line: 5,
  first_line: 1,
  last_line: 12,
  total_lines: 12,
  truncated: false,
  lines: Array.from({ length: 12 }, (_, index) => `line ${String(index + 1)}`),
};

function completed(file: SourceFile): string {
  return JSON.stringify([
    { object_type: 'message', result_target: 'response', result_encoding: 'plain', data: 'text for a model' },
    { object_type: 'source_file', result_target: 'response', result_encoding: 'plain', data: JSON.stringify(file) },
  ]);
}

const REQUEST = {
  projectId: '00000007-0000-4000-8001-000000000000',
  settings: { code_toolkit: '00000042-0000-4000-8001-000000000000' },
  path: 'src/storage.py',
  startLine: 3,
  endLine: 5,
  commitHash: FILE.commit,
};

describe('sourceFileOf', () => {
  it('reads the source_file object and nothing else', () => {
    expect(sourceFileOf(completed(FILE))).toEqual(FILE);
    expect(sourceFileOf('not json')).toBeNull();
    expect(sourceFileOf(JSON.stringify([{ object_type: 'message', data: 'x' }]))).toBeNull();
    expect(sourceFileOf(JSON.stringify([{ object_type: 'source_file', data: '{"path": 1}' }]))).toBeNull();
  });
});

describe('readSource', () => {
  it('asks read_source on the Wikis toolkit for the range, its context and the commit, then polls it', async () => {
    let body: unknown = null;
    let polls = 0;
    server.use(
      http.post(`${BASE}/deepwiki/tools/:projectId/:toolkit/:tool/invoke`, async ({ request, params }) => {
        expect(`${String(params['toolkit'])}/${String(params['tool'])}`).toBe('wikis/read_source');
        body = await request.json();
        return HttpResponse.json({ invocation_id: 'peek-1' });
      }),
      http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () => {
        polls += 1;
        return HttpResponse.json(
          polls === 1 ? { status: 'InProgress' } : { status: 'Completed', result: completed(FILE) },
        );
      }),
    );
    await expect(readSource(REQUEST)).resolves.toEqual(FILE);
    expect(body).toMatchObject({
      configuration: { parameters: { code_toolkit: '00000042-0000-4000-8001-000000000000' } },
      parameters: {
        path: 'src/storage.py',
        start_line: 3,
        end_line: 5,
        context_lines: PEEK_CONTEXT_LINES,
        commit_hash: FILE.commit,
      },
    });
    expect(polls).toBe(2);
  });

  it("fails with the provider's own message", async () => {
    server.use(
      http.post(`${BASE}/deepwiki/tools/:projectId/:toolkit/:tool/invoke`, () =>
        HttpResponse.json({ invocation_id: 'peek-2' }),
      ),
      http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () =>
        HttpResponse.json({ status: 'Error', result: "'src/none.py' cannot be read: NotFound" }),
      ),
    );
    await expect(readSource(REQUEST)).rejects.toThrow("'src/none.py' cannot be read");
  });

  it('stops polling, and stops the read, once nobody waits for it', async () => {
    let polls = 0;
    const cancelled: string[] = [];
    server.use(
      http.post(`${BASE}/deepwiki/tools/:projectId/:toolkit/:tool/invoke`, () => HttpResponse.json({ invocation_id: 'peek-3' })),
      http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () => {
        polls += 1;
        return HttpResponse.json({ status: 'InProgress' });
      }),
      http.delete(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, ({ params }) => {
        cancelled.push(`${String(params['tool'])}/${String(params['invocation'])}`);
        return HttpResponse.json({});
      }),
    );
    const controller = new AbortController();
    const reading = readSource(REQUEST, controller.signal);
    await vi.waitFor(() => {
      expect(polls).toBeGreaterThan(0);
    });
    controller.abort();
    await expect(reading).rejects.toThrow(/aborted/);
    const seen = polls;
    await new Promise((resolve) => setTimeout(resolve, 900));
    expect(polls).toBe(seen);
    await vi.waitFor(() => {
      expect(cancelled).toEqual(['read_source/peek-3']);
    });
  });

  it('refuses a toolkit that names no repository', async () => {
    await expect(readSource({ ...REQUEST, settings: {} })).rejects.toThrow(/names no repository/);
  });
});
