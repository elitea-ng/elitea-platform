import { useMemo } from 'react';

import { t } from '@/shared/i18n';
import { isInternalToolAvailable, useRuntimeCapabilities } from '@/shared/api/runtimeCapabilities';
import { AgentRobotIcon } from '@/shared/ui/icons/agent-robot-icon';
import { AttachIcon } from '@/shared/ui/icons/attach-icon';
import { CalendarIcon } from '@/shared/ui/icons/calendar-icon';
import { ChatbotIcon } from '@/shared/ui/icons/chatbot-icon';
import { ImageIcon } from '@/shared/ui/icons/image-icon';
import { McpIcon } from '@/shared/ui/icons/mcp-icon';
import { PieChartIcon } from '@/shared/ui/icons/pie-chart-icon';
import { PythonIcon } from '@/shared/ui/icons/python-icon';
import { SwarmIcon } from '@/shared/ui/icons/swarm-icon';
import type { SvgIconComponent } from '@/shared/ui/icons/svg-icon.types';
import { WebSearchIcon } from '@/shared/ui/icons/web-search-icon';

import { useIsMcpVisible } from '../api/useIsMcpVisible';
import { productName } from '@/shared/brand';
import type { ProjectId } from '@elitea/client-core/ids';

/**
 * Ported from `apps/elitea-ui/src/[fsd]/shared/lib/constants/
 * internalTools.constants.js`'s `INTERNAL_TOOLS_LIST` — field subset actually
 * read by this sub-unit's owned files (`ApplicationTools`,
 * `AgentInternalToolSwitch`): `name`, `title`, `icon`, `infoTooltip`,
 * `agentOnly` (the baseline's `requiredToolkitType` gate is gone, #1969). `toolkitNames` (used elsewhere in the
 * baseline for a toolkit<->internal-tool cross-reference outside this
 * sub-unit's scope) is dropped — not read by anything owned here.
 *
 * Icon names are mapped to this app's real `shared/ui/icons/*` ports
 * (unit S2) in `INTERNAL_TOOL_ICONS` below, replacing the baseline's
 * string-keyed `iconMap` indirection in `AgentInternalToolSwitch.jsx`.
 */
export interface InternalToolInfoTooltip {
  readonly text: string;
  readonly linkText?: string | undefined;
  readonly linkUrl?: string | undefined;
  readonly suffix?: string | undefined;
}

export interface InternalToolDescriptor {
  readonly name: string;
  /** The English title; `useAvailableInternalTools` hands out the reader's language where a tool has a key. */
  readonly title: string;
  readonly icon: string;
  readonly infoTooltip: InternalToolInfoTooltip;
  readonly agentOnly?: boolean;
}

/**
 * {@link InternalToolDescriptor} plus the CONFIGURED worker's real verdict on
 * it (#865, #866), computed dynamically from `GET
 * /elitea_core/runtime_capabilities` — it cannot be part of the static
 * `INTERNAL_TOOLS_LIST` below, which describes every deployment the same way.
 *
 * `available` defaults to `true` (see `isInternalToolAvailable`'s own doc
 * comment) for any tool this endpoint has not been taught to answer for yet.
 */
export interface AvailableInternalTool extends InternalToolDescriptor {
  readonly available: boolean;
  /** Set only when `available` is false — the switch's disabled tooltip reads this. */
  readonly unavailableReason?: string;
}

export const INTERNAL_TOOLS_LIST: readonly InternalToolDescriptor[] = [
  {
    name: 'attachments',
    title: 'Attachments',
    icon: 'AttachIcon',
    infoTooltip: {
      text: 'Enable file attachment capabilities for document upload, indexing, and search operations in conversations.',
    },
    agentOnly: true,
  },
  {
    name: 'image_generation',
    title: 'Image creation',
    icon: 'ImageIcon',
    // #1969: no toolkit gate. Whether the deployment has an image model is
    // `GET /elitea_core/runtime_capabilities`'s answer for this name, so the
    // switch renders disabled with a reason when it has none.
    infoTooltip: { text: 'Enable AI-powered image generation capabilities. Each image is billed.' },
  },
  {
    name: 'data_analysis',
    title: 'Data Analysis',
    icon: 'PieChartIcon',
    infoTooltip: {
      text: 'Enable data analysis capabilities using.',
      linkText: 'Pandas',
      linkUrl: 'https://pandas.pydata.org/docs/',
      suffix: '. Works with files from conversation attachments.',
    },
  },
  {
    // Issue 2117 (owner decision): one name everywhere ("Agent & Pipeline Builder"). Its per-user default for new chats
    // and agents is its row in Settings > General > Default Modules (#3716); the chat module list used to call it "MCP Tools".
    name: 'internal_mcp',
    title: 'Agent & Pipeline Builder',
    icon: 'McpIcon',
    infoTooltip: {
      text: `Enable unified ${productName()} MCP & Builder tools to search, inspect, propose, and manage agents, pipelines, toolkits, MCPs, skills, and project context directly from conversations. It includes the Skills builder and the Project Context builder.`,
    },
  },
  {
    name: 'planner',
    title: 'Planner',
    icon: 'CalendarIcon',
    infoTooltip: { text: 'Enable managing and tracking todo items for task planning.' },
  },
  {
    name: 'ask_user',
    title: 'Ask User',
    icon: 'ChatbotIcon',
    infoTooltip: { text: 'Let the agent ask clarifying questions and wait for your answers before continuing.' },
  },
  {
    // Served as the `run_code` tool through the platform's code sandbox (the
    // one the Code node and Data Analysis code run on), in whichever of
    // Python, JavaScript, TypeScript and Rust that sandbox serves. The stored
    // name and the "Python sandbox" label are kept: stored agents, the SQL
    // gates and the parity baselines key on them. Whether the deployment
    // has that sandbox is GET /elitea_core/runtime_capabilities's answer for
    // this name: with none the switch renders disabled with a reason, and a
    // stored agent that toggled it still runs, without the tool.
    name: 'pyodide',
    title: 'Python sandbox',
    icon: 'PythonIcon',
    infoTooltip: {
      text: 'Enable code execution in a secure sandbox: Python, JavaScript, TypeScript or Rust, as this deployment serves them. Python runs on',
      linkText: 'Pyodide',
      linkUrl: 'https://pyodide.org/en/stable/usage/packages-in-pyodide.html',
      suffix: '.',
    },
  },
  {
    name: 'swarm',
    title: 'Swarm Mode',
    icon: 'SwarmIcon',
    infoTooltip: {
      text: 'Enable swarm-style multi-agent collaboration. When enabled, all child agents share the full conversation history and can hand off control to each other.',
    },
  },
  {
    // #1226. Not `swarm`: children start from a fresh context with only their
    // task, never the conversation, and can only read.
    name: 'subagents',
    title: 'Sub-agents',
    icon: 'AgentRobotIcon',
    infoTooltip: {
      text: 'Let the agent hand independent investigations to read-only sub-agents that run in parallel, each with a fresh context, and report back.',
    },
  },
  {
    // Off for everyone until someone switches it on. Main turns it into one `web` toolkit (web_search and web_fetch)
    // when a run starts, so it needs a search provider the deployment or the project has connected: that is
    // GET /elitea_core/runtime_capabilities's answer for this name (it never says which provider).
    name: 'web_search',
    title: 'Web search',
    icon: 'WebSearchIcon',
    infoTooltip: {
      text: 'Let the agent search the web and read pages. Each search costs money and sends its query to an outside company.',
    },
  },
] as const;

/** `AgentInternalToolSwitch.jsx`'s `iconMap`, re-keyed to this port's icon names (see the module doc comment). */
export const INTERNAL_TOOL_ICONS: Readonly<Record<string, SvgIconComponent>> = {
  AgentRobotIcon,
  AttachIcon,
  CalendarIcon,
  ChatbotIcon,
  ImageIcon,
  McpIcon,
  PieChartIcon,
  PythonIcon,
  SwarmIcon,
  WebSearchIcon,
};

/**
 * Why a tool this deployment offers is nonetheless unavailable.
 *
 * Names the worker the endpoint reported. The `''` case is the deployment that
 * did not state a worker at all (see `WithWorkerImplementation`'s own doc
 * comment); it cannot be reached with `available: false`, because an unstated
 * worker makes every tool available, but it is answered rather than asserted
 * away.
 */
function unavailableReasonFor(
  worker: string | undefined,
  toolName: string,
  capabilitiesKnown: boolean,
  reason?: string,
): string {
  if (toolName === 'image_generation') {
    if (!capabilitiesKnown) {
      return t(
        'features.agents.internalTools.imageGenerationUnknown',
        'Image generation availability could not be checked',
      );
    }
    return t(
      'features.agents.internalTools.noImageModel',
      'No image model is configured for this deployment',
    );
  }
  if (toolName === 'web_search') {
    // The platform or the project does not allow the `web` toolkit type the module is made of: not a missing provider.
    if (reason === 'toolkit_type_not_allowed') {
      return t('features.agents.internalTools.webSearchNotAllowed', 'Web search is not allowed in this project');
    }
    return t('features.agents.internalTools.noSearchProvider', 'No search provider is connected');
  }
  if (toolName === 'pyodide') {
    return t(
      'features.agents.internalTools.noCodeSandbox',
      'No code sandbox is configured for this deployment',
    );
  }
  if (worker === 'rust') {
    return t('features.agents.internalTools.notAvailableOnRustWorker', 'Not available on the Rust worker');
  }
  return t('features.agents.internalTools.notAvailableOnThisWorker', 'Not available on this worker');
}

/** The tool's title in the reader's language, where the tool has a key for it (issue 2117). */
function localizedTitle(tool: InternalToolDescriptor): string {
  if (tool.name === 'internal_mcp') return t('features.agents.internalTools.internalMcpTitle', 'Agent & Pipeline Builder');
  if (tool.name === 'web_search') return t('features.agents.internalTools.webSearchTitle', 'Web search');
  return tool.title;
}

/** The tool's info text in the reader's language, where the tool has a key for it. */
function localizedInfoTooltip(tool: InternalToolDescriptor): InternalToolInfoTooltip {
  if (tool.name === 'web_search') {
    return {
      text: t(
        'features.agents.internalTools.webSearchInfo',
        'Let the agent search the web and read pages. Each search costs money and sends its query to an outside company.',
      ),
    };
  }
  return tool.infoTooltip;
}

/** Tools offered only when the capabilities answer says the worker runs them (see `useAvailableInternalTools`). */
const NEEDS_POSITIVE_PROOF: ReadonlySet<string> = new Set(['image_generation', 'swarm', 'web_search']);

export interface UseAvailableInternalToolsOptions {
  readonly includeAgentOnly?: boolean;
  /**
   * The project the answer is about (client contract 1.147): an image model the project holds itself turns image
   * generation on for that project. Absent: the deployment's answer.
   */
  readonly projectId?: ProjectId | undefined;
}

/**
 * Ported from `apps/elitea-ui/src/[fsd]/shared/lib/hooks/
 * useAvailableInternalTools.hooks.js`. Filters `INTERNAL_TOOLS_LIST` down to
 * tools OFFERED at all: agent-only tools require `includeAgentOnly` and
 * `internal_mcp` requires `useIsMcpVisible()`.
 *
 * A DIFFERENT question, added by #865/#866, is layered on TOP rather than
 * filtered by: whether the CONFIGURED WORKER runs an offered tool for real.
 * That answer (`useRuntimeCapabilities`) does not remove the tool from this
 * list — it stays visible with `available: false` and a reason, so
 * `AgentInternalToolSwitch` can render it disabled with an explanation
 * instead of the pre-#865/#866 behaviour of vanishing with no trace the
 * toggle ever existed.
 */
export function useAvailableInternalTools(options: UseAvailableInternalToolsOptions = {}): readonly AvailableInternalTool[] {
  const { includeAgentOnly = false } = options;
  const isMcpVisible = useIsMcpVisible();
  const capabilities = useRuntimeCapabilities(options.projectId);

  return useMemo(
    () =>
      INTERNAL_TOOLS_LIST.filter((tool) => {
        if (tool.agentOnly && !includeAgentOnly) return false;
        return !(tool.name === 'internal_mcp' && !isMcpVisible);
      }).map((tool) => {
        // #1969: image generation needs positive proof, and so does Swarm Mode
        // (issue 3425): no worker of this platform runs it, so a pending or
        // failed capabilities query must not offer a switch the run then
        // skips. Either reads UNAVAILABLE until the deployment says otherwise.
        const available = NEEDS_POSITIVE_PROOF.has(tool.name)
          ? capabilities?.internal_tools?.[tool.name] === true
          : isInternalToolAvailable(capabilities, tool.name);
        return {
          ...tool,
          title: localizedTitle(tool),
          infoTooltip: localizedInfoTooltip(tool),
          available,
          ...(available ? {} : { unavailableReason: unavailableReasonFor(capabilities?.worker, tool.name, capabilities !== undefined, capabilities?.internal_tool_reasons?.[tool.name]) }),
        };
      }),
    [includeAgentOnly, isMcpVisible, capabilities],
  );
}
