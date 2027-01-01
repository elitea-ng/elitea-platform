import { describe, expect, it } from 'vitest';

import { newToolkitAccess, newToolkitSettingsDefaults, scalarSchemaDefaults, withMissingSettingsDefaults } from './schemaDefaults';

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

describe('newToolkitSettingsDefaults', () => {
  const properties = { timeout: { type: 'integer', default: 300 }, retries: { type: 'integer', default: 0 } };

  it('seeds the Remote MCP and the pre-built MCP types', () => {
    expect(newToolkitSettingsDefaults('mcp', properties)).toEqual({ timeout: 300, retries: 0 });
    expect(newToolkitSettingsDefaults('mcp_github', properties)).toEqual({ timeout: 300, retries: 0 });
  });

  it('seeds no other toolkit type, whose form reads a filled field as input', () => {
    expect(newToolkitSettingsDefaults('jira', properties)).toEqual({});
    expect(newToolkitSettingsDefaults('github', properties)).toEqual({});
  });
});

describe('withMissingSettingsDefaults', () => {
  const properties = { timeout: { type: 'integer', default: 300 }, max: { type: 'integer', default: 0 } };

  it('shows the default of a setting an older MCP does not have, and keeps every stored value', () => {
    expect(withMissingSettingsDefaults('mcp', properties, { timeout: 5, max: null })).toEqual({ timeout: 5, max: 0 });
    expect(withMissingSettingsDefaults('mcp', properties, { timeout: '' })).toEqual({ timeout: '', max: 0 });
  });

  it('answers the same object when nothing is missing or the type is not an MCP', () => {
    const settings = { timeout: 5, max: 9 };
    expect(withMissingSettingsDefaults('mcp', properties, settings)).toBe(settings);
    const jira = {};
    expect(withMissingSettingsDefaults('jira', properties, jira)).toBe(jira);
  });
});

describe('newToolkitAccess', () => {
  it('starts a new toolkit of a type with the Access setting read only, and gives no other type a value', () => {
    expect(newToolkitAccess({ access: { ui_component: 'toolkit_access', absent: 'read_write' } })).toEqual({ access: 'read_only' });
    expect(newToolkitAccess({ access: { type: 'string' } })).toEqual({});
    expect(newToolkitAccess(undefined)).toEqual({});
  });
});
