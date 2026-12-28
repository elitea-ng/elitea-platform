import { fireEvent, screen, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';

import { BuilderResultChips } from './BuilderResultChips';

const apply = (output: unknown, status = 'complete') => ({ id: 'c1', name: 'builder_apply', status, toolOutputs: JSON.stringify(output) });

describe('BuilderResultChips', () => {
  it('shows a chip that opens the agent the builder created', () => {
    renderWithQueryAndTheme(<BuilderResultChips toolActions={[apply({ entity_type: 'agent', entity_id: '00000102-0000-4000-8001-000000000000', name: 'Reviewer', op: 'create' })]} />);
    const chip = screen.getByTestId('builder-result-chip-agent-00000102-0000-4000-8001-000000000000');
    expect(chip).toHaveTextContent('Agent created');
    expect(screen.getByTestId('builder-result-link')).toHaveTextContent('Reviewer');
    expect(screen.getByTestId('builder-result-link').getAttribute('href')).toMatch(/\/agents\/all\/00000102-0000-4000-8001-000000000000$/);
  });

  // #3936, #4106: the persisted and streamed output is the worker's `{"output": "<JSON text>"}`.
  it('shows the chip for the result as the worker hands it on', () => {
    renderWithQueryAndTheme(
      <BuilderResultChips toolActions={[apply({ output: JSON.stringify({ id: '00000100-0000-4000-8001-000000000000', entity_type: 'agent', entity_id: '00000100-0000-4000-8001-000000000000', name: 'Parrot', op: 'create' }) })]} />,
    );
    expect(screen.getByTestId('builder-result-chip-agent-00000100-0000-4000-8001-000000000000')).toHaveTextContent('Parrot');
  });

  // #3936, #4106: the server's own answer gives the new id as a string; the link fields it adds beside it are what the chip reads.
  it.each([
    { type: 'agent', path: 'agents', label: 'Agent created' },
    { type: 'pipeline', path: 'pipelines', label: 'Pipeline created' },
  ])('shows the chip for a created $type whose answer has a string id', ({ type, path, label }) => {
    const body = { id: '00000101-0000-4000-8001-000000000000', name: 'Parrot', entity_type: type, entity_id: '00000101-0000-4000-8001-000000000000', op: 'create', link: `/app/${path}/all/00000101-0000-4000-8001-000000000000` };
    renderWithQueryAndTheme(<BuilderResultChips toolActions={[apply({ output: JSON.stringify(body) })]} />);
    expect(screen.getByTestId(`builder-result-chip-${type}-00000101-0000-4000-8001-000000000000`)).toHaveTextContent(label);
    expect(screen.getByTestId('builder-result-link').getAttribute('href')).toMatch(new RegExp(`/${path}/all/00000101-0000-4000-8001-000000000000$`));
  });

  it('shows a chip for a pipeline update and for a skill', () => {
    renderWithQueryAndTheme(
      <BuilderResultChips
        toolActions={[
          apply({ entity_type: 'pipeline', entity_id: '00000007-0000-4000-8001-000000000000', name: 'Nightly', op: 'update' }),
          { id: 'c2', name: 'create_or_update_skill', status: 'complete', toolOutputs: 'Created Skill: [Changelog](/app/skills/all/00000041-0000-4000-8001-000000000000). Saved.' },
        ]}
      />,
    );
    expect(screen.getByTestId('builder-result-chip-pipeline-00000007-0000-4000-8001-000000000000')).toHaveTextContent('Pipeline updated');
    expect(screen.getByTestId('builder-result-chip-skill-00000041-0000-4000-8001-000000000000')).toHaveTextContent('Skill created');
  });

  it('shows nothing for a call still running or one that wrote nothing', () => {
    renderWithQueryAndTheme(
      <BuilderResultChips toolActions={[apply({ entity_type: 'agent', entity_id: '00000001-0000-4000-8001-000000000000', name: 'X', op: 'create' }, 'running'), apply({ error: 'refused' })]} />,
    );
    expect(screen.queryByTestId(/builder-result-chip/)).toBeNull();
  });

  it('shows one chip per entity, the last call winning', () => {
    renderWithQueryAndTheme(
      <BuilderResultChips
        toolActions={[
          { ...apply({ entity_type: 'agent', entity_id: '00000102-0000-4000-8001-000000000000', name: 'Reviewer', op: 'create' }), id: 'a' },
          { ...apply({ entity_type: 'agent', entity_id: '00000102-0000-4000-8001-000000000000', name: 'Reviewer', op: 'update' }), id: 'b' },
        ]}
      />,
    );
    expect(screen.getAllByTestId('builder-result-chip-agent-00000102-0000-4000-8001-000000000000')).toHaveLength(1);
    expect(screen.getByTestId('builder-result-chip-agent-00000102-0000-4000-8001-000000000000')).toHaveTextContent('Agent updated');
  });

  // #4106, #3936: a plain click opens the editor beside the chat, not the page.
  it('opens an agent in the editor beside the chat on a click, and keeps the link for a new-tab click', async () => {
    const onOpenEntity = vi.fn().mockResolvedValue(true);
    renderWithQueryAndTheme(
      <BuilderResultChips onOpenEntity={onOpenEntity} toolActions={[apply({ entity_type: 'agent', entity_id: '00000102-0000-4000-8001-000000000000', name: 'Reviewer', op: 'create' })]} />,
    );
    const link = screen.getByTestId('builder-result-link');
    expect(fireEvent.click(link, { ctrlKey: true })).toBe(true);
    expect(onOpenEntity).not.toHaveBeenCalled();
    expect(fireEvent.click(link)).toBe(false);
    await waitFor(() => expect(onOpenEntity).toHaveBeenCalledWith({ type: 'agent', id: '00000102-0000-4000-8001-000000000000', name: 'Reviewer', op: 'created' }));
  });

  it('leaves a skill chip a plain link, as it has no editor beside the chat', () => {
    const onOpenEntity = vi.fn();
    renderWithQueryAndTheme(
      <BuilderResultChips onOpenEntity={onOpenEntity} toolActions={[{ id: 'c2', name: 'create_or_update_skill', status: 'complete', toolOutputs: 'Created Skill: [Changelog](/app/skills/all/00000041-0000-4000-8001-000000000000). Saved.' }]} />,
    );
    expect(fireEvent.click(screen.getByTestId('builder-result-link'))).toBe(true);
    expect(onOpenEntity).not.toHaveBeenCalled();
  });
});
