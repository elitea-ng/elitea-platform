import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { buildFlowEditorContextValue } from '../../__tests__/testUtils';
import { FlowEditorContext } from '../../lib/flow-editor/flowEditorContext';
import type { YamlPipelineDocument } from '../../lib/flow-editor/helpers/pipelineFlow.types';
import { LlmOutputRuleNotice } from './LlmOutputRuleNotice';

function renderWith(node: Record<string, unknown>) {
  const document = { nodes: [{ id: 'LLM_1', type: 'llm', ...node }] } as unknown as YamlPipelineDocument;
  renderWithTheme(
    <FlowEditorContext.Provider value={buildFlowEditorContextValue({ yamlJsonObject: document })}>
      <LlmOutputRuleNotice id="LLM_1" />
    </FlowEditorContext.Provider>,
  );
}

describe('LlmOutputRuleNotice (#3792)', () => {
  it('explains the rule once a second data output is picked', () => {
    renderWith({ output: ['a', 'b', 'messages'] });
    expect(screen.getByTestId('llm-output-rule-notice').textContent).toContain('Structured output');
  });

  it('stays quiet for one output, or when Structured output is on', () => {
    renderWith({ output: ['a', 'messages'] });
    expect(screen.queryByTestId('llm-output-rule-notice')).toBeNull();
  });

  it('stays quiet when Structured output is on', () => {
    renderWith({ output: ['a', 'b'], structured_output: true });
    expect(screen.queryByTestId('llm-output-rule-notice')).toBeNull();
  });
});
