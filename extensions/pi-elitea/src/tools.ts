/**
 * The Elitea resource tools (read-only, client-tagged subset) plus the
 * /elitea-project command.
 *
 * The context every tool needs: a fresh ApiClient over the resolved origin
 * (models.json/env, never a hard-coded second origin), built for the current
 * call so a project switch takes effect immediately. Bounded output, typed
 * errors, no raw error dumps in text, no credentials in output.
 */
import { Type } from "typebox";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { ApiClient, ApiError, boundedText, errorText } from "./api.ts";
import { ProjectResolver, type ProjectInfo } from "./projects.ts";
import { CLIENT_VERSION, readEliteaConfig } from "./extension.ts";
import { CLIENT_ID } from "./auth.ts";
import { fetchDiscovery, versionProblem } from "./discovery.ts";
import type { Deps } from "./turn.ts";
import { loadWhatsNew, latestEntries, formatGreeting } from "./whatsnew.ts";
import { join } from "node:path";

interface Context {
  origin: string;
  getToken: () => Promise<string | null>;
  client: () => ApiClient;
}

async function build(pi: ExtensionAPI, getAgentDir: () => string, ctx?: ExtensionContext): Promise<Context> {
  const config = await readEliteaConfig(getAgentDir());
  if (!config.origin) {
    throw new ApiError("unauthenticated", "No Elitea deployment is configured. Set ELITEA_ORIGIN or add the elitea provider to ~/.pi/agent/models.json.");
  }
  const origin = config.origin;
  const getToken = async (): Promise<string | null> => {
    if (!ctx) return null;
    try {
      return (await ctx.modelRegistry.getApiKeyForProvider("elitea")) ?? null;
    } catch {
      return null;
    }
  };
  const client = () => new ApiClient(origin, getToken);
  return { origin, getToken, client };
}

function jsonOutput(value: unknown) {
  return {
    content: [{ type: "text" as const, text: boundedText(value) }],
    details: { ok: true },
  };
}

function errorOutput(error: unknown) {
  return {
    content: [{ type: "text" as const, text: errorText(error) }],
    details: { error: true },
    // Without the flag Pi shows a failed call as a successful one.
    isError: true,
  };
}

function stateDir(getAgentDir: () => string): string {
  return join(getAgentDir(), "extensions", "pi-elitea");
}

/** What the ask, chat and run modules share with the tools: the credential, the deployment and the project. */
export interface EliteaSession {
  deps(ctx: ExtensionContext): Promise<Deps>;
  /** The project the tools act on; throws when there is none. */
  project(ctx: ExtensionContext, signal?: AbortSignal): Promise<ProjectInfo>;
  /** Called after the person switched to another project. */
  onProjectSwitch(listener: (project: ProjectInfo, ctx: ExtensionContext) => void): void;
}

export function registerTools(pi: ExtensionAPI, getAgentDir: () => string): EliteaSession {
  const state: { resolver: ProjectResolver | null; mcpUrl: string | null } = { resolver: null, mcpUrl: null };
  const switchListeners: Array<(project: ProjectInfo, ctx: ExtensionContext) => void> = [];
  const resetResolver = () => { state.resolver = null; state.mcpUrl = null; };

  const resolverFor = async (ctx?: ExtensionContext): Promise<ProjectResolver> => {
    if (state.resolver) return state.resolver;
    const { origin, client } = await build(pi, getAgentDir, ctx);
    state.resolver = new ProjectResolver(client, stateDir(getAgentDir), origin);
    return state.resolver;
  };

  /**
   * Register the project's Elitea MCP endpoint for the current session.
   * The URL is project-scoped ({origin}/app/{projectId}/mcp), so the
   * registration happens per session and is refreshed on a project switch.
   * A mcp.json entry with the same name wins (the documented precedence);
   * the registration is only a fallback that never duplicates a config file.
   */
  let mcpRound = 0;
  const registerMcp = async (ctx?: ExtensionContext): Promise<void> => {
    // A slow round that began before a project switch must not put the old project back.
    const round = ++mcpRound;
    try {
      const resolver = await resolverFor(ctx);
      const { project } = await resolver.current();
      if (round !== mcpRound) return;
      // The footer shows which project the tools act on.
      ctx?.ui.setStatus?.("elitea", project ? `Elitea: ${project.name}` : undefined);
      if (!project) {
        // No project: the registered endpoint, if any, is stale.
        if (state.mcpUrl !== null) pi.unregisterMcpServer("elitea");
        state.mcpUrl = null;
        return;
      }
      const { origin } = await build(pi, getAgentDir, ctx);
      const url = `${origin}/app/${project.id}/mcp`;
      if (state.mcpUrl === url) return;
      state.mcpUrl = url;
      pi.registerMcpServer("elitea", {
        url,
        auth: { provider: "elitea" },
        description: `Elitea MCP — the project's agents, toolkits, configurations and secrets (project ${project.id})`,
      });
    } catch (error) {
      if (round !== mcpRound) return;
      // A broken MCP registration must never block the session — the tools
      // keep working on REST regardless. A 401 is worth a footer hint.
      state.mcpUrl = null;
      // A transient failure leaves the footer as it was; only an auth failure changes it.
      if (error instanceof ApiError && (error.kind === "unauthenticated" || error.kind === "permission")) {
        ctx?.ui.setStatus?.("elitea", error.kind === "unauthenticated" ? "Elitea: signed out — /login elitea" : "Elitea: no access — check your project role");
      }
    }
  };

  pi.on("session_start", (_event, ctx) => {
    resetResolver();
    // Best-effort: register the MCP server in the background. A slow
    // project resolution (provisioning poll) must not block session start;
    // the resolver is cached for the first tool call either way.
    void registerMcp(ctx as never);
  });

  // A sign-in after the session started: without this the footer keeps "signed
  // out" and the MCP server stays away until Pi restarts.
  pi.on("agent_start", (_event, ctx) => {
    if (state.mcpUrl === null) void registerMcp(ctx);
  });

  pi.registerCommand("elitea-project", {
    description: "List or switch Elitea projects: /elitea-project [show|switch <id>]",
    handler: async (args, ctx) => {
      const trimmed = args.trim();
      const spaceIdx = trimmed.indexOf(" ");
      const verb = spaceIdx === -1 ? trimmed : trimmed.slice(0, spaceIdx);
      const rest = spaceIdx === -1 ? "" : trimmed.slice(spaceIdx + 1).trim();
      let resolver: ProjectResolver;
      try {
        resolver = await resolverFor(ctx as never);
      } catch (error) {
        ctx.ui.notify(errorText(error), "warning");
        return;
      }
      try {
        if (verb === "switch") {
          const id = Number(rest);
          if (!Number.isSafeInteger(id) || id <= 0) {
            ctx.ui.notify("Usage: /elitea-project switch <project-id>", "warning");
            return;
          }
          const match = await resolver.switch(id);
          if (!match) {
            ctx.ui.notify(`Project ${id} is not one of your projects, or it is suspended`, "warning");
            return;
          }
          ctx.ui.notify(`Switched to ${match.name} (#${match.id})`, "info");
          void registerMcp(ctx as never);
          for (const listener of switchListeners) listener(match, ctx);
          return;
        }
        const resolution = await resolver.current();
        const personal = resolution.personalProjectId;
        const lines = resolution.projects.map((p) => {
          const marker = p.id === personal ? " (default)" : "";
          return `${p.suspended ? "⏸" : "▶"} #${p.id} ${p.name}${marker}${p.suspended ? " (suspended)" : ""}`;
        });
        ctx.ui.notify(`Projects (${lines.length}):\n${lines.join("\n")}\n\nUse /elitea-project switch <id>`, "info");
      } catch (error) {
        ctx.ui.notify(errorText(error), "warning");
      }
    },
  });

  const projectsAreUnavailable = "No usable Elitea project is available (none is registered or all are suspended).";

  type ListTool = {
    name: string;
    label: string;
    description: string;
    // pi/pi-schema validates the object at call time.
    parameters: import("typebox").TObject<any>;
    run: (ctx: ExtensionContext, params: any, signal?: AbortSignal) => Promise<any>;
  };
  const listTools: ListTool[] = [
    {
      name: "elitea_discovery",
      label: "Elitea discovery",
      description: "Read the deployment's discovery document: native auth endpoints, client contract and server version. Public — no credential needed.",
      parameters: Type.Object({}),
      run: async (ctx: ExtensionContext, _params: unknown, signal?: AbortSignal) => {
        const { client } = await build(pi, getAgentDir);
        return jsonOutput(await client().get<unknown>("/.well-known/elitea-client", { auth: false, root: true, signal }));
      },
    },
    {
      name: "elitea_list_toolkits",
      label: "List Elitea toolkits",
      description: "List the toolkit instances registered in the current Elitea project.",
      parameters: Type.Object({
        query: Type.Optional(Type.String({ description: "Substring search over toolkit name or description" })),
        mcp: Type.Optional(Type.Boolean({ description: "true = MCP toolkits only, false = none, omitted = no filter" })),
        limit: Type.Optional(Type.Integer({ description: "Page size (default 20, max 100)" })),
        offset: Type.Optional(Type.Integer({ description: "Page offset (default 0)" })),
      }),
      run: async (ctx: ExtensionContext, params: Record<string, unknown>, signal?: AbortSignal) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current(signal);
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/tools/prompt_lib/${project.id}`, {
          params: { query: params.query as string | undefined, mcp: params.mcp as boolean | undefined, limit: params.limit as number | undefined, offset: params.offset as number | undefined },
          signal,
        }));
      },
    },
    {
      name: "elitea_list_agents",
      label: "List Elitea agents",
      description: "List classic (non-pipeline) agents in the current Elitea project.",
      parameters: Type.Object({
        query: Type.Optional(Type.String({ description: "Substring search over agent name or description" })),
        limit: Type.Optional(Type.Integer({ description: "Page size (default 20)" })),
        offset: Type.Optional(Type.Integer({ description: "Page offset (default 0)" })),
      }),
      run: async (ctx: ExtensionContext, params: Record<string, unknown>, signal?: AbortSignal) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current(signal);
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/applications/prompt_lib/${project.id}`, {
          params: { agents_type: "classic", query: params.query as string | undefined, limit: params.limit as number | undefined, offset: params.offset as number | undefined },
          signal,
        }));
      },
    },
    {
      name: "elitea_list_pipelines",
      label: "List Elitea pipelines",
      description: "List pipeline agents in the current Elitea project.",
      parameters: Type.Object({
        query: Type.Optional(Type.String({ description: "Substring search over pipeline name or description" })),
        limit: Type.Optional(Type.Integer({ description: "Page size (default 20)" })),
        offset: Type.Optional(Type.Integer({ description: "Page offset (default 0)" })),
      }),
      run: async (ctx: ExtensionContext, params: Record<string, unknown>, signal?: AbortSignal) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current(signal);
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/applications/prompt_lib/${project.id}`, {
          params: { agents_type: "pipeline", query: params.query as string | undefined, limit: params.limit as number | undefined, offset: params.offset as number | undefined },
          signal,
        }));
      },
    },
    {
      name: "elitea_get_agent",
      label: "Get Elitea agent",
      description: "Get one classic agent's details and version summaries.",
      parameters: Type.Object({
        id: Type.Integer({ description: "Numeric agent id" }),
      }),
      run: async (ctx: ExtensionContext, params: Record<string, unknown>, signal?: AbortSignal) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current(signal);
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/application/prompt_lib/${project.id}/${params.id as number}`, { signal }));
      },
    },
    {
      name: "elitea_get_pipeline",
      label: "Get Elitea pipeline",
      description: "Get one pipeline agent's details and version summaries.",
      parameters: Type.Object({
        id: Type.Integer({ description: "Numeric pipeline id" }),
      }),
      run: async (ctx: ExtensionContext, params: Record<string, unknown>, signal?: AbortSignal) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current(signal);
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/application/prompt_lib/${project.id}/${params.id as number}`, { signal }));
      },
    },
    {
      name: "elitea_get_usage",
      label: "Elitea usage",
      description: "Get the current-period usage report: spend, monthly limit, remaining, per-model and per-day views, token counts and api_requests.",
      parameters: Type.Object({
        scope: Type.Optional(Type.String({ description: "'project' (default) or 'user' (the caller's own budget)" })),
      }),
      run: async (ctx: ExtensionContext, params: Record<string, unknown>, signal?: AbortSignal) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current(signal);
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/usage/prompt_lib/${project.id}/usage`, {
          params: { scope: params.scope as string | undefined },
          signal,
        }));
      },
    },
    {
      name: "elitea_get_budget",
      label: "Elitea budget",
      description: "Get the project's own monthly budget: limit source, current spend and the spend availability flag.",
      parameters: Type.Object({}),
      run: async (ctx: ExtensionContext, _params: unknown, signal?: AbortSignal) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current(signal);
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/project_budget/prompt_lib/${project.id}/budget`, { signal }));
      },
    },
  ];

  pi.registerCommand("elitea-status", {
    description: "Show Elitea auth state, discovery and current project",
    handler: async (_args, ctx) => {
      try {
        const config = await readEliteaConfig(getAgentDir());
        if (!config.origin) {
          ctx.ui.notify("No Elitea deployment is configured. Set ELITEA_ORIGIN or add the elitea provider to ~/.pi/agent/models.json.", "warning");
          return;
        }
        const { getToken } = await build(pi, getAgentDir, ctx as never);
        const token = await getToken();
        const lines: string[] = [];
        lines.push(`Origin: ${config.origin}`);
        lines.push(`Signed in: ${token ? "yes" : "no — run /login elitea"}`);
        try {
          const discovery = await fetchDiscovery(config.origin);
          if (discovery.nativeAuth) {
            lines.push(`Native auth: ${discovery.nativeAuth.issuer} (${discovery.nativeAuth.authorizationEndpoint})`);
            lines.push(`Client contract: ${discovery.clientContract ?? "?"} · server ${discovery.serverVersion ?? "?"}`);
            const outdated = versionProblem(discovery, CLIENT_ID, CLIENT_VERSION);
            lines.push(outdated ? `Version: ${outdated}` : `Version: pi-elitea-ng ${CLIENT_VERSION} (accepted)`);
          } else {
            lines.push("Native auth: not registered (PAT mode)");
          }
        } catch (error) {
          lines.push(`Deployment: ${errorText(error)}`);
        }
        try {
          const { project, projects } = await (await resolverFor(ctx as never)).current();
          lines.push(project ? `Project: ${project.name} (#${project.id}) of ${projects.length}` : "Project: none available");
        } catch (error) {
          // A signed-out person needs the lines above most.
          lines.push(`Project: ${errorText(error)}`);
        }
        const entries = await loadWhatsNew().catch(() => []);
        const greeting = formatGreeting(latestEntries(entries, 3));
        ctx.ui.notify(`${lines.join("\n")}\n\n${greeting}`, "info");
      } catch (error) {
        ctx.ui.notify(errorText(error), "warning");
      }
    },
  });

  for (const tool of listTools) {
    pi.registerTool({
      name: tool.name,
      label: tool.label,
      description: tool.description,
      parameters: tool.parameters,
      async execute(_toolCallId, params, signal, _onUpdate, ctx) {
        try {
          return await tool.run(ctx, params as Record<string, unknown>, signal ?? ctx.signal);
        } catch (error) {
          return errorOutput(error);
        }
      },
    });
  }

  return {
    async deps(ctx) {
      const { origin, client, getToken } = await build(pi, getAgentDir, ctx);
      return { origin, client: client(), getToken };
    },
    async project(ctx, signal) {
      const { project } = await (await resolverFor(ctx)).current(signal);
      if (!project) throw new ApiError("not-found", projectsAreUnavailable);
      return project;
    },
    onProjectSwitch(listener) {
      switchListeners.push(listener);
    },
  };
}
