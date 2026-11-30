import { cleanup } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { authoredExtensionYaml, renderExtensionCard } from '../../__tests__/graphExtensionTestUtils';
import { DbNode } from './DbNode';

const BASE = '/api/v2';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/dbactions/prompt_lib/*/rule-names`, () =>
      HttpResponse.json({
        items: [
          { name: 'warehouse_pg.read', dialect: 'postgres', mode: 'read', enabled: true },
          { name: 'warehouse_pg.load', dialect: 'postgres', mode: 'write', enabled: true },
        ],
      }),
    ),
  );
});

afterEach(() => {
  cleanup();
  resetGeneratedClient();
});

const dbNodeYaml = `  - id: extension
    type: db
    operation: warehouse_pg.read
    mode: read
    statements:
      - sql: "SELECT id FROM orders WHERE batch_id = $1"
        params:
          - from: batch_id
            type: text
    result:
      mode: rows
      max_rows: 500
    input:
      - batch_id
    output:
      - rows_out
    transition: END`;

describe('DbNode', () => {
  it('renders inside ExtensionNodeShell with DbActionSettings and Advanced NodeSettings section', async () => {
    const yaml = authoredExtensionYaml(dbNodeYaml);
    const view = renderExtensionCard(DbNode, yaml);
    expect(await view.findByTestId('pipelines-db-action-settings')).toBeTruthy();
    expect(view.getByTestId('pipelines-db-statements-editor')).toBeTruthy();
    expect(view.getByRole('button', { name: /advanced/i })).toBeTruthy();
  });
});
