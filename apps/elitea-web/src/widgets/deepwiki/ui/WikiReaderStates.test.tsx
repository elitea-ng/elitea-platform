/** The reader pane's hero and restricted states (issue 3989). */
import { ThemeProvider } from '@mui/material/styles';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import type { GenerationRun } from '../model/useGenerationRun';
import { WikiHero, WikiRestricted } from './WikiReaderStates';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function fakeRun(over: Partial<GenerationRun>): GenerationRun {
  return {
    available: true,
    hasWiki: false,
    slots: undefined,
    planner: 'cluster',
    excludeTests: true,
    stopping: false,
    canStart: true,
    running: false,
    shown: false,
    status: 'idle',
    message: '',
    steps: [],
    startedAt: null,
    counts: null,
    written: [],
    startError: null,
    request: vi.fn(),
    ...over,
  } as unknown as GenerationRun;
}

const wrap = (node: React.ReactNode) =>
  render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      {node}
    </ThemeProvider>,
  );

describe('WikiHero', () => {
  it('offers one Generate and names the source, keeping the wrong-repository message distinct', async () => {
    const user = userEvent.setup();
    const run = fakeRun({});
    wrap(<WikiHero run={run} otherWikisExist source={{ source: 'acme/svc', branch: 'main' }} />);
    expect(screen.getByTestId('wiki-hero')).toHaveAttribute('data-state', 'empty');
    expect(screen.getByText(/Other wikis exist in this project/)).toBeInTheDocument();
    expect(screen.getByTestId('wiki-hero-source')).toHaveTextContent('From acme/svc on main');
    await user.click(screen.getByTestId('wiki-generate'));
    expect(run.request).toHaveBeenCalled();
  });

  it('disables Generate when no slot is free, and hides it without a toolkit', () => {
    const view = wrap(<WikiHero run={fakeRun({ canStart: false })} otherWikisExist={false} source={{ source: 'docs', branch: '' }} />);
    expect(screen.getByTestId('wiki-generate')).toBeDisabled();
    expect(screen.getByTestId('wiki-hero-source')).toHaveTextContent('From docs');
    view.unmount();
    wrap(<WikiHero run={fakeRun({ available: false })} otherWikisExist={false} source={null} />);
    expect(screen.queryByTestId('wiki-generate')).toBeNull();
  });

  it('keeps Generate, with the error beside it, when a start failed before any run', async () => {
    const user = userEvent.setup();
    const run = fakeRun({ shown: true, status: 'idle', startError: 'No source is configured.' });
    wrap(<WikiHero run={run} otherWikisExist={false} source={null} />);
    expect(screen.getByTestId('wiki-hero')).toHaveAttribute('data-state', 'empty');
    expect(screen.queryByText('Generating the first version of this wiki')).toBeNull();
    expect(screen.getByTestId('wiki-generate-error')).toHaveTextContent('No source is configured.');
    await user.click(screen.getByTestId('wiki-generate'));
    expect(run.request).toHaveBeenCalled();
  });

  it('gives Generate back after a first run settles (stopped or failed), with its card beside it', () => {
    wrap(<WikiHero run={fakeRun({ shown: true, running: false, status: 'stopped' })} otherWikisExist={false} source={null} />);
    expect(screen.getByTestId('wiki-hero')).toHaveAttribute('data-state', 'empty');
    expect(screen.getByTestId('wiki-generate')).toBeEnabled();
    expect(screen.getByTestId('wiki-generation-headline')).toHaveTextContent('Generation stopped');
  });

  it('shows the first run progress instead of an empty page', () => {
    wrap(
      <WikiHero
        run={fakeRun({ shown: true, running: true, status: 'running', message: 'Cloning', startedAt: Date.now() })}
        otherWikisExist={false}
        source={null}
      />,
    );
    expect(screen.getByTestId('wiki-hero')).toHaveAttribute('data-state', 'generating');
    expect(screen.getByTestId('wiki-generation-headline')).toHaveTextContent(/Generating · Cloning/);
  });
});

describe('WikiRestricted', () => {
  it('says the source is not readable', () => {
    wrap(<WikiRestricted />);
    expect(screen.getByTestId('wiki-restricted')).toHaveTextContent("You can't read this wiki's source");
  });
});
