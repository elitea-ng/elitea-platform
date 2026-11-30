import { describe, expect, it } from 'vitest';

import { deriveDbInputs, readDbStatements, writeDbStatements } from './dbAction.helpers';

describe('dbAction.helpers', () => {
  it('reads empty or missing statements as one blank statement', () => {
    expect(readDbStatements(undefined)).toEqual([{ sql: '', params: [] }]);
    expect(readDbStatements([])).toEqual([{ sql: '', params: [] }]);
  });

  it('round-trips statements and filters blank parameter state references', () => {
    const drafts = readDbStatements([
      {
        sql: 'INSERT INTO fact_orders(id, amt) VALUES ($1, $2)',
        params: [
          { from: 'order_id', type: 'text' },
          { from: 'amount', type: 'numeric' },
          { from: '  ', type: 'int8' },
        ],
      },
      { sql: 'DELETE FROM stage_orders' },
    ]);
    expect(writeDbStatements(drafts)).toEqual([
      {
        sql: 'INSERT INTO fact_orders(id, amt) VALUES ($1, $2)',
        params: [
          { from: 'order_id', type: 'text' },
          { from: 'amount', type: 'numeric' },
        ],
      },
      { sql: 'DELETE FROM stage_orders' },
    ]);
    expect(deriveDbInputs(drafts)).toEqual(['order_id', 'amount']);
  });
});
