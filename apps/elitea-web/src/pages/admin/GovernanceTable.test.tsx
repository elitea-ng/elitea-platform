/**
 * Issue 3309: the row actions of Console > Model limits and rules sat in a plain wrapper, and the theme's IconButton is
 * `display: flex`, so the Edit and Delete buttons stacked and the second overlapped the next row. The two buttons
 * share one non-wrapping flex row.
 */
import { describe, expect, it, vi } from 'vitest';
import { screen } from '@testing-library/react';

import { GovernanceTable } from './GovernanceTable';
import { renderAdminRoute } from './__tests__/testRouter';
import type { GovernanceRow } from './api/adminGovernanceApi';

const ROWS = [
  { id: 'g1', type: 'budget', section: 'governance', name: 'team-budget', data: {}, enabled: true },
  { id: 'g2', type: 'rate_limit', section: 'governance', name: 'burst-cap', data: {}, enabled: true },
  { id: 'g3', type: 'model_config', section: 'governance', name: 'allowlist', data: {}, enabled: false },
] as GovernanceRow[];

describe('GovernanceTable row actions', () => {
  it('keeps Edit and Delete side by side in one non-wrapping row for every editable row', () => {
    renderAdminRoute(<GovernanceTable rows={ROWS} search="" onSearchChange={vi.fn()} onEdit={vi.fn()} onDelete={vi.fn()} />);

    const groups = screen.getAllByTestId('governance-row-actions');
    expect(groups).toHaveLength(ROWS.length);
    for (const group of groups) {
      const style = getComputedStyle(group);
      expect(style.display).toBe('flex');
      expect(style.flexWrap).toBe('nowrap');
      expect(group.querySelectorAll('button')).toHaveLength(2);
    }
  });
});
