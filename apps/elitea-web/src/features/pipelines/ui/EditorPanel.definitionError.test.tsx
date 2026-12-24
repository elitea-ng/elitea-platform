import { ThemeProvider } from '@mui/material/styles';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { forceResizeObserverAbsentForTest } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';

import { PipelineDefinitionErrorContext } from '../lib/flow-editor/definitionErrorContext';
import { usePipelineYamlStore } from '../model/pipelineYamlStore';
import { EditorPanel } from './EditorPanel';

forceResizeObserverAbsentForTest();

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const printerYaml = { entry_point: 'Printer_1', nodes: [{ id: 'Printer_1', type: 'printer', transition: 'END' }] };

beforeEach(() => {
  usePipelineYamlStore.setState({
    yamlCode: 'entry_point: Printer_1\n',
    yamlJsonObject: printerYaml,
    initYamlCode: 'entry_point: Printer_1\n',
    initYamlJsonObject: printerYaml,
  });
});

function renderPanel(message: string | null) {
  const rootRoute = createRootRoute({
    component: () => (
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <PipelineDefinitionErrorContext.Provider value={message === null ? null : { message, node: undefined, reason: undefined }}>
          <EditorPanel setYamlDirty={vi.fn()} stopRun={vi.fn()} onTestPipeline={vi.fn()} />
        </PipelineDefinitionErrorContext.Provider>
      </ThemeProvider>
    ),
  });
  const router = createRouter({ routeTree: rootRoute, history: createMemoryHistory({ initialEntries: ['/pipelines/latest/1'] }) });
  return render(<RouterProvider router={router} />);
}

describe('EditorPanel with a definition error (issue 4245)', () => {
  it('shows the alert above the canvas and the Test button says why it cannot start', async () => {
    renderPanel('Node "echo": input "x" is not declared in state.');
    const button = await screen.findByTestId('pipeline-test-button');
    expect(button).toBeDisabled();
    expect(button.parentElement).toHaveAttribute('aria-label', 'This pipeline cannot start: Node "echo": input "x" is not declared in state.');
    expect(screen.getByTestId('pipeline-definition-error')).toBeInTheDocument();
  });

  it('leaves the Test button on and shows no alert when the definition is valid', async () => {
    renderPanel(null);
    expect(await screen.findByTestId('pipeline-test-button')).toBeEnabled();
    expect(screen.queryByTestId('pipeline-definition-error')).not.toBeInTheDocument();
  });
});
