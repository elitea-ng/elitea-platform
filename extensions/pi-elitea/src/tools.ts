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
import { readEliteaConfig } from "./extension.ts";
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
  };
}

function stateDir(getAgentDir: () => string): string {
  return join(getAgentDir(), "extensions", "pi-elitea");
}

export function registerTools(pi: ExtensionAPI, getAgentDir: () => string): void {
  const state: { resolver: ProjectResolver | null } = { resolver: null };
  const resetResolver = () => { state.resolver = null; };

  const resolverFor = async (ctx?: ExtensionContext): Promise<ProjectResolver> => {
    if (state.resolver) return state.resolver;
    const { origin, client } = await build(pi, getAgentDir, ctx);
    state.resolver = new ProjectResolver(client, stateDir(getAgentDir), origin);
    return state.resolver;
  };

  pi.on("session_start", () => { resetResolver(); });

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
        const resolution = await resolver.current();
        if (verb === "switch") {
          const id = Number(rest);
          if (!Number.isSafeInteger(id) || id <= 0) {
            ctx.ui.notify("Usage: /elitea-project switch <project-id>", "warning");
            return;
          }
          const match = await resolver.switch(id);
          if (!match) {
            ctx.ui.notify(`No such project: ${id}`, "warning");
            return;
          }
          ctx.ui.notify(`Switched to ${match.name} (#${match.id})`, "info");
          return;
        }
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

  const listTools = [
    {
      name: "elitea_discovery",
      label: "Elitea discovery",
      description: "Read the deployment's discovery document: native auth endpoints, client contract and server version. Public — no credential needed.",
      parameters: Type.Object({}),
      run: async (_ctx: ExtensionContext) => {
        const { client } = await build(pi, getAgentDir);
        return jsonOutput(await client().get<unknown>("/.well-known/elitea-client", { auth: false }));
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
      run: async (ctx: ExtensionContext, params: Record<string, unknown>) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current();
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/tools/prompt_lib/${project.id}`, {
          params: { query: params.query as string | undefined, mcp: params.mcp as boolean | undefined, limit: params.limit as number | undefined, offset: params.offset as number | undefined },
          signal: ctx.signal,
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
      run: async (ctx: ExtensionContext, params: Record<string, unknown>) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current();
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/applications/prompt_lib/${project.id}`, {
          params: { agents_type: "classic", query: params.query as string | undefined, limit: params.limit as number | undefined, offset: params.offset as number | undefined },
          signal: ctx.signal,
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
      run: async (ctx: ExtensionContext, params: Record<string, unknown>) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current();
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/applications/prompt_lib/${project.id}`, {
          params: { agents_type: "pipeline", query: params.query as string | undefined, limit: params.limit as number | undefined, offset: params.offset as number | undefined },
          signal: ctx.signal,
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
      run: async (ctx: ExtensionContext, params: Record<string, unknown>) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current();
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/application/prompt_lib/${project.id}/${params.id as number}`, { signal: ctx.signal }));
      },
    },
    {
      name: "elitea_get_pipeline",
      label: "Get Elitea pipeline",
      description: "Get one pipeline agent's details and version summaries.",
      parameters: Type.Object({
        id: Type.Integer({ description: "Numeric pipeline id" }),
      }),
      run: async (ctx: ExtensionContext, params: Record<string, unknown>) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current();
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/application/prompt_lib/${project.id}/${params.id as number}`, { signal: ctx.signal }));
      },
    },
    {
      name: "elitea_get_usage",
      label: "Elitea usage",
      description: "Get the current-period usage report: spend, monthly limit, remaining, per-model and per-day views, token counts and api_requests.",
      parameters: Type.Object({
        scope: Type.Optional(Type.String({ description: "'project' (default) or 'user' (the caller's own budget)" })),
      }),
      run: async (ctx: ExtensionContext, params: Record<string, unknown>) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current();
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/usage/prompt_lib/${project.id}/usage`, {
          params: { scope: params.scope as string | undefined },
          signal: ctx.signal,
        }));
      },
    },
    {
      name: "elitea_get_budget",
      label: "Elitea budget",
      description: "Get the project's own monthly budget: limit source, current spend and the spend availability flag.",
      parameters: Type.Object({}),
      run: async (ctx: ExtensionContext) => {
        const resolver = await resolverFor(ctx);
        const { project } = await resolver.current();
        if (!project) throw new Error(projectsAreUnavailable);
        const { client } = await build(pi, getAgentDir, ctx);
        return jsonOutput(await client().get<unknown>(`/elitea_core/project_budget/prompt_lib/${project.id}/budget`, { signal: ctx.signal }));
      },
    },
  ];

  for (const tool of listTools) {
    pi.registerTool({
      name: tool.name,
      label: tool.label,
      description: tool.description,
      parameters: tool.parameters,
      async execute(_toolCallId, params, _signal, _onUpdate, ctx) {
        try {
          return await tool.run(ctx, params as Record<string, unknown>);
        } catch (error) {
          return errorOutput(error);
        }
      },
    });
  }
}
