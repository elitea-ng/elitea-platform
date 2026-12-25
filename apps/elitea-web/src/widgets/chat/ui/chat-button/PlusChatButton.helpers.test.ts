import { describe, expect, it, vi } from 'vitest';

import { resolveActiveSubmenuView } from './PlusChatButton.helpers';

const baseParams = () => ({
  participants: undefined,
  entities: undefined,
  availableTools: [],
  enabledToolNames: undefined,
  onSelect: vi.fn(),
  onToggle: vi.fn(),
  onCreate: { agents: vi.fn(), pipelines: vi.fn(), toolkits: vi.fn(), mcps: vi.fn() },
});

describe('resolveActiveSubmenuView', () => {
  it('returns empty items and no createConfig when submenu is null', () => {
    const result = resolveActiveSubmenuView(null, baseParams());
    expect(result.items).toEqual([]);
    expect(result.createConfig).toBeUndefined();
  });

  it('builds agent submenu items from participants', () => {
    const onSelect = vi.fn();
    const result = resolveActiveSubmenuView('agents', {
      ...baseParams(),
      participants: [{ id: 'a1', name: 'Bot' }, { id: 'a2', name: 'Helper' }],
      onSelect,
    });
    expect(result.items).toHaveLength(2);
    expect(result.items[0]!.label).toBe('Bot');
    expect(result.items[0]!.key).toBe('agent-a1');
    result.items[0]!.onClick?.();
    expect(onSelect).toHaveBeenCalledWith({ id: 'a1', name: 'Bot' });
  });

  it('prefers the available agent catalog over attached participants', () => {
    const result = resolveActiveSubmenuView('agents', {
      ...baseParams(),
      participants: [{ id: 'attached', name: 'Attached' }],
      entities: { agents: [{ id: 'available', name: 'Available' }] },
    });

    expect(result.items).toHaveLength(1);
    expect(result.items[0]!.label).toBe('Available');
  });

  it('builds pipeline submenu from entities.pipelines', () => {
    const result = resolveActiveSubmenuView('pipelines', {
      ...baseParams(),
      entities: { pipelines: [{ id: 'p1', name: 'MyPipeline' }] },
    });
    expect(result.items[0]!.label).toBe('MyPipeline');
    expect(result.items[0]!.key).toBe('pipeline-p1');
  });

  it('builds toolkit submenu from entities.toolkits', () => {
    const onToggle = vi.fn();
    const result = resolveActiveSubmenuView('toolkits', {
      ...baseParams(),
      entities: {
        toolkits: [{ id: 't1', name: 'ToolA' }],
        getParticipantMenuState: () => ({ checked: true, pending: true }),
      },
      onToggle,
    });
    expect(result.items[0]!.label).toBe('ToolA');
    expect(result.items[0]!.checked).toBe(true);
    expect(result.items[0]!.pending).toBe(true);
    result.items[0]!.onClick?.();
    expect(onToggle).toHaveBeenCalledWith({ id: 't1', name: 'ToolA' });
  });

  it('builds mcps submenu from entities.mcps', () => {
    const result = resolveActiveSubmenuView('mcps', {
      ...baseParams(),
      entities: { mcps: [{ id: 'm1', name: 'McpServer' }] },
    });
    expect(result.items[0]!.label).toBe('McpServer');
  });

  it('builds tools submenu with checked state', () => {
    const onConfig = vi.fn();
    const result = resolveActiveSubmenuView('tools', {
      ...baseParams(),
      availableTools: [{ name: 'search', title: 'Web Search' }, { name: 'code', title: 'Code Exec' }],
      enabledToolNames: ['search'],
      onInternalToolsConfigChange: onConfig,
    });
    expect(result.items).toHaveLength(2);
    expect(result.items[0]!.checked).toBe(true);
    expect(result.items[1]!.checked).toBe(false);
    result.items[1]!.onClick?.();
    expect(onConfig).toHaveBeenCalledWith({ key: 'code', value: true });
  });

  // Issue 3362: the row used to drop `available`, so Image creation could be switched on with no image model.
  it('shows a tool the deployment cannot run as off, disabled, with the reason, and not switchable', () => {
    const onConfig = vi.fn();
    const result = resolveActiveSubmenuView('tools', {
      ...baseParams(),
      availableTools: [
        { name: 'image_generation', title: 'Image creation', available: false, unavailableReason: 'No image model is configured for this deployment' },
        { name: 'planner', title: 'Planner', available: true },
      ],
      enabledToolNames: ['image_generation'],
      onInternalToolsConfigChange: onConfig,
    });
    const [image, planner] = result.items;
    expect(image).toEqual({
      key: 'image_generation',
      label: 'Image creation',
      checked: false,
      disabled: true,
      reason: 'No image model is configured for this deployment',
    });
    expect(image?.onClick).toBeUndefined();
    expect(planner?.disabled).toBeUndefined();
    planner?.onClick?.();
    expect(onConfig).toHaveBeenCalledWith({ key: 'planner', value: true });
  });

  // Issue 4335: the Project Context builder has no switch of its own; the builder module's row says it holds it.
  it('says on the Agent & Pipeline Builder row that it includes the Project Context builder', () => {
    const result = resolveActiveSubmenuView('tools', {
      ...baseParams(),
      availableTools: [{ name: 'internal_mcp', title: 'Agent & Pipeline Builder' }, { name: 'planner', title: 'Planner' }],
      enabledToolNames: [],
    });
    expect(result.items[0]?.secondary).toContain('Project Context builder');
    expect(result.items[1]?.secondary).toBeUndefined();
  });

  it('returns empty items for attachments submenu', () => {
    const result = resolveActiveSubmenuView('attachments', baseParams());
    expect(result.items).toEqual([]);
  });

  it('shows createConfig for creatable submenus', () => {
    for (const key of ['agents', 'pipelines', 'toolkits', 'mcps'] as const) {
      const result = resolveActiveSubmenuView(key, baseParams());
      expect(result.createConfig?.showCreateNew).toBe(true);
    }
  });

  it('does not show createConfig for non-creatable submenus', () => {
    expect(resolveActiveSubmenuView('tools', baseParams()).createConfig?.showCreateNew).toBe(false);
    expect(resolveActiveSubmenuView('attachments', baseParams()).createConfig?.showCreateNew).toBe(false);
  });

  it('uses fallback label when entity has no name', () => {
    const result = resolveActiveSubmenuView('agents', {
      ...baseParams(),
      participants: [{ id: 'x' }],
    });
    expect(result.items[0]!.label).toBe('Agent 1');
  });

  it('uses index as key fallback when entity has no id', () => {
    const result = resolveActiveSubmenuView('agents', {
      ...baseParams(),
      participants: [{ name: 'NoId' }],
    });
    expect(result.items[0]!.key).toBe('agent-0');
  });

  it('names the entity on the create row of each category (#6629)', () => {
    const labels = (['agents', 'pipelines', 'toolkits', 'mcps'] as const).map(
      (key) => resolveActiveSubmenuView(key, baseParams()).createConfig?.createLabel,
    );
    expect(labels).toEqual(['Create Agent', 'Create Pipeline', 'Create Toolkit', 'Create MCP']);
  });
  // #3982: a toolkit whose TYPE the agent worker cannot run arrives with the
  // type catalogue's reason. Not attached: disabled, so it cannot be attached.
  // Attached: the reason shows and the switch still takes it off.
  it('lists a toolkit the worker cannot run disabled with the reason, and still lets an attached one be removed', () => {
    const reason = "Agents, chats and pipelines can't use this toolkit yet.";
    const onToggle = vi.fn();
    const entities = {
      toolkits: [
        { id: '00000001-0000-4000-8001-000000000000', name: 'Docs wiki', type: 'wikis_query', unavailableReason: reason },
        { id: '00000002-0000-4000-8001-000000000000', name: 'Attached wiki', type: 'wikis_query', unavailableReason: reason },
        { id: '00000003-0000-4000-8001-000000000000', name: 'Repo', type: 'github' },
      ],
      getParticipantMenuState: (participant: unknown) => ({ checked: (participant as { id: string }).id === '00000002-0000-4000-8001-000000000000' }),
    };
    const { items } = resolveActiveSubmenuView('toolkits', { ...baseParams(), entities, onToggle });
    expect(items[0]).toMatchObject({ label: 'Docs wiki', disabled: true, reason, checked: false });
    expect(items[1]).toMatchObject({ label: 'Attached wiki', reason, checked: true });
    expect(items[1]!.disabled).toBeUndefined();
    expect(items[2]!.disabled).toBeUndefined();
    expect(items[2]!.reason).toBeUndefined();
  });
  it('does not offer a toolkit before the catalogue has answered, but keeps an attached one removable (#3982)', () => {
    const entities = {
      toolkits: [
        { id: '00000001-0000-4000-8001-000000000000', name: 'Docs wiki', type: 'wikis_query', availabilityPending: true },
        { id: '00000002-0000-4000-8001-000000000000', name: 'Attached wiki', type: 'wikis_query', availabilityPending: true },
      ],
      getParticipantMenuState: (participant: unknown) => ({ checked: (participant as { id: string }).id === '00000002-0000-4000-8001-000000000000' }),
    };
    const { items } = resolveActiveSubmenuView('toolkits', { ...baseParams(), entities });
    expect(items[0]).toMatchObject({ disabled: true, reason: 'Checking whether this toolkit can run…' });
    expect(items[1]!.disabled).toBeUndefined();
  });
});
