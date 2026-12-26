import { fireEvent, screen } from '@testing-library/react';
import type { ReactElement } from 'react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { useAcknowledgements } from '../model/useAcknowledgements';
import { AGENT_REACH, CODE_REACH, DRAFT_YAML, SAVED_YAML, pipelineDraft } from '../test/pipelineDraftFixtures';
import { PipelineDraftReview } from './PipelineDraftReview';
import type { PipelineDraftResult } from '../model/pipelineDraft';

function Harness({ draft, base = SAVED_YAML }: { readonly draft: PipelineDraftResult; readonly base?: string }): ReactElement {
  const acknowledgements = useAcknowledgements();
  return <PipelineDraftReview draft={draft} baseInstructions={base} acknowledgements={acknowledgements} />;
}

describe('PipelineDraftReview', () => {
  it('says what was sent to the model for a whole pipeline and for a skeleton', () => {
    const { unmount } = renderWithTheme(<Harness draft={pipelineDraft()} />);
    expect(screen.getByTestId('draft-scope')).toHaveTextContent('The whole pipeline was sent to the model (1 nodes).');
    unmount();
    renderWithTheme(<Harness draft={pipelineDraft({ scope: { mode: 'skeleton', sent_nodes: 3, total_nodes: 40, node_ids: ['a', 'b', 'c'], summary: 's' } })} />);
    expect(screen.getByTestId('draft-scope')).toHaveTextContent('3 of 40 nodes were sent in full');
    expect(screen.getByTestId('draft-scope')).toHaveTextContent('Nodes in full: a, b, c');
  });

  it('lists every reach item in full, none ticked, and counts the ticks', () => {
    renderWithTheme(<Harness draft={pipelineDraft({ reach: [CODE_REACH, AGENT_REACH] })} />);
    expect(screen.getByTestId('reach-item-node:start:changed')).toBeInTheDocument();
    expect(screen.getByTestId('reach-item-node:ask:added')).toBeInTheDocument();
    // The code is shown whole, not cut to a line.
    expect(screen.getByTestId('reach-detail-node:start:changed').querySelector('pre')?.textContent).toBe('print(1)\nimport os');
    const boxes = screen.getAllByRole('checkbox');
    expect(boxes).toHaveLength(2);
    for (const box of boxes) expect(box).not.toBeChecked();
    expect(screen.getByTestId('reach-progress')).toHaveTextContent('0 of 2 accepted');
    fireEvent.click(screen.getByLabelText('I have read the Code start and accept it'));
    expect(screen.getByTestId('reach-progress')).toHaveTextContent('1 of 2 accepted');
  });

  it('shows what the model wrote as text, never as markup or a link, and marks it as the model words', () => {
    const hostile = '<img src=x onerror=alert(1)> [click](https://evil.example) <a href="https://evil.example">go</a>';
    renderWithTheme(<Harness draft={pipelineDraft({ reach: [{ ...CODE_REACH, detail: hostile }] })} />);
    const detail = screen.getByTestId('reach-detail-node:start:changed');
    expect(detail.querySelector('pre')?.textContent).toBe(hostile);
    expect(detail.querySelector('img, a')).toBeNull();
    expect(screen.getByTestId('pipeline-draft-review').querySelector('img, a[href]')).toBeNull();
    expect(screen.getAllByText('Written by the model').length).toBeGreaterThan(0);
  });

  it('lists a secret and a toolkit attached through an llm node as items to accept, like the others', () => {
    const secret = { id: 'secret:start:API_KEY', kind: 'secret', change: 'added', node_id: 'start', summary: 'Reads a secret', detail: 'API_KEY' } as const;
    const toolkit = { id: 'toolkit:start:github:changed', kind: 'toolkit', change: 'changed', node_id: 'start', node_type: 'llm', summary: 'Uses a toolkit', detail: 'github: create_issue, list_issues' } as const;
    renderWithTheme(<Harness draft={pipelineDraft({ reach: [secret, toolkit] })} />);
    expect(screen.getAllByRole('checkbox')).toHaveLength(2);
    expect(screen.getByTestId('reach-detail-secret:start:API_KEY')).toHaveTextContent('API_KEY');
    expect(screen.getByTestId('reach-detail-toolkit:start:github:changed')).toHaveTextContent('github: create_issue, list_issues');
    expect(screen.getByText('Secret')).toBeInTheDocument();
  });

  it('shows the state variables whose declaration changed', () => {
    const diff = { ...pipelineDraft().diff, state_changed: ['topic'] };
    renderWithTheme(<Harness draft={pipelineDraft({ diff })} />);
    expect(screen.getByTestId('structural-diff-stateChanged')).toHaveTextContent('topic');
  });

  it('shows the structural diff above the YAML diff', () => {
    renderWithTheme(<Harness draft={pipelineDraft()} />);
    const structural = screen.getByTestId('structural-diff');
    const yaml = screen.getByTestId('draft-yaml');
    expect(structural.compareDocumentPosition(yaml) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByTestId('draft-yaml-diff')).toBeInTheDocument();
    expect(screen.getByTestId('structural-diff-nodesChanged')).toHaveTextContent('start');
  });

  it('says so when nothing is added to the reach and when the structure does not change', () => {
    const empty = pipelineDraft().diff;
    renderWithTheme(<Harness draft={pipelineDraft({ diff: { ...empty, nodes_changed: [] } })} />);
    expect(screen.getByText('This draft adds no code, tool, agent or pipeline call.')).toBeInTheDocument();
    expect(screen.getByTestId('structural-diff-none')).toBeInTheDocument();
    expect(DRAFT_YAML).not.toBe(SAVED_YAML);
  });

  it('lists the warnings of the validator', () => {
    renderWithTheme(<Harness draft={pipelineDraft({ warnings: [{ code: 'W_X', message: 'Node start has no description' }] })} />);
    expect(screen.getByTestId('draft-warnings')).toHaveTextContent('Node start has no description');
  });

  it('gives every tick its own accessible name: the kind and the item, even for two items of one node', () => {
    const toolkit = (alias: string) => ({ id: `toolkit:start:${alias}:added`, kind: 'toolkit', change: 'added', node_id: 'start', summary: 's' }) as const;
    const secret = { id: 'secret:start:API_KEY', kind: 'secret', change: 'added', node_id: 'start', summary: 's' } as const;
    renderWithTheme(<Harness draft={pipelineDraft({ reach: [toolkit('github'), toolkit('jira'), secret] })} />);
    const names = screen.getAllByRole('checkbox').map((box) => box.getAttribute('aria-label'));
    expect(new Set(names).size).toBe(3);
    expect(names).toContain('I have read the Toolkit start · github and accept it');
    expect(names).toContain('I have read the Secret start · API_KEY and accept it');
  });

  it('keys two equal warnings apart, so both are drawn and React does not complain', () => {
    const error = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const warning = { code: 'W_X', node_id: 'start', message: 'same words' };
    renderWithTheme(<Harness draft={pipelineDraft({ warnings: [warning, warning] })} />);
    expect(screen.getByTestId('draft-warnings').querySelectorAll('li')).toHaveLength(2);
    expect(error.mock.calls.flat().join(' ')).not.toContain('same key');
    error.mockRestore();
  });

  it('writes invisible characters out wherever the model wrote them, and flags the draft', () => {
    const reach = { ...CODE_REACH, node_id: 'st\u200Bart', id: 'node:st\u200Bart:changed', detail: 'x\u202Ey' };
    const diff = { ...pipelineDraft().diff, nodes_added: ['n\u2066ew'], edges_added: [{ from: 'a\u200D', to: 'b' }] };
    renderWithTheme(<Harness draft={pipelineDraft({ reach: [reach], diff, warnings: [{ code: 'W', node_id: 'q\u200B', message: 'm\u0007' }] })} />);
    expect(screen.getByTestId('draft-invisible-warning')).toBeInTheDocument();
    expect(screen.getByTestId(`reach-item-${reach.id}`)).toHaveTextContent('st⟦U+200B⟧art');
    expect(screen.getByTestId(`reach-detail-${reach.id}`)).toHaveTextContent('x⟦U+202E⟧y');
    expect(screen.getByTestId('structural-diff-nodesAdded')).toHaveTextContent('n⟦U+2066⟧ew');
    expect(screen.getByTestId('structural-diff-edgesAdded')).toHaveTextContent('a⟦U+200D⟧ → b');
    expect(screen.getByTestId('draft-warnings')).toHaveTextContent('q⟦U+200B⟧');
    expect(screen.getByTestId('draft-warnings')).toHaveTextContent('m⟦U+0007⟧');
    expect(screen.getByLabelText('I have read the Code st⟦U+200B⟧art and accept it')).toBeInTheDocument();
    // The model's words are drawn left-to-right inside an isolate, whatever the page direction.
    expect(screen.getByTestId(`reach-detail-${reach.id}`).querySelector('pre')).toHaveAttribute('dir', 'ltr');
  });

  it('does not flag a draft with ordinary text, and keeps the letters of right-to-left languages as they are', () => {
    const arabic = 'مرحبا بالعالم';
    renderWithTheme(<Harness draft={pipelineDraft({ reach: [{ ...CODE_REACH, detail: arabic }] })} />);
    expect(screen.queryByTestId('draft-invisible-warning')).toBeNull();
    expect(screen.getByTestId('reach-detail-node:start:changed').querySelector('pre')?.textContent).toBe(arabic);
  });

  it('says so when the only difference is the last line break', () => {
    const draft = pipelineDraft({ instructions: SAVED_YAML.replace(/\n$/, '') });
    renderWithTheme(<Harness draft={draft} />);
    expect(screen.getByTestId('draft-yaml-end-only')).toBeInTheDocument();
    expect(screen.queryByTestId('draft-yaml-too-large')).toBeNull();
  });

  it('does not say that for a real change', () => {
    renderWithTheme(<Harness draft={pipelineDraft()} />);
    expect(screen.queryByTestId('draft-yaml-end-only')).toBeNull();
  });

  it('says so when the texts are too large to compare line by line', () => {
    const huge = Array.from({ length: 2001 }, (_, i) => `line ${String(i)}`).join('\n');
    renderWithTheme(<Harness base={huge} draft={pipelineDraft({ instructions: `${huge}\nextra` })} />);
    expect(screen.getByTestId('draft-yaml-too-large')).toHaveTextContent('too long to compare line by line');
  });
});
