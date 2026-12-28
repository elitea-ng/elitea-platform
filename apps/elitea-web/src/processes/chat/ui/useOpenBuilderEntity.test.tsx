import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { Participant } from '@/entities/participant';
import { server } from '../../../test/setup';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { useOpenBuilderEntity } from './useOpenBuilderEntity';

const BASE = '/api/v2';
const PROJECT = '00000007-0000-4000-8001-000000000000';
const V55 = '00000055-0000-4000-8001-000000000000';

afterEach(() => resetGeneratedClient());

function setup(withProject = true) {
  const projectId = withProject ? PROJECT : undefined;
  configureGeneratedClient({ baseUrl: BASE });
  const onShowAgentEditor = vi.fn();
  const onShowPipelineEditor = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }): ReactNode => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  const { result } = renderHook(() => useOpenBuilderEntity({ projectId, onShowAgentEditor, onShowPipelineEditor }), { wrapper });
  return { open: result.current, onShowAgentEditor, onShowPipelineEditor };
}

const stored = { id: '00000102-0000-4000-8001-000000000000', name: 'Reviewer', versions: [{ id: V55 }], version_details: { id: V55 } };

describe('useOpenBuilderEntity', () => {
  it('opens a created agent on its stored version', async () => {
    server.use(http.get(`${BASE}/elitea_core/application/prompt_lib/00000007-0000-4000-8001-000000000000/00000102-0000-4000-8001-000000000000`, () => HttpResponse.json(stored)));
    const { open, onShowAgentEditor, onShowPipelineEditor } = setup();
    await expect(open({ type: 'agent', id: '00000102-0000-4000-8001-000000000000', name: 'Reviewer', op: 'created' })).resolves.toBe(true);
    expect(onShowPipelineEditor).not.toHaveBeenCalled();
    const opened = onShowAgentEditor.mock.calls[0]?.[0] as Participant;
    expect(opened.entityName).toBe('application');
    expect(opened.entityMeta).toMatchObject({ id: '00000102-0000-4000-8001-000000000000', projectId: '00000007-0000-4000-8001-000000000000', name: 'Reviewer' });
    expect(opened.entitySettings?.versionId).toBe(V55);
  });

  it('opens a pipeline in the pipeline editor', async () => {
    server.use(http.get(`${BASE}/elitea_core/application/prompt_lib/00000007-0000-4000-8001-000000000000/00000009-0000-4000-8001-000000000000`, () => HttpResponse.json({ ...stored, id: '00000009-0000-4000-8001-000000000000' })));
    const { open, onShowAgentEditor, onShowPipelineEditor } = setup();
    await expect(open({ type: 'pipeline', id: '00000009-0000-4000-8001-000000000000', name: 'Nightly', op: 'updated' })).resolves.toBe(true);
    expect(onShowAgentEditor).not.toHaveBeenCalled();
    const opened = onShowPipelineEditor.mock.calls[0]?.[0] as Participant;
    expect(opened.entityName).toBe('pipeline');
  });

  it('answers false for a skill, with no project, and for an agent that has no version', async () => {
    server.use(http.get(`${BASE}/elitea_core/application/prompt_lib/00000007-0000-4000-8001-000000000000/00000003-0000-4000-8001-000000000000`, () => HttpResponse.json({ id: '00000003-0000-4000-8001-000000000000', name: 'Empty', versions: [] })));
    const { open, onShowAgentEditor } = setup();
    await expect(open({ type: 'skill', id: '00000041-0000-4000-8001-000000000000', name: 'Changelog', op: 'created' })).resolves.toBe(false);
    await expect(open({ type: 'agent', id: '00000003-0000-4000-8001-000000000000', name: 'Empty', op: 'created' })).resolves.toBe(false);
    await expect(setup(false).open({ type: 'agent', id: '00000102-0000-4000-8001-000000000000', name: 'Reviewer', op: 'created' })).resolves.toBe(false);
    expect(onShowAgentEditor).not.toHaveBeenCalled();
  });

  it('sends no read for an id that is an old number', async () => {
    let reads = 0;
    server.use(http.get(`${BASE}/elitea_core/application/prompt_lib/:project/:agent`, () => {
      reads += 1;
      return HttpResponse.json(stored);
    }));
    const { open, onShowAgentEditor } = setup();
    await expect(open({ type: 'agent', id: '102', name: 'Reviewer', op: 'created' })).resolves.toBe(false);
    expect(reads).toBe(0);
    expect(onShowAgentEditor).not.toHaveBeenCalled();
  });
});
