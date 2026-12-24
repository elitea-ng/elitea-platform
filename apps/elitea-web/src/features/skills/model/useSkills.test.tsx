import { act, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import {
  createTestQueryClient,
  renderHookWithProviders,
} from '../__tests__/testUtils';
import { flattenSkillPages, skillQueryKeys, useAllSkills, useSkill, useSkillMutations, useSkills } from './useSkills';

const BASE = '/api/v2';
const skill = {
  id: 'skill-1',
  project_id: 'project-1',
  name: 'Review',
  description: 'Review code',
  type: 'skill',
  is_default: false,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
};

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('skills query hooks', () => {
  it('builds stable scoped query keys', () => {
    expect(skillQueryKeys.all('p')).toEqual(['skills', 'p']);
    expect(skillQueryKeys.list('p', 'q')).toEqual(['skills', 'p', 'list', 'q']);
    expect(skillQueryKeys.detail('p', 's')).toEqual(['skills', 'p', 'detail', 's', 'default']);
    expect(skillQueryKeys.detail('p', 's', 'v')).toEqual(['skills', 'p', 'detail', 's', 'v']);
  });

  it('loads list and detail only after identifiers are available', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, () =>
        HttpResponse.json({ items: [skill], total: 1, page: 1, page_size: 20, total_pages: 1 }),
      ),
      http.get(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, () =>
        HttpResponse.json(skill),
      ),
    );
    const list = renderHookWithProviders(() => useSkills('project-1', 'review'));
    await waitFor(() => expect(list.result.current.data?.pages[0]?.items).toHaveLength(1));
    const detail = renderHookWithProviders(() => useSkill('project-1', 'skill-1'));
    await waitFor(() => expect(detail.result.current.data?.name).toBe('Review'));

    const disabled = renderHookWithProviders(() => useSkills(undefined, ''));
    expect(disabled.result.current.fetchStatus).toBe('idle');
  });

  it('exposes working create, update, version, default, delete, draft, and import mutations', async () => {
    server.use(
      http.post(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, () => HttpResponse.json(skill)),
      http.put(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, () => HttpResponse.json(skill)),
      http.post(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, () => HttpResponse.json(skill)),
      http.patch(`${BASE}/elitea_core/skill_default_version/prompt_lib/:projectId/:skillId`, () => HttpResponse.json(skill)),
      http.delete(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, () => new HttpResponse(null, { status: 204 })),
      http.post(`${BASE}/elitea_core/generate_skill_draft/prompt_lib/:projectId`, () =>
        HttpResponse.json({ name: 'Draft', description: 'D', instructions: 'I', tags: [] }),
      ),
      http.post(`${BASE}/elitea_core/skill_import/prompt_lib/:projectId`, () => HttpResponse.json(skill)),
    );
    const queryClient = createTestQueryClient();
    const hook = renderHookWithProviders(() => useSkillMutations('project-1'), queryClient);
    const input = { name: 'Review', description: 'Code', instructions: 'Run', tags: [] };

    await act(() => hook.result.current.create.mutateAsync(input));
    await act(() => hook.result.current.update.mutateAsync({ skillId: 'skill-1', input }));
    await act(() =>
      hook.result.current.createVersion.mutateAsync({
        skillId: 'skill-1',
        input: { name: 'v2', instructions: 'Run', tags: [] },
      }),
    );
    await act(() =>
      hook.result.current.setDefault.mutateAsync({ skillId: 'skill-1', versionId: 'v2' }),
    );
    await act(() => hook.result.current.remove.mutateAsync({ skillId: 'skill-1' }));
    await act(() => hook.result.current.generate.mutateAsync('Make a skill'));
    await act(() =>
      hook.result.current.importFile.mutateAsync({
        file: new File(['---'], 'skill.md', { type: 'text/markdown' }),
        onConflict: 'ask',
      }),
    );

    expect(hook.result.current.generate.data?.name).toBe('Draft');
    expect(queryClient.getQueryState(skillQueryKeys.all('project-1'))).toBeUndefined();
  });
});

describe('skills paging (issue 3778 class)', () => {
  const rowOf = (n: number) => ({ ...skill, id: `skill-${n}`, name: `Skill ${n}` });
  const pageOf = (page: number, size: number, total: number) => ({
    items: Array.from({ length: Math.min(size, total - (page - 1) * size) }, (_, i) => rowOf((page - 1) * size + i + 1)),
    total,
    page,
    page_size: size,
    total_pages: Math.ceil(total / size),
  });

  it('adds the next page, starts again for a new search, and flattens without repeats', async () => {
    const asked: string[] = [];
    server.use(
      http.get(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, ({ request }) => {
        const url = new URL(request.url);
        asked.push(`${url.searchParams.get('query') ?? ''}:${url.searchParams.get('page')}`);
        return HttpResponse.json(pageOf(Number(url.searchParams.get('page')), 20, 45));
      }),
    );
    let query = '';
    const view = renderHookWithProviders(() => useSkills('project-1', query));
    await waitFor(() => expect(view.result.current.data?.pages).toHaveLength(1));
    await act(async () => {
      await view.result.current.fetchNextPage();
    });
    await waitFor(() => expect(flattenSkillPages(view.result.current.data?.pages)).toHaveLength(40));
    expect(view.result.current.hasNextPage).toBe(true);
    const first = view.result.current.data?.pages[0];
    expect(first && flattenSkillPages([first, first])).toHaveLength(20);
    query = 'zz';
    view.rerender();
    await waitFor(() => expect(asked).toContain('zz:1'));
    expect(asked).not.toContain('zz:2');
  });

  it('reads every page up to the bound and says when the project has more', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, ({ request }) =>
        HttpResponse.json(pageOf(Number(new URL(request.url).searchParams.get('page')), 100, 650)),
      ),
    );
    const view = renderHookWithProviders(() => useAllSkills('project-1'));
    await waitFor(() => expect(view.result.current.data).toBeDefined());
    expect(view.result.current.data?.items).toHaveLength(500);
    expect(view.result.current.data?.truncated).toBe(true);
  });

  it('reads all of a project below the bound without the notice', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, ({ request }) =>
        HttpResponse.json(pageOf(Number(new URL(request.url).searchParams.get('page')), 100, 230)),
      ),
    );
    const view = renderHookWithProviders(() => useAllSkills('project-1'));
    await waitFor(() => expect(view.result.current.data).toBeDefined());
    expect(view.result.current.data?.items).toHaveLength(230);
    expect(view.result.current.data?.truncated).toBe(false);
  });
});
