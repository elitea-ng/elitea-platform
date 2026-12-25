import { ThemeProvider } from '@mui/material/styles';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { AnswerSources } from './AnswerSources';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function show(answer: string, toolActions: readonly { toolOutputs?: unknown }[] = []) {
  return render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <AnswerSources answer={answer} toolActions={toolActions} />
    </ThemeProvider>,
  );
}

const WIKI_OUTPUT = JSON.stringify({ output: 'x', toolkit_id: '00000041-0000-4000-8001-000000000000', toolkit_type: 'wikis_query', truncated: false });

describe('AnswerSources', () => {
  it('shows a deep-linked wiki chip and a label-only code chip for a wikis_query answer', () => {
    show('The router lives in <code_source: src/router.go:L45-L120> (<wiki_page: architecture/router#flow>).', [
      { toolOutputs: WIKI_OUTPUT },
    ]);
    expect(screen.getByTestId('answer-sources')).toBeVisible();
    const wiki = screen.getByLabelText('Wiki page: router › flow').closest('a');
    expect(wiki?.getAttribute('href')).toBe('/deepwiki/00000041-0000-4000-8001-000000000000?page=architecture%2Frouter#flow');
    const code = screen.getByLabelText('Code: src/router.go · L45–120');
    expect(code.closest('a')).toBeNull();
  });

  it('reads a tool output that arrives as an object', () => {
    show('<wiki_page: overview>', [{ toolOutputs: { toolkit_id: '00000009-0000-4000-8001-000000000000', toolkit_type: 'wikis_query' } }]);
    expect(screen.getByLabelText('Wiki page: overview').closest('a')?.getAttribute('href')).toBe('/deepwiki/00000009-0000-4000-8001-000000000000?page=overview');
  });

  it('reads a tool output inside an untrusted-content envelope', () => {
    show('<wiki_page: overview#setup>', [
      { toolOutputs: `<untrusted source="tool:ask" provenance="tool">\n${WIKI_OUTPUT}\n</untrusted>` },
    ]);
    expect(screen.getByLabelText('Wiki page: overview › setup').closest('a')?.getAttribute('href')).toBe(
      '/deepwiki/00000041-0000-4000-8001-000000000000?page=overview#setup',
    );
  });

  it('ignores a toolkit id from a tool that is not wikis_query: the wiki chip is a label', () => {
    show('<wiki_page: overview>', [{ toolOutputs: JSON.stringify({ toolkit_id: '00000005-0000-4000-8001-000000000000', toolkit_type: 'inventory_search' }) }, { toolOutputs: 'not json' }]);
    expect(screen.getByLabelText('Wiki page: overview').closest('a')).toBeNull();
  });

  it('makes wiki chips labels when the answer queried more than one wiki', () => {
    show('<wiki_page: overview>', [
      { toolOutputs: WIKI_OUTPUT },
      { toolOutputs: JSON.stringify({ toolkit_id: '00000042-0000-4000-8001-000000000000', toolkit_type: 'wikis_query' }) },
      { toolOutputs: WIKI_OUTPUT },
    ]);
    expect(screen.getByLabelText('Wiki page: overview').closest('a')).toBeNull();
  });

  it('renders nothing for an answer with no markers', () => {
    show('Just prose.');
    expect(screen.queryByTestId('answer-sources')).toBeNull();
  });
});
