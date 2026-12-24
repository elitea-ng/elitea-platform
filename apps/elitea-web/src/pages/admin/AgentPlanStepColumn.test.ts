/** The "Step" header of the plan's comparison table is not cut (issue 4652). */
import { describe, expect, it } from 'vitest';

import { changeColumns } from './AgentPlanDetails';

describe('plan comparison columns', () => {
  it('gives the Step column room for its word, as a fixed width the rows share', () => {
    const step = changeColumns().find((column) => column.field === 'step');
    expect(step?.width).toMatch(/^\d+(\.\d+)?rem$/);
    expect(parseFloat(step?.width ?? '0')).toBeGreaterThanOrEqual(4);
  });
});
