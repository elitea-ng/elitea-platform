import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';

import { BuilderResultChips } from './BuilderResultChips';

const apply = (output: unknown, status = 'complete') => ({ id: 'c1', name: 'builder_apply', status, toolOutputs: JSON.stringify(output) });

describe('BuilderResultChips', () => {
  it('shows a chip that opens the agent the builder created', () => {
    renderWithQueryAndTheme(<BuilderResultChips toolActions={[apply({ entity_type: 'agent', entity_id: 102, name: 'Reviewer', op: 'create' })]} />);
    const chip = screen.getByTestId('builder-result-chip-agent-102');
    expect(chip).toHaveTextContent('Agent created');
    expect(screen.getByTestId('builder-result-link')).toHaveTextContent('Reviewer');
    expect(screen.getByTestId('builder-result-link').getAttribute('href')).toMatch(/\/agents\/all\/102$/);
  });

  // #3936, #4106: the persisted and streamed output is the worker's `{"output": "<JSON text>"}`.
  it('shows the chip for the result as the worker hands it on', () => {
    renderWithQueryAndTheme(
      <BuilderResultChips toolActions={[apply({ output: JSON.stringify({ id: 100, entity_type: 'agent', entity_id: 100, name: 'Parrot', op: 'create' }) })]} />,
    );
    expect(screen.getByTestId('builder-result-chip-agent-100')).toHaveTextContent('Parrot');
  });

  it('shows a chip for a pipeline update and for a skill', () => {
    renderWithQueryAndTheme(
      <BuilderResultChips
        toolActions={[
          apply({ entity_type: 'pipeline', entity_id: 7, name: 'Nightly', op: 'update' }),
          { id: 'c2', name: 'create_or_update_skill', status: 'complete', toolOutputs: 'Created Skill: [Changelog](/app/skills/all/41). Saved.' },
        ]}
      />,
    );
    expect(screen.getByTestId('builder-result-chip-pipeline-7')).toHaveTextContent('Pipeline updated');
    expect(screen.getByTestId('builder-result-chip-skill-41')).toHaveTextContent('Skill created');
  });

  it('shows nothing for a call still running or one that wrote nothing', () => {
    renderWithQueryAndTheme(
      <BuilderResultChips toolActions={[apply({ entity_type: 'agent', entity_id: 1, name: 'X', op: 'create' }, 'running'), apply({ error: 'refused' })]} />,
    );
    expect(screen.queryByTestId(/builder-result-chip/)).toBeNull();
  });

  it('shows one chip per entity, the last call winning', () => {
    renderWithQueryAndTheme(
      <BuilderResultChips
        toolActions={[
          { ...apply({ entity_type: 'agent', entity_id: 102, name: 'Reviewer', op: 'create' }), id: 'a' },
          { ...apply({ entity_type: 'agent', entity_id: 102, name: 'Reviewer', op: 'update' }), id: 'b' },
        ]}
      />,
    );
    expect(screen.getAllByTestId('builder-result-chip-agent-102')).toHaveLength(1);
    expect(screen.getByTestId('builder-result-chip-agent-102')).toHaveTextContent('Agent updated');
  });
});
