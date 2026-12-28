import { useMemo } from 'react';

import { useRuntimeCapabilities } from '@/shared/api/runtimeCapabilities';

import { useToolkitTypeSchemas } from '../../api/useToolkitTypeSchemas';
import { keepReadyBudget, keepReadyOverflow, toolkitKeepReadySize } from '../keepReady';
import type { AgentToolAssociation } from '../types';
import type { ModuleKeepReadyState } from '../../ui/ModuleKeepReady';

/** What the page knows about one toolkit's Keep ready: its estimate and whether it does not fit the model. */
export interface ToolkitKeepReadyView {
  /** The server's size; `undefined` when it has none for the toolkit or for a tool the agent uses. */
  readonly tokens: number | undefined;
  readonly doesNotFit: boolean;
  /** An entry before this one has no size, so the page cannot say that this one fits. */
  readonly fitUnknown: boolean;
}

interface KeepReadyInput {
  readonly modules: readonly string[];
  readonly onModulesChange: (next: readonly string[]) => void;
  /** The input the model of this agent can read; absent when the model is not known (no warning then). */
  readonly windowTokens: number | undefined;
}

export interface KeepReadyPlanInput {
  readonly projectId: string | undefined;
  readonly tools: readonly AgentToolAssociation[];
  /** Absent: Keep ready is not offered on this page, and the plan is empty. */
  readonly keepReady: KeepReadyInput | undefined;
}

export interface KeepReadyPlan {
  /** Absent when Keep ready is not offered. */
  readonly modules: ModuleKeepReadyState | undefined;
  /** Per toolkit row index; absent when Keep ready is not offered. */
  readonly toolkit: (index: number) => ToolkitKeepReadyView | undefined;
}

const NO_MODULES: readonly string[] = [];
const NO_TOKENS: Readonly<Record<string, number>> = {};
const NOT_OFFERED: KeepReadyPlan = { modules: undefined, toolkit: () => undefined };

/**
 * The agent page's Keep ready numbers (ADR-0073). Every token number is the
 * server's; this adds them up in the order the worker keeps things ready
 * (toolkits in page order, then modules) against the share of the model's
 * input, so the page warns about the same entries the worker leaves out.
 */
export function useKeepReadyPlan({ projectId, tools, keepReady }: KeepReadyPlanInput): KeepReadyPlan {
  const { toolkitTypeSchemas } = useToolkitTypeSchemas(projectId);
  const capabilities = useRuntimeCapabilities();
  const moduleTokens = capabilities?.internal_tool_tokens ?? NO_TOKENS;
  const modules = keepReady?.modules ?? NO_MODULES;
  const onModulesChange = keepReady?.onModulesChange;
  const windowTokens = keepReady?.windowTokens;

  return useMemo(() => {
    if (onModulesChange === undefined) return NOT_OFFERED;
    const toolkitTokens = tools.map((tool) => {
      const size = toolkitKeepReadySize(toolkitTypeSchemas, tool.type, tool.settings?.selected_tools);
      return size.unknown ? undefined : size.tokens;
    });
    const kept = [
      ...tools.flatMap((tool, index) => (tool.keep_ready === true ? [{ key: `tool:${index}`, tokens: toolkitTokens[index] }] : [])),
      ...modules.map((name) => ({ key: `module:${name}`, tokens: moduleTokens[name] })),
    ];
    const { overflow, uncertain } = keepReadyOverflow(kept, keepReadyBudget(windowTokens));
    const doNotFit = new Set(modules.filter((name) => overflow.has(`module:${name}`)));
    const fitUnknown = new Set(modules.filter((name) => uncertain.has(`module:${name}`)));
    return {
      modules: { modules, onChange: onModulesChange, tokens: moduleTokens, doNotFit, fitUnknown },
      toolkit: (index: number) => ({
        tokens: toolkitTokens[index],
        doesNotFit: overflow.has(`tool:${index}`),
        fitUnknown: uncertain.has(`tool:${index}`),
      }),
    };
  }, [tools, modules, onModulesChange, toolkitTypeSchemas, moduleTokens, windowTokens]);
}
