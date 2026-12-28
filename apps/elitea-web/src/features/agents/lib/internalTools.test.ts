import { describe, expect, it, vi } from 'vitest';

import * as isMcpVisibleModule from '../api/useIsMcpVisible';
import * as selectedProjectIdModule from '../api/useSelectedProjectId';
import * as toolkitTypeSchemasModule from '../api/useToolkitTypeSchemas';
import * as runtimeCapabilitiesModule from '@/shared/api/runtimeCapabilities';

import { INTERNAL_TOOLS_LIST, INTERNAL_TOOL_ICONS, useAvailableInternalTools } from './internalTools';
import { renderHookWithProviders } from '../__tests__/testUtils';

describe('INTERNAL_TOOLS_LIST / INTERNAL_TOOL_ICONS', () => {
  it('every entry has a resolvable icon component', () => {
    for (const tool of INTERNAL_TOOLS_LIST) {
      expect(INTERNAL_TOOL_ICONS[tool.icon]).toBeDefined();
    }
  });

  it('includes the attachments tool, flagged agent-only', () => {
    const attachments = INTERNAL_TOOLS_LIST.find((tool) => tool.name === 'attachments');
    expect(attachments?.agentOnly).toBe(true);
  });

  it('includes image_generation with no toolkit gate (#1969)', () => {
    const imageGeneration = INTERNAL_TOOLS_LIST.find((tool) => tool.name === 'image_generation');
    expect(imageGeneration).toBeDefined();
    expect(imageGeneration).not.toHaveProperty('requiredToolkitType');
  });

  it('exposes a single unified internal_mcp builder toggle and omits separate legacy builder toggles', () => {
    const internalMcp = INTERNAL_TOOLS_LIST.find((tool) => tool.name === 'internal_mcp');
    const skills = INTERNAL_TOOLS_LIST.find((tool) => tool.name === 'skills_builder');
    const projectContext = INTERNAL_TOOLS_LIST.find((tool) => tool.name === 'project_context_builder');

    expect(internalMcp).toBeDefined();
    expect(internalMcp?.infoTooltip.text).toContain('skills, and project context');
    // Issue 4335: there is no switch of its own, so the module's text says where the Project Context builder is.
    expect(internalMcp?.infoTooltip.text).toContain('Project Context builder');
    expect(internalMcp?.agentOnly).toBeUndefined();
    expect(skills).toBeUndefined();
    expect(projectContext).toBeUndefined();
  });
});

describe('useAvailableInternalTools', () => {
  it('excludes agent-only tools when includeAgentOnly is not set', () => {
    vi.spyOn(selectedProjectIdModule, 'useSelectedProjectId').mockReturnValue('proj-1');
    vi.spyOn(toolkitTypeSchemasModule, 'useToolkitTypeSchemas').mockReturnValue({
      toolkitTypeSchemas: {},
      isFetching: false,
      isError: false,
      error: undefined,
    });
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);

    const { result } = renderHookWithProviders(() => useAvailableInternalTools());
    expect(result.current.some((tool) => tool.name === 'attachments')).toBe(false);
    vi.restoreAllMocks();
  });

  it('includes agent-only tools when includeAgentOnly is set', () => {
    vi.spyOn(selectedProjectIdModule, 'useSelectedProjectId').mockReturnValue('proj-1');
    vi.spyOn(toolkitTypeSchemasModule, 'useToolkitTypeSchemas').mockReturnValue({
      toolkitTypeSchemas: {},
      isFetching: false,
      isError: false,
      error: undefined,
    });
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);

    const { result } = renderHookWithProviders(() => useAvailableInternalTools({ includeAgentOnly: true }));
    expect(result.current.some((tool) => tool.name === 'attachments')).toBe(true);
    vi.restoreAllMocks();
  });

  it('excludes internal_mcp when MCP is not visible', () => {
    vi.spyOn(selectedProjectIdModule, 'useSelectedProjectId').mockReturnValue('proj-1');
    vi.spyOn(toolkitTypeSchemasModule, 'useToolkitTypeSchemas').mockReturnValue({
      toolkitTypeSchemas: {},
      isFetching: false,
      isError: false,
      error: undefined,
    });
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(false);

    const { result } = renderHookWithProviders(() => useAvailableInternalTools({ includeAgentOnly: true }));
    expect(result.current.some((tool) => tool.name === 'internal_mcp')).toBe(false);
    vi.restoreAllMocks();
  });

  // Issue 2117 (owner decision): one name everywhere. The chat module list called internal_mcp "MCP Tools" while
  // Settings > General calls the same capability "Agent & Pipeline Builder".
  it('names internal_mcp "Agent & Pipeline Builder", as the Settings switch does', () => {
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);
    vi.spyOn(runtimeCapabilitiesModule, 'useRuntimeCapabilities').mockReturnValue(undefined);

    const { result } = renderHookWithProviders(() => useAvailableInternalTools());
    expect(result.current.find((entry) => entry.name === 'internal_mcp')?.title).toBe('Agent & Pipeline Builder');
    expect(INTERNAL_TOOLS_LIST.find((tool) => tool.name === 'internal_mcp')?.title).toBe('Agent & Pipeline Builder');
    vi.restoreAllMocks();
  });

  it('shows image_generation enabled when the deployment reports an image model (#1969)', () => {
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);
    vi.spyOn(runtimeCapabilitiesModule, 'useRuntimeCapabilities').mockReturnValue({
      worker: 'rust',
      internal_tools: { image_generation: true },
      hidden_toolkit_types: [],
    });

    const { result } = renderHookWithProviders(() => useAvailableInternalTools());
    const tool = result.current.find((entry) => entry.name === 'image_generation');
    expect(tool?.available).toBe(true);
    expect(tool?.unavailableReason).toBeUndefined();
    vi.restoreAllMocks();
  });

  it('shows image_generation disabled, with the reason, when no image model is configured (#1969)', () => {
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);
    vi.spyOn(runtimeCapabilitiesModule, 'useRuntimeCapabilities').mockReturnValue({
      worker: 'rust',
      internal_tools: { image_generation: false },
      hidden_toolkit_types: [],
    });

    const { result } = renderHookWithProviders(() => useAvailableInternalTools());
    const tool = result.current.find((entry) => entry.name === 'image_generation');
    expect(tool).toBeDefined();
    expect(tool?.available).toBe(false);
    expect(tool?.unavailableReason).toBe('No image model is configured for this deployment');
    vi.restoreAllMocks();
  });

  it('shows image_generation disabled while the capabilities query is pending or failed (#1969)', () => {
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);
    vi.spyOn(runtimeCapabilitiesModule, 'useRuntimeCapabilities').mockReturnValue(undefined);

    const { result } = renderHookWithProviders(() => useAvailableInternalTools());
    const tool = result.current.find((entry) => entry.name === 'image_generation');
    expect(tool?.available).toBe(false);
    expect(tool?.unavailableReason).toBe('Image generation availability could not be checked');
    // Every other tool keeps the "never disable on missing data" rule.
    expect(result.current.find((entry) => entry.name === 'planner')?.available).toBe(true);
    vi.restoreAllMocks();
  });

  it('shows pyodide enabled when the deployment has a code sandbox', () => {
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);
    vi.spyOn(runtimeCapabilitiesModule, 'useRuntimeCapabilities').mockReturnValue({
      worker: 'rust',
      internal_tools: { pyodide: true },
      hidden_toolkit_types: [],
    });

    const { result } = renderHookWithProviders(() => useAvailableInternalTools());
    const tool = result.current.find((entry) => entry.name === 'pyodide');
    expect(tool?.available).toBe(true);
    expect(tool?.unavailableReason).toBeUndefined();
    vi.restoreAllMocks();
  });

  it('shows pyodide disabled, naming the missing code sandbox, when the deployment has none', () => {
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);
    vi.spyOn(runtimeCapabilitiesModule, 'useRuntimeCapabilities').mockReturnValue({
      worker: 'rust',
      internal_tools: { pyodide: false },
      hidden_toolkit_types: [],
    });

    const { result } = renderHookWithProviders(() => useAvailableInternalTools());
    const tool = result.current.find((entry) => entry.name === 'pyodide');
    expect(tool?.available).toBe(false);
    expect(tool?.unavailableReason).toBe('No code sandbox is configured for this deployment');
    vi.restoreAllMocks();
  });

  it('shows image_generation disabled when the deployment does not name it (#1969)', () => {
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);
    vi.spyOn(runtimeCapabilitiesModule, 'useRuntimeCapabilities').mockReturnValue({
      worker: 'rust',
      internal_tools: {},
      hidden_toolkit_types: [],
    });

    const { result } = renderHookWithProviders(() => useAvailableInternalTools());
    expect(result.current.find((entry) => entry.name === 'image_generation')?.available).toBe(false);
    vi.restoreAllMocks();
  });

  // Issue 3425: the Swarm Mode switch could be turned on before the capabilities answer arrived,
  // although no worker of this platform runs it, and the run then skipped it.
  it('shows swarm disabled while the capabilities query is pending or failed (issue 3425)', () => {
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);
    vi.spyOn(runtimeCapabilitiesModule, 'useRuntimeCapabilities').mockReturnValue(undefined);

    const { result } = renderHookWithProviders(() => useAvailableInternalTools());
    const tool = result.current.find((entry) => entry.name === 'swarm');
    expect(tool?.available).toBe(false);
    expect(tool?.unavailableReason).toBe('Not available on this worker');
    vi.restoreAllMocks();
  });

  it('offers swarm only when the deployment says its worker runs it (issue 3425)', () => {
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);
    vi.spyOn(runtimeCapabilitiesModule, 'useRuntimeCapabilities').mockReturnValue({
      worker: '',
      internal_tools: { swarm: true },
      hidden_toolkit_types: [],
    });

    const { result } = renderHookWithProviders(() => useAvailableInternalTools());
    expect(result.current.find((entry) => entry.name === 'swarm')?.available).toBe(true);
    vi.restoreAllMocks();
  });

  it('keeps the worker reason for the other tools the worker skips', () => {
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);
    vi.spyOn(runtimeCapabilitiesModule, 'useRuntimeCapabilities').mockReturnValue({
      worker: 'rust',
      internal_tools: { swarm: false },
      hidden_toolkit_types: [],
    });

    const { result } = renderHookWithProviders(() => useAvailableInternalTools());
    expect(result.current.find((entry) => entry.name === 'swarm')?.unavailableReason).toBe(
      'Not available on the Rust worker',
    );
    vi.restoreAllMocks();
  });

  // Issue 4233: an image model added only to a project turns the module on for that project; the answer is
  // asked about the project, not only about the deployment.
  it('asks the capabilities about the project it is given, and the deployment when it is given none', () => {
    vi.spyOn(isMcpVisibleModule, 'useIsMcpVisible').mockReturnValue(true);
    const capabilities = vi.spyOn(runtimeCapabilitiesModule, 'useRuntimeCapabilities').mockReturnValue(undefined);

    renderHookWithProviders(() => useAvailableInternalTools({ projectId: '00000042-0000-4000-8001-000000000000' }));
    expect(capabilities).toHaveBeenLastCalledWith('00000042-0000-4000-8001-000000000000');
    renderHookWithProviders(() => useAvailableInternalTools());
    expect(capabilities).toHaveBeenLastCalledWith(undefined);
    vi.restoreAllMocks();
  });
});
