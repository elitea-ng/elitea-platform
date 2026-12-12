import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { buildFlowEditorContextValue } from '../../../__tests__/testUtils';
import { FlowEditorContext, type FlowEditorContextValue } from '../../../lib/flow-editor/flowEditorContext';
import type { YamlPipelineDocument } from '../../../lib/flow-editor/helpers/pipelineFlow.types';
import type { FlowEdge } from '../../../lib/flow-editor/reactFlowTypes';
import { DecisionDefaultOutputSelect, rebuildDecisionDefaultOutputEdges } from './DecisionDefaultOutputSelect';

/** The issue 3540 pipeline: `Pick` decides between Billing and Support, defaulting to Support. */
const DOCUMENT: YamlPipelineDocument = {
  entry_point: 'Pick',
  nodes: [
    { id: 'Pick', type: 'decision', nodes: ['Billing', 'Support'], default_output: 'Support' },
    { id: 'Billing', type: 'llm' },
    { id: 'Support', type: 'llm' },
    { id: 'Other', type: 'decision' },
    { id: 'Gate', type: 'condition' },
  ],
};

function renderSelect(overrides: Partial<FlowEditorContextValue> = {}, disabled = false) {
  const value = buildFlowEditorContextValue({ yamlJsonObject: DOCUMENT, ...overrides });
  renderWithTheme(
    <FlowEditorContext.Provider value={value}>
      <DecisionDefaultOutputSelect
        id="Pick"
        disabled={disabled}
      />
    </FlowEditorContext.Provider>,
  );
  return within(screen.getByTestId('decision-default-output-select'));
}

function writtenDefault(setYamlJsonObject: ReturnType<typeof vi.fn>): string | undefined {
  const [nextDoc] = setYamlJsonObject.mock.calls[0] as [YamlPipelineDocument];
  return nextDoc.nodes?.find((node) => node.id === 'Pick')?.default_output;
}

describe('DecisionDefaultOutputSelect (issue 3540)', () => {
  it('shows the saved default_output', () => {
    const select = renderSelect();
    expect(screen.getByText('Default output')).toBeInTheDocument();
    expect(select.getByText('Support')).toBeInTheDocument();
  });

  it('offers every node except itself and Decision/Condition nodes, plus END', async () => {
    const user = userEvent.setup();
    const select = renderSelect();
    await user.click(select.getByRole('combobox'));
    const names = screen.getAllByRole('option').map((option) => option.textContent);
    expect(names).toEqual(['Billing', 'Support', 'END']);
  });

  it('writes the picked node and moves the default-output edge', async () => {
    const user = userEvent.setup();
    const setYamlJsonObject = vi.fn();
    const setFlowEdges = vi.fn();
    const select = renderSelect({ setYamlJsonObject, setFlowEdges });
    await user.click(select.getByRole('combobox'));
    await user.click(screen.getByRole('option', { name: 'Billing' }));

    expect(writtenDefault(setYamlJsonObject)).toBe('Billing');
    const updater = setFlowEdges.mock.calls[0]?.[0] as (prev: FlowEdge[]) => FlowEdge[];
    const next = updater([
      { id: 'old', source: 'Pick', sourceHandle: 'default_output', target: 'Support' },
      { id: 'branch', source: 'Pick', sourceHandle: 'nodes', target: 'Billing' },
    ]);
    expect(next.filter((edge) => edge.sourceHandle === 'default_output').map((edge) => edge.target)).toEqual(['Billing']);
    expect(next.some((edge) => edge.id === 'branch')).toBe(true);
  });

  // Review: an empty `default_output` is not a legal target, so clearing resets to END (the runtime default).
  it('clearing resets default_output to END and points the edge there', async () => {
    const user = userEvent.setup();
    const setYamlJsonObject = vi.fn();
    const setFlowEdges = vi.fn();
    const select = renderSelect({ setYamlJsonObject, setFlowEdges });
    await user.click(select.getByRole('combobox'));
    await user.click(screen.getByRole('option', { name: 'Support' }));
    expect(writtenDefault(setYamlJsonObject)).toBe('END');
    const updater = setFlowEdges.mock.calls[0]?.[0] as (prev: FlowEdge[]) => FlowEdge[];
    expect(updater([{ id: 'old', source: 'Pick', sourceHandle: 'default_output', target: 'Support' }]).map((edge) => edge.target)).toEqual(['END']);
  });

  it('still lists a stored target outside the offered set, so the field is not blank', async () => {
    const user = userEvent.setup();
    const document: YamlPipelineDocument = {
      nodes: [{ id: 'Pick', type: 'decision', default_output: 'Other' }, { id: 'Other', type: 'decision' }, { id: 'Billing', type: 'llm' }],
    };
    const select = renderSelect({ yamlJsonObject: document });
    expect(select.getByText('Other')).toBeInTheDocument();
    await user.click(select.getByRole('combobox'));
    expect(screen.getAllByRole('option').map((option) => option.textContent)).toEqual(['Other', 'Billing', 'END']);
  });

  it('is disabled while the pipeline runs or the editor is read-only', () => {
    const select = renderSelect({}, true);
    expect(select.getByRole('combobox')).toHaveAttribute('aria-disabled', 'true');
  });
});

describe('rebuildDecisionDefaultOutputEdges', () => {
  const edges: FlowEdge[] = [
    { id: 'a', source: 'Pick', sourceHandle: 'default_output', target: 'Support' },
    { id: 'b', source: 'Other', sourceHandle: 'default_output', target: 'Support' },
  ];

  it('replaces only this node\'s default edge', () => {
    const next = rebuildDecisionDefaultOutputEdges(edges, 'Pick', 'END', DOCUMENT);
    expect(next.map((edge) => [edge.source, edge.target])).toEqual([['Other', 'Support'], ['Pick', 'END']]);
  });

  it('labels the new edge as an interrupt when its target pauses before it', () => {
    const next = rebuildDecisionDefaultOutputEdges([], 'Pick', 'Billing', { ...DOCUMENT, interrupt_before: ['Billing'] });
    expect(next).toEqual([
      expect.objectContaining({ source: 'Pick', target: 'Billing', sourceHandle: 'default_output', data: { label: 'interrupt' } }),
    ]);
  });
});
