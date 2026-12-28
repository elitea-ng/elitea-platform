/**
 * The code peek panel (issue 3994 L1): the cited range highlighted, the ±20
 * lines behind an expander, "Open on code host" at the wiki's commit, and
 * copy of the cited lines.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import type { SourceFile } from '../api/readSourceApi';
import { CodePeekPanel, citedText } from './CodePeekPanel';

const BASE = 'http://elitea.test/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const COMMIT = '0123456789abcdef0123456789abcdef01234567';
const FILE: SourceFile = {
  path: 'src/storage.py',
  commit: COMMIT,
  start_line: 3,
  end_line: 5,
  first_line: 1,
  last_line: 12,
  total_lines: 12,
  truncated: false,
  lines: Array.from({ length: 12 }, (_, index) => `line ${String(index + 1)}`),
};

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

function serve(file: SourceFile | null) {
  server.use(
    http.post(`${BASE}/deepwiki/tools/:projectId/:toolkit/:tool/invoke`, () =>
      HttpResponse.json({ invocation_id: 'peek-1' }),
    ),
    http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () =>
      HttpResponse.json(
        file === null
          ? { status: 'Error', result: 'Commit is not available from repository' }
          : {
              status: 'Completed',
              result: JSON.stringify([{ object_type: 'source_file', data: JSON.stringify(file) }]),
            },
      ),
    ),
  );
}

function show(onClose = vi.fn()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <CodePeekPanel
          projectId={'00000007-0000-4000-8001-000000000000'}
          settings={{ code_toolkit: '00000042-0000-4000-8001-000000000000' }}
          wiki={{ wiki_id: 'acme--notes--main', repository: 'acme/notes', provider_type: 'github', commit_hash: COMMIT }}
          citation={{ kind: 'file', source: 'code', path: 'src/storage.py', startLine: 3, endLine: 5 }}
          onClose={onClose}
        />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

describe('CodePeekPanel', () => {
  it('shows the cited range highlighted, and its context behind the expander', async () => {
    serve(FILE);
    show();
    expect(screen.getByTestId('wiki-peek-path')).toHaveTextContent('src/storage.py');
    await waitFor(() => {
      expect(screen.getAllByTestId('wiki-peek-line')).toHaveLength(3);
    });
    expect(screen.getAllByTestId('wiki-peek-line').every((line) => line.hasAttribute('data-cited'))).toBe(true);
    fireEvent.click(screen.getByTestId('wiki-peek-expand'));
    const lines = screen.getAllByTestId('wiki-peek-line');
    expect(lines).toHaveLength(12);
    expect(lines.filter((line) => line.hasAttribute('data-cited'))).toHaveLength(3);
    expect(screen.getByTestId('wiki-peek-open')).toHaveAttribute(
      'href',
      expect.stringContaining(`/blob/${COMMIT}/src/storage.py#L3-L5`),
    );
  });

  it('copies the cited lines', async () => {
    serve(FILE);
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.assign(navigator, { clipboard: { writeText } });
    show();
    fireEvent.click(await screen.findByTestId('wiki-peek-copy'));
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledWith('line 3\nline 4\nline 5');
    });
    expect(citedText(FILE)).toBe('line 3\nline 4\nline 5');
  });

  it('says why the file could not be read, and closes', async () => {
    serve(null);
    const onClose = vi.fn();
    show(onClose);
    expect(await screen.findByTestId('wiki-peek-error')).toHaveTextContent('Commit is not available');
    fireEvent.click(screen.getByTestId('wiki-peek-close'));
    expect(onClose).toHaveBeenCalled();
  });
});
