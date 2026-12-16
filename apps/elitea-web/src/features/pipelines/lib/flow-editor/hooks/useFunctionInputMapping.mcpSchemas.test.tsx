/**
 * #3783: an MCP toolkit set up with "Load Tools" in this app stores the tool
 * NAMES in `settings.available_mcp_tools` and the schemas in
 * `settings.available_mcp_tool_schemas`. The pipeline editor read only
 * `available_mcp_tools[].args_schema`, found nothing, still reported the
 * schema as resolved, and saved the node's mapping as `{}`.
 */
import { waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithRouterAndProject } from '../../../__tests__/testUtils';
import type { YamlPipelineDocument } from '../helpers/pipelineFlow.types';
import type { UseFunctionInputMappingArgs, UseFunctionInputMappingResult, VersionTool } from './useFunctionInputMapping';
import { useFunctionInputMapping } from './useFunctionInputMapping';

const BASE = '/api/v2';
const PROJECT_ID = 'proj-1';

function HookProbe({ onResult, ...args }: UseFunctionInputMappingArgs & { onResult: (result: UseFunctionInputMappingResult) => void }) {
  onResult(useFunctionInputMapping(args));
  return null;
}

/** What `pages/toolkits/lib/useMcpLoadTools.tsx` writes for the Hugging Face MCP of the issue. */
const LOADED_MCP_TOOLKIT: VersionTool = {
  id: '7',
  type: 'mcp',
  name: 'hf',
  toolkit_name: 'hf',
  settings: {
    selected_tools: ['hub_repo_details', 'hf_whoami'],
    available_mcp_tools: ['hub_repo_details', 'hf_whoami'],
    available_mcp_tool_schemas: {
      hub_repo_details: {
        name: 'hub_repo_details',
        description: 'Details of a Hub repository',
        inputSchema: {
          type: 'object',
          properties: {
            repo_ids: { type: 'array', description: 'Repository ids' },
            repo_type: { type: 'string', enum: ['model', 'dataset', 'space'] },
          },
          required: ['repo_ids'],
        },
      },
      hf_whoami: { name: 'hf_whoami', inputSchema: { type: 'object', properties: {} } },
    },
  },
};

function renderProbe(yamlJsonObject: YamlPipelineDocument, versionTools: readonly VersionTool[]) {
  const setYamlJsonObject = vi.fn();
  const results: { latest?: UseFunctionInputMappingResult } = {};
  renderWithRouterAndProject(
    <HookProbe
      id="Mcp_1"
      yamlJsonObject={yamlJsonObject}
      setYamlJsonObject={setYamlJsonObject}
      versionTools={versionTools}
      onResult={result => {
        results.latest = result;
      }}
    />,
    PROJECT_ID,
  );
  return { setYamlJsonObject, results };
}

describe('useFunctionInputMapping: MCP schemas saved by Load Tools (#3783)', () => {
  beforeEach(() => {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(http.get(`${BASE}/elitea_core/toolkits/prompt_lib/${PROJECT_ID}`, () => HttpResponse.json({})));
  });

  afterEach(() => {
    resetGeneratedClient();
  });

  it('lists the parameters from available_mcp_tool_schemas and writes the required one to input_mapping', async () => {
    const { setYamlJsonObject, results } = renderProbe(
      { nodes: [{ id: 'Mcp_1', type: 'mcp', toolkit_name: 'hf', tool: 'hub_repo_details' }] },
      [LOADED_MCP_TOOLKIT],
    );

    await waitFor(() => expect(results.latest?.requiredInputs).toEqual(['repo_ids']));
    await waitFor(() => expect(Object.keys(results.latest?.inputMappings ?? {}).sort()).toEqual(['repo_ids', 'repo_type']));
    expect(results.latest?.isSchemaResolved).toBe(true);
    expect(results.latest?.mappingInfo['repo_type']).toMatchObject({ enum: ['model', 'dataset', 'space'] });

    const written = setYamlJsonObject.mock.calls.at(-1)?.[0] as YamlPipelineDocument;
    expect(written.nodes?.[0]?.input_mapping).toHaveProperty('repo_ids');
  });

  it('a tool without parameters resolves to an empty mapping', async () => {
    const { results } = renderProbe(
      { nodes: [{ id: 'Mcp_1', type: 'mcp', toolkit_name: 'hf', tool: 'hf_whoami' }] },
      [LOADED_MCP_TOOLKIT],
    );

    await waitFor(() => expect(results.latest?.isSchemaResolved).toBe(true));
    expect(results.latest?.inputMappings).toEqual({});
  });

  it('is not resolved, and keeps the saved mapping, when no schema was stored for the tool', async () => {
    const saved = { repo_ids: { type: 'fixed', value: ['org/model'] } };
    const namesOnly: VersionTool = { ...LOADED_MCP_TOOLKIT, settings: { available_mcp_tools: ['hub_repo_details'] } };
    const { setYamlJsonObject, results } = renderProbe(
      { nodes: [{ id: 'Mcp_1', type: 'mcp', toolkit_name: 'hf', tool: 'hub_repo_details', input_mapping: saved }] },
      [namesOnly],
    );

    await waitFor(() => expect(results.latest?.selectedToolkit).toBeDefined());
    expect(results.latest?.isSchemaResolved).toBe(false);
    await waitFor(() => expect(results.latest?.inputMappings).toEqual(saved));
    for (const [doc] of setYamlJsonObject.mock.calls as [YamlPipelineDocument][]) {
      expect(doc.nodes?.[0]?.input_mapping).toEqual(saved);
    }
  });
});
