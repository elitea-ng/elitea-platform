/**
 * Coverage for the edit-mode pipeline configuration hook (#940 A12,
 * ELITEA-0928). No dedicated render is needed to drive this file's own
 * branches: `renderConfigurationPanels()` builds a plain React ELEMENT tree
 * (a `CreateAgentForm` wrapping an `AgentTagEditor`), and `onFieldChange`/
 * `onTagsChange` — this hook's two internal callbacks, neither of which is
 * part of `UseChatPipelineConfigResult` — are reachable as that tree's own
 * `information.props.onFieldChange` / `information.props.tagsSlot.props.
 * onChange`. Calling them directly exercises every branch this module owns
 * without mounting `CreateAgentForm` (a heavy real form component with its
 * own extensively-tested internals elsewhere).
 */
import type { ReactElement, ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  getEditApplicationMockHandler,
  getGetApplicationMockHandler,
  getGetApplicationVersionDetailMockHandler,
  getUpdateApplicationVersionMockHandler,
} from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { ApplicationVersionDetail } from '@/shared/api/generated/model';
import { server } from '@/test/setup';

import { useChatPipelineConfig } from './useChatPipelineConfig';

const g = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

function wrapper({ children }: { readonly children: ReactNode }): ReactNode {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

/**
 * Reads the `onFieldChange`/`tagsSlot` props off the built element tree
 * without mounting it. `renderConfigurationPanels`'s DECLARED return type
 * (`UseChatPipelineConfigResult`) only promises `tools` — `information` is
 * real at runtime (see this module's own doc comment) but not in that
 * narrower type, hence the cast.
 */
function panelProps(panels: { readonly tools: ReactNode; readonly information?: ReactNode }) {
  // A notice (public, no right) wraps the form in a fragment: banner first, form second.
  const wrapped = panels.information as ReactElement<{ readonly children?: readonly ReactNode[] }>;
  const children: unknown = wrapped.props.children;
  const inner: unknown = Array.isArray(children) ? (children as readonly unknown[])[1] : panels.information;
  const element = inner as ReactElement<{
    readonly onFieldChange: (path: string, value: unknown) => void;
    readonly generalSlots: { readonly tags: ReactElement<{ readonly value: readonly unknown[]; readonly onChange: (next: readonly { readonly name: string }[]) => void }> };
    readonly values: { readonly name: string; readonly description: string; readonly version_details: Record<string, unknown> };
  }>;
  return {
    onFieldChange: element.props.onFieldChange,
    onTagsChange: element.props.generalSlots.tags.props.onChange,
    tagValue: element.props.generalSlots.tags.props.value,
    values: element.props.values,
  };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  // The deployment's public project is the first GUID; the entities below live in the project of the seventh.
  server.use(http.get('*/elitea_core/platform_settings/prompt_lib', () => HttpResponse.json({ public_project_id: '00000001-0000-4000-8001-000000000000' })),
    http.get('*/auth/permissions/prompt_lib/:projectId', () => HttpResponse.json([{ name: 'models.applications.application.update', enabled: true }])));
});

afterEach(() => {
  resetGeneratedClient();
  vi.restoreAllMocks();
});

describe('useChatPipelineConfig — inactive (create mode / unresolvable ids)', () => {
  it('is inactive and offers no save when disabled', () => {
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000001-0000-4000-8001-000000000000' } }, enabled: false }),
      { wrapper },
    );
    expect(result.current.onSaveVersion).toBeUndefined();
    expect(result.current.isSavingVersion).toBe(false);
  });

  it('is inactive when the participant is null', () => {
    const { result } = renderHook(() => useChatPipelineConfig({ participant: null, enabled: true }), { wrapper });
    expect(result.current.onSaveVersion).toBeUndefined();
  });

  it('is inactive when the participant id is not a GUID (not text, not an old number)', () => {
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '7' }, entity_settings: { version_id: '00000001-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    expect(result.current.onSaveVersion).toBeUndefined();
  });

  it('is inactive when the participant names no version', () => {
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: {} }, enabled: true }),
      { wrapper },
    );
    expect(result.current.onSaveVersion).toBeUndefined();
  });

  it('is inactive when the participant names no project', () => {
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000001-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    expect(result.current.onSaveVersion).toBeUndefined();
  });

  it('renders an empty seed draft while nothing has loaded', () => {
    server.use(getGetApplicationVersionDetailMockHandler(() => new Promise(() => {})), getGetApplicationMockHandler(() => new Promise(() => {})));
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: null, enabled: true }),
      { wrapper },
    );
    const { values, tagValue } = panelProps(result.current.renderConfigurationPanels());
    expect(values).toEqual({ name: '', description: '', version_details: {} });
    expect(tagValue).toEqual([]);
  });
});

const FULL_VERSION: ApplicationVersionDetail = {
  id: g(10),
  application_id: '00000001-0000-4000-8001-000000000000',
  name: 'latest',
  status: 'draft',
  instructions: 'Do the thing',
  welcome_message: 'Hi!',
  conversation_starters: ['Start here', 42],
  // `tagNames()` accepts EITHER a bare string or a `{name}` object off the
  // wire (see that function's own comment) — `ApplicationVersionDetail`
  // only types the object shape, so the mixed array is cast as a whole.
  tags: ['alpha', { name: 'beta' }, { notAName: true }] as unknown as ApplicationVersionDetail['tags'],
  variables: [{ name: 'v1', value: 'x' }, { notName: 1 } as unknown as { name: string; value: string }],
  meta: { step_limit: 12 },
};

describe('useChatPipelineConfig — seeding from a full stored version', () => {
  it('seeds name/description/instructions/welcome/starters/tags/variables/step_limit', async () => {
    server.use(
      getGetApplicationVersionDetailMockHandler(FULL_VERSION),
      getGetApplicationMockHandler({ id: g(1), name: 'App name', description: 'App description', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );

    await waitFor(() => {
      const { values } = panelProps(result.current.renderConfigurationPanels());
      expect(values.name).toBe('App name');
    });

    const { values, tagValue } = panelProps(result.current.renderConfigurationPanels());
    expect(values).toEqual({
      name: 'App name',
      description: 'App description',
      version_details: {
        id: g(10),
        instructions: 'Do the thing',
        welcome_message: 'Hi!',
        conversation_starters: ['Start here'],
        tags: ['alpha', 'beta'],
        variables: [{ name: 'v1', value: 'x' }, { name: '', value: '' }],
        meta: { step_limit: 12 },
      },
    });
    expect(tagValue).toEqual([
      { id: 'new:alpha', name: 'alpha', data: null },
      { id: 'new:beta', name: 'beta', data: null },
    ]);
  });

  it('falls back to empty name/description while the application read has not resolved, and defaults absent fields', async () => {
    server.use(
      getGetApplicationVersionDetailMockHandler({ id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' }),
      getGetApplicationMockHandler(() => new Promise(() => {})),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );

    await waitFor(() => {
      const { values } = panelProps(result.current.renderConfigurationPanels());
      expect(values.version_details['id']).toBe(g(10));
    });
    const { values, tagValue } = panelProps(result.current.renderConfigurationPanels());
    expect(values.name).toBe('');
    expect(values.description).toBe('');
    expect(values.version_details).toEqual({
      id: g(10),
      instructions: '',
      welcome_message: '',
      conversation_starters: [],
      tags: [],
      variables: [],
      meta: { step_limit: undefined },
    });
    expect(tagValue).toEqual([]);
  });

  it('treats a non-array tags/variables/conversation_starters/meta as empty', async () => {
    server.use(
      getGetApplicationVersionDetailMockHandler({
        id: g(10),
        application_id: '00000001-0000-4000-8001-000000000000',
        name: 'latest',
        status: 'draft',
        tags: 'not-an-array' as unknown as ApplicationVersionDetail['tags'],
        variables: 'not-an-array' as unknown as ApplicationVersionDetail['variables'],
        conversation_starters: 'not-an-array' as unknown as ApplicationVersionDetail['conversation_starters'],
        meta: 'not-an-object' as unknown as ApplicationVersionDetail['meta'],
      }),
      getGetApplicationMockHandler({ id: g(1), name: '', description: '', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );

    await waitFor(() => {
      const { values } = panelProps(result.current.renderConfigurationPanels());
      expect(values.version_details['id']).toBe(g(10));
    });
    const { values } = panelProps(result.current.renderConfigurationPanels());
    expect(values.version_details).toEqual({
      id: g(10),
      instructions: '',
      welcome_message: '',
      conversation_starters: [],
      tags: [],
      variables: [],
      meta: { step_limit: undefined },
    });
  });
});

describe('useChatPipelineConfig — onFieldChange', () => {
  async function seeded() {
    server.use(
      getGetApplicationVersionDetailMockHandler({ id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' }),
      getGetApplicationMockHandler({ id: g(1), name: 'App', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('App'));
    return result;
  }

  it('updates name', async () => {
    const result = await seeded();
    act(() => panelProps(result.current.renderConfigurationPanels()).onFieldChange('name', 'New name'));
    expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('New name');
  });

  it('drops a non-string value for name (stores empty string)', async () => {
    const result = await seeded();
    act(() => panelProps(result.current.renderConfigurationPanels()).onFieldChange('name', 123));
    expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('');
  });

  it('updates description', async () => {
    const result = await seeded();
    act(() => panelProps(result.current.renderConfigurationPanels()).onFieldChange('description', 'New desc'));
    expect(panelProps(result.current.renderConfigurationPanels()).values.description).toBe('New desc');
  });

  it('drops a non-string value for description', async () => {
    const result = await seeded();
    act(() => panelProps(result.current.renderConfigurationPanels()).onFieldChange('description', null));
    expect(panelProps(result.current.renderConfigurationPanels()).values.description).toBe('');
  });

  it('updates a version_details.* key', async () => {
    const result = await seeded();
    act(() => panelProps(result.current.renderConfigurationPanels()).onFieldChange('version_details.welcome_message', 'Hello'));
    expect(panelProps(result.current.renderConfigurationPanels()).values.version_details['welcome_message']).toBe('Hello');
  });

  it('drops a nested version_details.*.* path', async () => {
    const result = await seeded();
    const before = panelProps(result.current.renderConfigurationPanels()).values.version_details;
    act(() => panelProps(result.current.renderConfigurationPanels()).onFieldChange('version_details.meta.step_limit', 99));
    expect(panelProps(result.current.renderConfigurationPanels()).values.version_details).toEqual(before);
  });

  it('drops an unrecognised top-level path entirely', async () => {
    const result = await seeded();
    const before = panelProps(result.current.renderConfigurationPanels()).values;
    act(() => panelProps(result.current.renderConfigurationPanels()).onFieldChange('unknown_field', 'x'));
    expect(panelProps(result.current.renderConfigurationPanels()).values).toEqual(before);
  });
});

describe('useChatPipelineConfig — onTagsChange', () => {
  it('rebuilds version_details.tags from the tag editor value, dropping blank names', async () => {
    server.use(
      getGetApplicationVersionDetailMockHandler({ id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' }),
      getGetApplicationMockHandler({ id: g(1), name: 'App', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('App'));

    act(() =>
      panelProps(result.current.renderConfigurationPanels()).onTagsChange([{ name: 'one' }, { name: '  ' }, { name: 'two' }]),
    );

    const { tagValue, values } = panelProps(result.current.renderConfigurationPanels());
    expect(values.version_details['tags']).toEqual(['one', 'two']);
    expect(tagValue).toEqual([
      { id: 'new:one', name: 'one', data: null },
      { id: 'new:two', name: 'two', data: null },
    ]);
  });
});

describe('useChatPipelineConfig — isConfigurationDirty', () => {
  /*
   * `PipelineEditor.tsx`'s own `isDirty`/`isYamlDirty` never observe an edit
   * made through THIS hook's Configuration-tab fields (neither is threaded
   * into `PipelineEditorBody`'s `activeTab === 0` branch) — this hook's own
   * `isConfigurationDirty` is the only signal that reaches
   * `PipelineEditorProps.isConfigurationDirty` and, through it, the Save
   * button's `!isDirty` gate (`elitea_issues #2223/#2664`). Without it, a
   * Configuration-only edit in the chat-embedded editor left Save
   * permanently disabled.
   */
  it('starts false once the draft has been seeded from the server', async () => {
    server.use(
      getGetApplicationVersionDetailMockHandler({ id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' }),
      getGetApplicationMockHandler({ id: g(1), name: 'App', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('App'));
    expect(result.current.isConfigurationDirty).toBe(false);
  });

  it('turns true after onFieldChange', async () => {
    server.use(
      getGetApplicationVersionDetailMockHandler({ id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' }),
      getGetApplicationMockHandler({ id: g(1), name: 'App', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('App'));

    act(() => panelProps(result.current.renderConfigurationPanels()).onFieldChange('version_details.welcome_message', 'Hello'));

    expect(result.current.isConfigurationDirty).toBe(true);
  });

  it('turns true after onTagsChange', async () => {
    server.use(
      getGetApplicationVersionDetailMockHandler({ id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' }),
      getGetApplicationMockHandler({ id: g(1), name: 'App', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('App'));

    act(() => panelProps(result.current.renderConfigurationPanels()).onTagsChange([{ name: 'one' }]));

    expect(result.current.isConfigurationDirty).toBe(true);
  });

  it('resets to false once a real save resolves (the refetch reseeds the draft)', async () => {
    // `getGetApplicationVersionDetailMockHandler` is also what the post-save
    // `refetch()` re-reads: it must echo the SAVED value, not the ORIGINAL
    // one, or TanStack Query's structural sharing treats the refetch as
    // "nothing changed" (deep-equal to the last-read data) and reuses the
    // OLD `data` reference — the seed effect never re-fires and this test
    // would pass for the wrong reason (an accidental reference change) or
    // fail for a testing artefact, not the real product behaviour.
    let saved = false;
    server.use(
      getGetApplicationVersionDetailMockHandler(() => ({
        id: g(10),
        application_id: '00000001-0000-4000-8001-000000000000',
        name: 'latest',
        status: 'draft',
        welcome_message: saved ? 'Hello' : '',
      })),
      getGetApplicationMockHandler({ id: g(1), name: 'App', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
      getUpdateApplicationVersionMockHandler(() => {
        saved = true;
        return { id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' };
      }),
      getEditApplicationMockHandler(() => ({ id: g(1), name: 'App', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z' })),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('App'));

    act(() => panelProps(result.current.renderConfigurationPanels()).onFieldChange('version_details.welcome_message', 'Hello'));
    expect(result.current.isConfigurationDirty).toBe(true);

    const onSuccess = vi.fn<(saved: unknown) => void>();
    await act(async () => {
      result.current.onSaveVersion?.(onSuccess);
      await waitFor(() => expect(onSuccess).toHaveBeenCalledTimes(1));
    });

    await waitFor(() => expect(result.current.isConfigurationDirty).toBe(false));
  });
});

describe('useChatPipelineConfig — onSaveVersion', () => {
  it('saves the draft, refetches, and reports success only after a real save', async () => {
    let updateCalls = 0;
    let editCalls = 0;
    server.use(
      getGetApplicationVersionDetailMockHandler(() => {
        return { id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' };
      }),
      getGetApplicationMockHandler({ id: g(1), name: 'App', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
      getUpdateApplicationVersionMockHandler(() => {
        updateCalls += 1;
        return { id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' };
      }),
      getEditApplicationMockHandler(() => {
        editCalls += 1;
        return { id: g(1), name: 'Saved name', description: 'Saved desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z' };
      }),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('App'));

    const onSuccess = vi.fn<(saved: unknown) => void>();
    await act(async () => {
      result.current.onSaveVersion?.(onSuccess);
      await waitFor(() => expect(onSuccess).toHaveBeenCalledTimes(1));
    });

    expect(updateCalls).toBe(1);
    expect(editCalls).toBe(1);
    const saved = onSuccess.mock.calls[0]?.[0] as { readonly versionDetail?: unknown } | undefined;
    expect(saved?.versionDetail).toBeDefined();
  });

  it('refreshes the conversation participants after a save so a rename reaches the rail', async () => {
    const invalidate = vi.spyOn(QueryClient.prototype, 'invalidateQueries');
    server.use(
      getGetApplicationVersionDetailMockHandler({ id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' }),
      getGetApplicationMockHandler({ id: g(1), name: 'App', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
      getUpdateApplicationVersionMockHandler({ id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' }),
      getEditApplicationMockHandler({ id: g(1), name: 'Renamed', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z' }),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('App'));
    const onSuccess = vi.fn<(saved: unknown) => void>();
    await act(async () => {
      result.current.onSaveVersion?.(onSuccess);
      await waitFor(() => expect(onSuccess).toHaveBeenCalledTimes(1));
    });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['conversation', 'details'] });
  });

  it('sends toVersionBody defaults (empty strings/arrays, step_limit 25) for a bare draft', async () => {
    const seenBodies: unknown[] = [];
    server.use(
      getGetApplicationVersionDetailMockHandler({ id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' }),
      getGetApplicationMockHandler({ id: g(1), name: '', description: '', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
      http.put('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', async ({ request }) => {
        seenBodies.push(await request.json());
        return HttpResponse.json({ id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' }, { status: 201 });
      }),
      getEditApplicationMockHandler({ id: g(1), name: '', description: '', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z' }),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.version_details['id']).toBe('00000010-0000-4000-8001-000000000000'));

    await act(async () => {
      result.current.onSaveVersion?.(() => {});
      await waitFor(() => expect(seenBodies.length).toBe(1));
    });

    expect(seenBodies[0]).toMatchObject({
      name: 'latest',
      instructions: '',
      welcome_message: '',
      conversation_starters: [],
      variables: [],
      tags: [],
      meta: { step_limit: 25 },
    });
  });

  it('does nothing when the ids cannot be resolved (guarded no-op)', () => {
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: 'nope', project_id: '00000007-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    expect(result.current.onSaveVersion).toBeUndefined();
  });

  it('does not report success (and does not refetch) when the save fails', async () => {
    let versionGetCalls = 0;
    server.use(
      getGetApplicationVersionDetailMockHandler(() => {
        versionGetCalls += 1;
        return { id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft' };
      }),
      getGetApplicationMockHandler({ id: g(1), name: 'App', description: 'Desc', icon: '', owner_id: 'u1', created_at: '2026-01-01T00:00:00Z', versions: [] }),
      http.put('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', () => HttpResponse.json({ error: 'boom' }, { status: 500 })),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('App'));
    const callsBeforeSave = versionGetCalls;

    const onSuccess = vi.fn();
    await act(async () => {
      result.current.onSaveVersion?.(onSuccess);
      // Give the failed save's promise chain a turn to settle.
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(onSuccess).not.toHaveBeenCalled();
    // No refetch means no extra GET beyond the initial seed read.
    expect(versionGetCalls).toBe(callsBeforeSave);
  });
});

/**
 * Issue 3962: the beside-chat editor reads and saves the entity in ITS project (`entity_meta.project_id`, a number in
 * real data). Ids are per project: under the selected project the same id names another agent, which was shown and
 * could be saved over. The selected project is no longer an input at all.
 */
/** The banner the form shows above or instead of its fields, if any. */
function noticeOf(config: ReturnType<typeof useChatPipelineConfig>): { readonly variant: string; readonly message: string } | undefined {
  const element = config.renderConfigurationPanels() as { readonly information?: ReactElement<{ readonly message?: string; readonly variant?: string }> };
  const first = element.information;
  if (first?.props.message !== undefined) return { variant: first.props.variant ?? '', message: first.props.message };
  const children = (first?.props as { readonly children?: readonly ReactElement<{ readonly message?: string; readonly variant?: string }>[] } | undefined)?.children;
  const banner = children?.[0]?.props;
  return banner?.message === undefined ? undefined : { variant: banner.variant ?? '', message: banner.message };
}

describe('useChatPipelineConfig — the entity\'s own project', () => {
  const stored = { id: g(10), application_id: '00000001-0000-4000-8001-000000000000', name: 'latest', status: 'draft', instructions: 'Do it' };
  const app = { id: g(1), name: 'Team agent', description: 'd', icon: '', owner_id: 'u', created_at: '2026-01-01T00:00:00Z', versions: [] };

  function track(): { paths: string[]; writes: string[] } {
    const seen = { paths: [] as string[], writes: [] as string[] };
    server.use(
      http.get('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', ({ request }) => {
        seen.paths.push(new URL(request.url).pathname);
        return HttpResponse.json(stored);
      }),
      http.get('*/elitea_core/application/prompt_lib/:projectId/:applicationId', ({ request }) => {
        seen.paths.push(new URL(request.url).pathname);
        return HttpResponse.json(app);
      }),
      http.put('*/elitea_core/:kind/prompt_lib/:projectId/:applicationId/*', ({ request }) => {
        seen.writes.push(new URL(request.url).pathname);
        return HttpResponse.json(stored);
      }),
      http.put('*/elitea_core/application/prompt_lib/:projectId/:applicationId', ({ request }) => {
        seen.writes.push(new URL(request.url).pathname);
        return HttpResponse.json(app);
      }),
    );
    return seen;
  }

  it('reads and saves in the project the agent lives in', async () => {
    const seen = track();
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000005-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true, entityType: 'application' }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('Team agent'));
    expect(seen.paths.every((path) => path.includes(`/prompt_lib/${g(5)}/${g(1)}`))).toBe(true);
    await act(async () => {
      result.current.onSaveVersion?.(() => {});
      await waitFor(() => expect(seen.writes.length).toBeGreaterThan(0));
    });
    expect(seen.writes.every((path) => path.includes(`/prompt_lib/${g(5)}/${g(1)}`))).toBe(true);
  });

  it('reads a public agent through the public route, never the project-scoped one, and offers no save for it', async () => {
    const seen = track();
    let scopedCalls = 0;
    server.use(
      // The scoped read is refused for a person who is not a member of the public project.
      http.get('*/elitea_core/version/prompt_lib/00000001-0000-4000-8001-000000000000/:applicationId/:versionId', () => {
        scopedCalls += 1;
        return HttpResponse.json({ error: 'insufficient permissions' }, { status: 403 });
      }),
      http.get('*/elitea_core/application/prompt_lib/00000001-0000-4000-8001-000000000000/:applicationId', () => {
        scopedCalls += 1;
        return HttpResponse.json({ error: 'insufficient permissions' }, { status: 403 });
      }),
      // The real shape of the public route (`publicApplicationDetail`): the agent with its newest published version.
      http.get('*/elitea_core/public_application/prompt_lib/:applicationId', ({ request }) => {
        seen.paths.push(new URL(request.url).pathname);
        return HttpResponse.json({ id: g(1), name: 'Catalogue agent', description: 'Public', version_details: { ...stored, id: g(12), name: '1.0', status: 'published', instructions: 'Published text' } });
      }),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000001-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true, entityType: 'application' }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('Catalogue agent'));
    expect(panelProps(result.current.renderConfigurationPanels()).values.version_details['instructions']).toBe('Published text');
    expect(seen.paths).toEqual(['/api/v2/elitea_core/public_application/prompt_lib/00000001-0000-4000-8001-000000000000']);
    expect(scopedCalls).toBe(0);
    expect(result.current.onSaveVersion).toBeUndefined();
    expect(noticeOf(result.current)?.message).toMatch(/read-only/);
  });

  it('shows the error of a refused or failed read instead of an empty form', async () => {
    server.use(
      http.get('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', () => HttpResponse.json({ error: 'insufficient permissions' }, { status: 403 })),
      http.get('*/elitea_core/application/prompt_lib/:projectId/:applicationId', () => HttpResponse.json({ error: 'insufficient permissions' }, { status: 403 })),
    );
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000005-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true, entityType: 'application' }),
      { wrapper },
    );
    await waitFor(() => expect(noticeOf(result.current)?.variant).toBe('error'));
    expect(noticeOf(result.current)?.message).toMatch(/could not be loaded/);
  });

  it('shows the error of a failed public read, too', async () => {
    server.use(http.get('*/elitea_core/public_application/prompt_lib/:applicationId', () => HttpResponse.json({ error: 'application not found' }, { status: 404 })));
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000001-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true, entityType: 'application' }),
      { wrapper },
    );
    await waitFor(() => expect(noticeOf(result.current)?.variant).toBe('error'));
  });

  it('offers no save, with the reason, to a person without update in the entity\'s project', async () => {
    const seen = track();
    server.use(http.get('*/auth/permissions/prompt_lib/:projectId', () => HttpResponse.json([{ name: 'models.applications.application.details', enabled: true }])));
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000005-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true, entityType: 'application' }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('Team agent'));
    expect(seen.paths.every((path) => path.includes(`/prompt_lib/${g(5)}/${g(1)}`))).toBe(true);
    expect(result.current.onSaveVersion).toBeUndefined();
    expect(noticeOf(result.current)?.message).toMatch(/may not change/);
  });

  it('reads nothing for a participant that names no project and no conversation project is given', async () => {
    const seen = track();
    renderHook(() => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true }), { wrapper });
    await new Promise((resolve) => setTimeout(resolve, 150));
    expect(seen.paths).toEqual([]);
  });

  it.each([
    ['names no project', {}],
    ['names a project that is not a GUID', { project_id: 'prompt_lib' }],
    ['names a project by its old number', { project_id: '7' }],
  ])('a participant that %s is read in the conversation\'s own project, as the server reads it', async (_label, meta) => {
    const seen = track();
    const { result } = renderHook(
      () => useChatPipelineConfig({ conversationProjectId: '00000007-0000-4000-8001-000000000000', participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', ...meta }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true, entityType: 'application' }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('Team agent'));
    expect(seen.paths.every((path) => path.includes(`/prompt_lib/${g(7)}/${g(1)}`))).toBe(true);
    await waitFor(() => expect(result.current.onSaveVersion).toBeDefined());
  });

  it('still lets people edit their own agents when the server names no public project', async () => {
    server.use(http.get('*/elitea_core/platform_settings/prompt_lib', () => HttpResponse.json({ error: 'down' }, { status: 500 })));
    const seen = track();
    const { result } = renderHook(
      () => useChatPipelineConfig({ participant: { entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: '00000005-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000' } }, enabled: true, entityType: 'application' }),
      { wrapper },
    );
    await waitFor(() => expect(panelProps(result.current.renderConfigurationPanels()).values.name).toBe('Team agent'));
    expect(seen.paths.every((path) => path.includes(`/prompt_lib/${g(5)}/${g(1)}`))).toBe(true);
    await waitFor(() => expect(result.current.onSaveVersion).toBeDefined());
  });
});
