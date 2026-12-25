import { act, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { ApplicationVersionDetail } from '@/shared/api/generated/model';
import { server } from '@/test/setup';

import { renderWithRouterAndProject } from '../__tests__/testUtils';
import { toAttachmentEntries, toNodeToolRows } from '../lib/tool-picker/attachmentSeed.helpers';
import { widenAttachments } from '../lib/tool-picker/attachmentWiden.helpers';
import { useNodeAttachments } from '../lib/tool-picker/useNodeAttachments';
import { usePipelineAttachmentsStore } from './pipelineAttachmentsStore';
import { usePipelineAttachmentsPlane, type PipelineAttachmentsPlane } from './usePipelineAttachmentsPlane';
import { usePipelineYamlStore } from './pipelineYamlStore';

const BASE = '/api/v2';
const PROJECT_ID = 'proj-1';

const GITHUB_ROW = {
  id: '00000015-0000-4000-8001-000000000000',
  tool_id: '00000015-0000-4000-8001-000000000000',
  entity_type: 'agent',
  type: 'github',
  name: 'GitHub Prod',
  toolkit_name: 'gh_prod',
  selected_tools: [],
  config: { selected_tools: ['list_issues', 'create_pr'] },
};

function version(tools: readonly unknown[]): ApplicationVersionDetail {
  return {
    id: '00000001-0000-4000-8001-000000000000',
    application_id: '00000042-0000-4000-8001-000000000000',
    name: 'base',
    status: 'draft',
    agent_type: 'pipeline',
    tools,
  } as unknown as ApplicationVersionDetail;
}

interface Probe {
  readonly plane: () => PipelineAttachmentsPlane;
  readonly nodes: () => ReturnType<typeof useNodeAttachments>;
}

function mountPlane(activeVersion: ApplicationVersionDetail): Probe {
  let plane: PipelineAttachmentsPlane | undefined;
  let nodes: ReturnType<typeof useNodeAttachments> | undefined;
  function Page() {
    plane = usePipelineAttachmentsPlane(activeVersion, PROJECT_ID);
    nodes = useNodeAttachments();
    return null;
  }
  renderWithRouterAndProject(<Page />, PROJECT_ID);
  return {
    plane: () => {
      if (plane === undefined) throw new Error('not mounted');
      return plane;
    },
    nodes: () => {
      if (nodes === undefined) throw new Error('not mounted');
      return nodes;
    },
  };
}

function loadYaml(nodes: readonly Readonly<Record<string, unknown>>[]): void {
  usePipelineYamlStore.getState().initPipelineYaml({ yamlCode: '', yamlJsonObject: { nodes } });
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(http.get(`${BASE}/elitea_core/toolkits/prompt_lib/${PROJECT_ID}`, () => HttpResponse.json({})));
});

afterEach(() => {
  resetGeneratedClient();
  usePipelineAttachmentsStore.getState().deactivate();
  loadYaml([]);
});

describe('attachmentSeed.helpers', () => {
  it('keys a stored toolkit by the toolkit, and reads an empty mapping selection as no narrowing', () => {
    const [entry] = toAttachmentEntries([GITHUB_ROW]);
    expect(entry).toMatchObject({ id: '00000015-0000-4000-8001-000000000000', tool_id: '00000015-0000-4000-8001-000000000000', toolkit_name: 'gh_prod' });
    expect(entry?.settings?.selected_tools).toEqual(['list_issues', 'create_pr']);
  });

  it('offers the nodes every tool of a toolkit narrowed for storage', () => {
    const [row] = toNodeToolRows([
      { id: '00000015-0000-4000-8001-000000000000', type: 'github', settings: { available_tools: ['a', 'b'], selected_tools: ['a'] } },
    ]) as { settings: { selected_tools: string[] } }[];
    expect(row?.settings.selected_tools).toEqual(['a', 'b']);
  });

  it('carries the application and version ids of a stored agent', () => {
    const [entry] = toAttachmentEntries([
      { id: '00000007-0000-4000-8001-000000000000', type: 'application', name: 'Helper', config: { application_id: '00000020-0000-4000-8001-000000000000', application_version_id: '00000003-0000-4000-8001-000000000000' } },
    ]);
    expect(entry?.settings).toEqual({ application_id: '00000020-0000-4000-8001-000000000000', application_version_id: '00000003-0000-4000-8001-000000000000' });
  });
});

describe('widenAttachments', () => {
  it('keeps what the version had and adds what the nodes picked, a toolkit with the tools of both', () => {
    const initial = [
      { id: '00000001-0000-4000-8001-000000000000', type: 'github', settings: { selected_tools: ['a'] } },
      { id: '00000002-0000-4000-8001-000000000000', type: 'jira', settings: { selected_tools: ['x'] } },
    ];
    const current = [
      { id: '00000001-0000-4000-8001-000000000000', type: 'github', settings: { selected_tools: ['b'] } },
      { id: '00000003-0000-4000-8001-000000000000', type: 'slack', settings: { selected_tools: ['post'] } },
    ];
    const widened = widenAttachments(initial, current);
    expect(widened.map((tool) => tool.id)).toEqual(['00000001-0000-4000-8001-000000000000', '00000002-0000-4000-8001-000000000000', '00000003-0000-4000-8001-000000000000']);
    expect(widened[0]?.settings?.selected_tools).toEqual(['a', 'b']);
  });

  it('switches an agent to the version the node picked', () => {
    const widened = widenAttachments(
      [{ type: 'application', name: 'Helper', settings: { application_id: '00000020-0000-4000-8001-000000000000', application_version_id: '00000001-0000-4000-8001-000000000000' } }],
      [{ type: 'application', name: 'Helper', settings: { application_id: '00000020-0000-4000-8001-000000000000', application_version_id: '00000002-0000-4000-8001-000000000000' } }],
    );
    expect(widened).toHaveLength(1);
    expect(widened[0]?.settings?.application_version_id).toBe('00000002-0000-4000-8001-000000000000');
  });
});

describe('usePipelineAttachmentsPlane', () => {
  /**
   * Issue 3541: on the editor page a node pick attaches a project toolkit that the pipeline did not have,
   * and Save writes that relation. Before, the pickers listed attached tools only, so nothing could be picked.
   */
  it('attaches a toolkit a node picked, and Save writes the relation', async () => {
    const patches: unknown[] = [];
    server.use(
      http.get(`${BASE}/elitea_core/tool/prompt_lib/${PROJECT_ID}/00000015-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({ id: '00000015-0000-4000-8001-000000000000', type: 'github', name: 'GitHub Prod', settings: { selected_tools: ['list_issues'] } }),
      ),
      http.patch(`${BASE}/elitea_core/tool/prompt_lib/${PROJECT_ID}/00000015-0000-4000-8001-000000000000`, async ({ request }) => {
        patches.push(await request.json());
        return HttpResponse.json({ ok: true });
      }),
    );
    loadYaml([]);
    const probe = mountPlane(version([]));
    await waitFor(() => expect(probe.nodes().active).toBe(true));

    await act(async () => {
      await probe.nodes().pickToolkit({ id: '00000015-0000-4000-8001-000000000000', name: 'GitHub Prod', type: 'github' }, { toolkitName: 'gh_prod', mcp: false }, () => {
        usePipelineYamlStore.getState().setYamlJsonObject({
          nodes: [{ id: 'n1', type: 'toolkit', toolkit_name: 'gh_prod', tool: 'list_issues' }],
        });
      });
    });
    await waitFor(() => expect(probe.plane().isDirty).toBe(true));
    expect(probe.plane().nodeToolRows).toHaveLength(1);

    const ok = await act(() => probe.plane().apply('00000042-0000-4000-8001-000000000000', '00000001-0000-4000-8001-000000000000'));
    expect(ok).toBe(true);
    expect(patches).toEqual([expect.objectContaining({ entity_id: '00000042-0000-4000-8001-000000000000', entity_version_id: '00000001-0000-4000-8001-000000000000', has_relation: true })]);
    await waitFor(() => expect(probe.plane().isDirty).toBe(false));
    // Nothing left to narrow: the second half issues no request.
    expect(await act(() => probe.plane().settle('00000042-0000-4000-8001-000000000000', '00000001-0000-4000-8001-000000000000'))).toBe(true);
    expect(patches).toHaveLength(1);
  });

  /**
   * Issue 3545: clearing the toolkit a node used left the relation in place, because nothing reconciled
   * the attachments with the nodes on Save. Now the YAML change drops it and Save removes the relation.
   */
  it('removes the relation of a toolkit no node uses any more', async () => {
    const patches: unknown[] = [];
    server.use(
      http.patch(`${BASE}/elitea_core/tool/prompt_lib/${PROJECT_ID}/00000015-0000-4000-8001-000000000000`, async ({ request }) => {
        patches.push(await request.json());
        return HttpResponse.json({ ok: true });
      }),
    );
    loadYaml([{ id: 'n1', type: 'toolkit', toolkit_name: 'gh_prod', tool: 'list_issues' }]);
    const probe = mountPlane(version([GITHUB_ROW]));
    await waitFor(() => expect(probe.nodes().active).toBe(true));
    expect(probe.plane().isDirty).toBe(false);

    act(() => {
      usePipelineYamlStore.getState().setYamlJsonObject({ nodes: [{ id: 'n1', type: 'toolkit' }] });
    });
    await waitFor(() => expect(probe.plane().isDirty).toBe(true));

    // Before the version PUT nothing is detached, so a PUT that fails leaves the toolkit its graph names.
    expect(await act(() => probe.plane().apply('00000042-0000-4000-8001-000000000000', '00000001-0000-4000-8001-000000000000'))).toBe(true);
    expect(patches).toEqual([]);
    // After the PUT succeeded, the toolkit no node uses is detached.
    expect(await act(() => probe.plane().settle('00000042-0000-4000-8001-000000000000', '00000001-0000-4000-8001-000000000000'))).toBe(true);
    expect(patches).toEqual([expect.objectContaining({ has_relation: false })]);
    await waitFor(() => expect(probe.plane().isDirty).toBe(false));
  });

  /** Review finding: a YAML edit that briefly names no tool must not detach it for good. */
  it('keeps an attachment through a YAML edit that briefly names no tool', async () => {
    loadYaml([{ id: 'n1', type: 'toolkit', toolkit_name: 'gh_prod', tool: 'list_issues' }]);
    const probe = mountPlane(version([GITHUB_ROW]));
    await waitFor(() => expect(probe.nodes().active).toBe(true));

    act(() => {
      usePipelineYamlStore.getState().setYamlJsonObject({ nodes: [{ id: 'n1', type: 'toolkit', toolkit_name: 'gh_pro', tool: 'list_issues' }] });
    });
    await waitFor(() => expect(probe.plane().isDirty).toBe(true));
    act(() => {
      usePipelineYamlStore.getState().setYamlJsonObject({ nodes: [{ id: 'n1', type: 'toolkit', toolkit_name: 'gh_prod', tool: 'list_issues' }] });
    });

    await waitFor(() => expect(probe.plane().isDirty).toBe(false));
    expect(probe.plane().nodeToolRows).toHaveLength(1);
  });

  it('reports a failed relation write and keeps the change unsaved', async () => {
    server.use(
      http.patch(`${BASE}/elitea_core/tool/prompt_lib/${PROJECT_ID}/00000015-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({ error: 'forbidden' }, { status: 403 }),
      ),
    );
    loadYaml([{ id: 'n1', type: 'toolkit', toolkit_name: 'gh_prod', tool: 'list_issues' }]);
    const probe = mountPlane(version([GITHUB_ROW]));
    await waitFor(() => expect(probe.nodes().active).toBe(true));
    act(() => {
      usePipelineYamlStore.getState().setYamlJsonObject({ nodes: [] });
    });

    const ok = await act(() => probe.plane().settle('00000042-0000-4000-8001-000000000000', '00000001-0000-4000-8001-000000000000'));
    expect(ok).toBe(false);
    await waitFor(() => expect(probe.plane().error).toContain('gh_prod'));
    expect(probe.plane().isDirty).toBe(true);
  });

  it('Discard puts the loaded attachments back', async () => {
    loadYaml([{ id: 'n1', type: 'toolkit', toolkit_name: 'gh_prod', tool: 'list_issues' }]);
    const probe = mountPlane(version([GITHUB_ROW]));
    await waitFor(() => expect(probe.nodes().active).toBe(true));
    act(() => {
      usePipelineYamlStore.getState().setYamlJsonObject({ nodes: [] });
    });
    await waitFor(() => expect(probe.plane().isDirty).toBe(true));

    act(() => {
      usePipelineAttachmentsStore.getState().reset();
      usePipelineYamlStore.getState().resetPipelineYaml();
    });
    await waitFor(() => expect(probe.plane().isDirty).toBe(false));
    expect(probe.plane().nodeToolRows).toHaveLength(1);
  });
});
