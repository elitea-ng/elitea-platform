import { cleanup, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { collectGraphAdmissionIssues } from '../lib/graphAdmission.helpers';
import { isCompilerAdmittedNodeType } from '../lib/flow-editor/constants/runtimeContract.constants';
import { AddNodeMenu } from './AddNodeMenu';

afterEach(cleanup);

const document = {
  entry_point: 'split', state: { records: 'list', expanded: 'list' },
  nodes: [{ id: 'split', type: 'split_out', source: 'records', split: { mode: 'list' }, destination: 'item', output: ['expanded'], transition: 'END' }],
};

describe('SplitOut and Aggregate are admitted by default', () => {
  it('admits both node types and stops refusing them at save time', () => {
    expect(isCompilerAdmittedNodeType('split_out')).toBe(true);
    expect(isCompilerAdmittedNodeType('aggregate')).toBe(true);
    expect(collectGraphAdmissionIssues(document).filter((issue) => issue.rule === 'node.type')).toEqual([]);
  });

  it('still refuses a type no runtime runs', () => {
    expect(isCompilerAdmittedNodeType('map')).toBe(true);
    const issues = collectGraphAdmissionIssues({ ...document, nodes: [{ id: 'split', type: 'custom', transition: 'END' }] })
      .filter((issue) => issue.rule === 'node.type');
    expect(issues).toHaveLength(1);
    expect(issues[0]?.message).toBe('type: "custom" is not a node type this runtime can run — the whole pipeline is refused.');
  });

  it('offers SplitOut, Aggregate and Parallel in the Add node menu', async () => {
    const user = userEvent.setup();
    renderWithTheme(<AddNodeMenu onAddNode={vi.fn()} />);
    await user.click(screen.getByRole('button', { name: 'Add node' }));
    const entries = within(await screen.findByRole('menu')).getAllByRole('menuitem').map((item) => item.getAttribute('aria-label'));
    expect(entries).toHaveLength(16);
    expect(entries).toContain('SplitOut');
    expect(entries).toContain('Aggregate');
    expect(entries).toContain('Parallel');
    expect(entries).toContain('DB');
    expect(entries).toContain('HTTP Request');
  });

  it('validates HTTP response mode (artifact vs empty), forbidden configuration_id, and state refs', () => {
    const artifactDoc = {
      entry_point: 'fetch',
      state: { run_id: 'str', fx: 'dict' },
      nodes: [
        {
          id: 'fetch',
          type: 'http',
          revision: 2,
          operation: 'fx_reference.rates',
          request: { path: { run_id: { from: 'run_id' } } },
          response: { mode: 'artifact' },
          output: ['fx'],
          transition: 'END',
        },
      ],
    };
    expect(collectGraphAdmissionIssues(artifactDoc)).toEqual([]);

    const badDoc = {
      entry_point: 'fetch',
      state: { fx: 'dict' },
      nodes: [
        {
          id: 'fetch',
          type: 'http',
          revision: 2,
          operation: 'fx_reference.rates',
          configuration_id: '00000007-0000-4000-8001-000000000000',
          request: { path: { run_id: { from: 'missing_var' } } },
          response: { mode: 'empty' },
          output: ['fx'],
          transition: 'END',
        },
      ],
    };
    const issues = collectGraphAdmissionIssues(badDoc);
    expect(issues.some((i) => i.field === 'response.mode')).toBe(true);
    expect(issues.some((i) => i.field === 'configuration_id')).toBe(true);
    expect(issues.some((i) => i.field === 'request.path.run_id' && i.message.includes('missing_var'))).toBe(true);
  });
});
