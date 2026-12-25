/**
 * Issue 2928: the chat pipeline editor's Save must store the YAML the person
 * edited in the Flow/YAML editor, not the copy its configuration form seeded
 * from the server. It used to send the stored text, report success, and leave
 * the YAML edit unsaved with Save and Discard both greyed out.
 */
import type { ReactElement, ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { usePipelineYamlStore } from '@/features/pipelines/model/pipelineYamlStore';
import { getEditApplicationMockHandler, getGetApplicationMockHandler, getGetApplicationVersionDetailMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useChatPipelineConfig } from './useChatPipelineConfig';

const STORED = 'entry_point: LLM_1\nnodes:\n  - id: LLM_1\n    type: llm\n    transition: END\n';
const EDITED = 'entry_point: LLM_1\nnodes:\n  - id: LLM_1\n    type: llm\n    transition: LLM_2\n  - id: LLM_2\n    type: llm\n    transition: END\n';
/** Pasted without conversion: ids the runtime refuses. */
const REFUSED = 'entry_point: LLM 1\nnodes:\n  - id: LLM 1\n    type: llm\n    transition: END\n';

function wrapper({ children }: { readonly children: ReactNode }): ReactNode {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

/** Serves the stored version and records every version PUT body. */
function serveStoredPipeline(): unknown[] {
  const bodies: unknown[] = [];
  server.use(
    getGetApplicationVersionDetailMockHandler({ id: '10', application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft', instructions: STORED }),
    getGetApplicationMockHandler({ id: '1', name: 'App', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
    http.put('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', async ({ request }) => {
      bodies.push(await request.json());
      return HttpResponse.json({ id: '10', application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' }, { status: 201 });
    }),
    getEditApplicationMockHandler({ id: '1', name: 'App', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z' }),
  );
  return bodies;
}

/** The editor beside the form: loaded from `base`, now holding `live`. */
function editorHolds(base: string, live: string): void {
  usePipelineYamlStore.getState().initPipelineYaml({ yamlCode: base, yamlJsonObject: {} });
  usePipelineYamlStore.getState().setYamlCode(live);
}

/** The instructions the configuration form seeded (see `useChatPipelineConfig.test.tsx`'s `panelProps`). */
function seededInstructions(panels: { readonly tools: ReactNode; readonly information?: ReactNode }): unknown {
  const element = panels.information as ReactElement<{ readonly values: { readonly version_details: Record<string, unknown> } }>;
  return element.props.values.version_details['instructions'];
}

async function renderLoaded() {
  const rendered = renderHook(
    () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
    { wrapper },
  );
  await waitFor(() => expect(seededInstructions(rendered.result.current.renderConfigurationPanels())).toBe(STORED));
  return rendered;
}

async function saveOnce(save: ((onSuccess: (saved: unknown) => void) => void) | undefined, bodies: readonly unknown[]): Promise<void> {
  await act(async () => {
    save?.(() => {});
    await waitFor(() => expect(bodies).toHaveLength(1));
  });
}

beforeEach(() => {
  server.use(http.get('*/elitea_core/platform_settings/prompt_lib', () => HttpResponse.json({ public_project_id: '00000001-0000-4000-8001-000000000000' })),
    http.get('*/auth/permissions/prompt_lib/:projectId', () => HttpResponse.json([{ name: 'models.applications.application.update', enabled: true }])));
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
  usePipelineYamlStore.getState().initPipelineYaml({ yamlCode: '', yamlJsonObject: {} });
});

describe('useChatPipelineConfig: Save carries the live pipeline YAML (issue 2928)', () => {
  it('stores the YAML edited in the editor', async () => {
    const bodies = serveStoredPipeline();
    editorHolds(STORED, EDITED);
    const { result } = await renderLoaded();

    await saveOnce(result.current.onSaveVersion, bodies);

    expect(bodies[0]).toMatchObject({ instructions: EDITED });
  });

  it('stores nothing when the live YAML is one the runtime refuses', async () => {
    const bodies = serveStoredPipeline();
    editorHolds(STORED, REFUSED);
    const { result } = await renderLoaded();

    await act(async () => {
      result.current.onSaveVersion?.(() => {});
      await new Promise((resolve) => setTimeout(resolve, 50));
    });

    expect(bodies).toEqual([]);
    expect(result.current.saveError).toContain('the runtime would not run it');
  });

  it('never writes, and never silently drops, a YAML edit made on another text than the stored one', async () => {
    const bodies = serveStoredPipeline();
    editorHolds('entry_point: Other\nnodes:\n  - id: Other\n    type: llm\n', EDITED);
    const { result } = await renderLoaded();

    await act(async () => {
      result.current.onSaveVersion?.(() => {});
      await new Promise((resolve) => setTimeout(resolve, 50));
    });

    expect(bodies).toEqual([]);
    expect(result.current.saveError).toContain('this pipeline changed since the editor loaded it');
  });

  it('saves a form-only change over a stored graph the runtime refuses', async () => {
    const bodies = serveStoredPipeline();
    editorHolds(REFUSED, REFUSED);
    const { result } = await renderLoaded();

    await saveOnce(result.current.onSaveVersion, bodies);

    expect(bodies[0]).toMatchObject({ instructions: STORED });
    expect(result.current.saveError).toBeUndefined();
  });
});
