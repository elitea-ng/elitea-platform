import { describe, expect, it } from 'vitest';

import type { AdmissionNode } from './graphAdmission.types';
import { dbRequiredFields } from './graphDbAdmission.helpers';

function makeNode(raw: Record<string, unknown>): AdmissionNode {
  return {
    id: 'query_orders',
    type: 'db',
    raw: { id: 'query_orders', type: 'db', ...raw },
  };
}

describe('dbRequiredFields', () => {
  it('accepts a valid read-mode DB node', () => {
    const issues = dbRequiredFields(
      makeNode({
        operation: 'warehouse_pg.read',
        mode: 'read',
        statements: [
          {
            sql: 'SELECT id FROM orders WHERE batch_id = $1',
            params: [{ from: 'batch_id', type: 'text' }],
          },
        ],
        result: { mode: 'rows', max_rows: 1000 },
        output: ['rows_out'],
      }),
    );
    expect(issues).toEqual([]);
  });

  it('refuses forbidden connection/credential fields on the node', () => {
    const issues = dbRequiredFields(
      makeNode({
        operation: 'warehouse_pg.read',
        host: '127.0.0.1',
        password: 'secret',
        configuration_id: 7,
        statements: [{ sql: 'SELECT 1' }],
        output: ['rows_out'],
      }),
    );
    expect(issues.map((i) => i.field)).toEqual(['host', 'password', 'configuration_id']);
  });

  it('refuses read mode with > 1 statement, write mode with > 16 statements, and invalid param types', () => {
    const multiRead = dbRequiredFields(
      makeNode({
        operation: 'wh.read',
        mode: 'read',
        statements: [{ sql: 'SELECT 1' }, { sql: 'SELECT 2' }],
        output: ['out'],
      }),
    );
    expect(multiRead.some((i) => i.field === 'statements')).toBe(true);

    const overWrite = dbRequiredFields(
      makeNode({
        operation: 'wh.write',
        mode: 'write',
        statements: Array.from({ length: 17 }, () => ({ sql: 'INSERT INTO t VALUES (1)' })),
        result: { mode: 'affected_counts' },
        output: ['out'],
      }),
    );
    expect(overWrite.some((i) => i.field === 'statements')).toBe(true);

    const badParam = dbRequiredFields(
      makeNode({
        operation: 'wh.read',
        mode: 'read',
        statements: [{ sql: 'SELECT $1', params: [{ from: 'x', type: 'binary' }] }],
        output: ['out'],
      }),
    );
    expect(badParam.some((i) => i.field === 'statements[0].params[0].type')).toBe(true);
  });
});
