import { describe, expect, it } from 'vitest';

import { scalarSchemaDefaults } from './schemaDefaults';

describe('scalarSchemaDefaults', () => {
  it('keeps boolean and number defaults, including false and 0', () => {
    expect(
      scalarSchemaDefaults({
        timeout: { type: 'integer', default: 300 },
        ratio: { type: 'number', default: 0.5 },
        retries: { type: 'integer', default: 0 },
        enable_caching: { type: 'boolean', default: true },
        ssl_verify: { type: 'boolean', default: false },
      }),
    ).toEqual({ timeout: 300, ratio: 0.5, retries: 0, enable_caching: true, ssl_verify: false });
  });

  it('reads the Optional[X] anyOf shape', () => {
    expect(
      scalarSchemaDefaults({
        limit: { anyOf: [{ type: 'integer' }, { type: 'null' }], default: 10 },
        verbose: { anyOf: [{ type: 'null' }, { type: 'boolean', default: true }] },
      }),
    ).toEqual({ limit: 10, verbose: true });
  });

  it('leaves out text, null, list and mistyped defaults', () => {
    expect(
      scalarSchemaDefaults({
        url: { type: 'string', default: 'https://example.invalid/mcp' },
        client_id: { type: 'string', default: null },
        scopes: { type: 'array', default: [] },
        timeout: { type: 'integer', default: '300' },
        flag: { type: 'boolean', default: 'true' },
        infinite: { type: 'number', default: Number.POSITIVE_INFINITY },
        untyped: { default: 5 },
        broken: null,
      }),
    ).toEqual({});
  });

  it('answers nothing for a schema with no properties', () => {
    expect(scalarSchemaDefaults(undefined)).toEqual({});
  });
});
