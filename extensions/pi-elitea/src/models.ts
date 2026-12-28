/**
 * Real model metadata: join the gateway's model list (ids only) with the
 * project's model catalogue (context window, prices, vision, thinking form).
 *
 * The join never guesses. A model without a clear catalogue row keeps Pi's
 * defaults, because a wrong context window or price is worse than a default.
 */
import type { ExtensionAPI, ProviderModelConfig } from "@earendil-works/pi-coding-agent";
import type { ApiClient } from "./core/api.ts";
import { parseObjectId } from "./core/ids.ts";
import { asRecord, asString } from "./core/pause.ts";
import { safeLine } from "./core/safe-text.ts";

/** Pi does not export its chat model type by name. */
export type ChatModelConfig = Extract<ProviderModelConfig, { maxTokens: number }>;

/** How a model's thinking is controlled (ConfigurationModelItem.reasoning_control, ADR-0038). */
export type ReasoningControl = "effort" | "budget" | "toggle" | "fixed_on" | "fixed_off";
const CONTROLS: readonly string[] = ["effort", "budget", "toggle", "fixed_on", "fixed_off"];

export type CatalogueItem = Record<string, unknown>;

export const DEFAULT_CONTEXT_WINDOW = 128_000;
export const DEFAULT_MAX_TOKENS = 16_384;

/** The catalogue of the caller's personal project: the project the gateway resolves a model name in. */
export async function readCatalogue(client: ApiClient, signal?: AbortSignal): Promise<CatalogueItem[]> {
  const profile = await client.get<Record<string, unknown>>("/social/author", { signal });
  const project = asString(profile?.personal_project_id);
  // Empty while the personal project is being made.
  if (parseObjectId(project) === null) return [];
  const answer = await client.get<Record<string, unknown>>(`/configurations/models/${parseObjectId(project)}`, {
    params: { section: "llm", include_shared: true },
    signal,
  });
  return (Array.isArray(answer?.items) ? answer.items : []).map(asRecord).filter((item): item is CatalogueItem => item !== null);
}

/** The one catalogue row of a gateway model id, or null when there is none or more than one. */
export function catalogueRow(items: CatalogueItem[], id: string): CatalogueItem | null {
  const exact = items.filter((item) => item.gateway_model_id === id);
  if (exact.length > 0) return exact.length === 1 ? exact[0] : null;
  // A server that states the ids leaves one out when the gateway does not serve that row (contract
  // 1.142). An equal name is then another model. A server that states none is an older one,
  // or its gateway serves no row of this catalogue; nothing in the answer tells these apart.
  if (items.some((item) => asString(item.gateway_model_id) !== null)) return null;
  const named = items.filter((item) => item.name === id);
  return named.length === 1 ? named[0] : null;
}

const positive = (value: unknown): number | null =>
  typeof value === "number" && Number.isSafeInteger(value) && value > 0 ? value : null;
const price = (value: unknown): number | null =>
  typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : null;

export function reasoningControl(row: CatalogueItem | null): ReasoningControl | null {
  const control = row?.reasoning_control;
  return typeof control === "string" && CONTROLS.includes(control) ? control as ReasoningControl : null;
}

type Thinking = Pick<ChatModelConfig, "api" | "reasoning"> & Partial<Pick<ChatModelConfig, "thinkingLevelMap" | "compat">>;

/** One selectable level: "medium" is Pi's default, so a person sees no change. */
const ONLY_MEDIUM = { off: null, minimal: null, low: null, high: null } as const;

/**
 * The thinking levels `/thinking` offers, and the request form that carries them.
 * The platform's levels have no "minimal". The gateway forwards a toggle
 * model's switch (`chat_template_kwargs.enable_thinking`) on chat completions
 * only, and a fixed model takes no thinking field at all; both therefore use
 * chat completions.
 */
function thinkingOf(row: CatalogueItem | null): Thinking {
  const control = reasoningControl(row);
  const thinks = control === "fixed_on" || (row?.supports_reasoning === true && control !== "fixed_off");
  if (!thinks) return { api: "openai-responses", reasoning: false };
  if (control === "toggle") {
    return {
      api: "openai-completions",
      reasoning: true,
      thinkingLevelMap: { minimal: null, low: null, high: null },
      compat: { thinkingFormat: "qwen-chat-template" },
    };
  }
  if (control === "fixed_on") {
    return { api: "openai-completions", reasoning: true, thinkingLevelMap: ONLY_MEDIUM, compat: { supportsReasoningEffort: false } };
  }
  return { api: "openai-responses", reasoning: true, thinkingLevelMap: { minimal: null } };
}

/** The Pi model of one gateway model. */
export function toPiModel(id: string, name: string, baseUrl: string, items: CatalogueItem[]): ChatModelConfig {
  const row = catalogueRow(items, id);
  const input = price(row?.input_cost_per_1m_tokens);
  const output = price(row?.output_cost_per_1m_tokens);
  // Without both prices the cost is unknown; Pi has no "unknown", and 0 is its default.
  const known = input !== null && output !== null && (row?.currency ?? "USD") === "USD";
  return {
    type: "chat",
    id,
    name: safeLine(row?.display_name, 120) || safeLine(name, 120) || id,
    baseUrl,
    ...thinkingOf(row),
    input: row?.supports_vision === true ? ["text", "image"] : ["text"],
    cost: known
      // The gateway gives no cache discount: cached tokens cost what input costs.
      ? { input, output, cacheRead: price(row?.cached_input_cost_per_1m_tokens) ?? input, cacheWrite: input }
      : { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
    contextWindow: positive(row?.context_window) ?? DEFAULT_CONTEXT_WINDOW,
    maxTokens: positive(row?.max_output_tokens) ?? DEFAULT_MAX_TOKENS,
  };
}

/** Say why the thinking level cannot change, once per model and session. */
export function registerThinkingNotice(pi: ExtensionAPI, controlOf: (modelId: string) => ReasoningControl | null): void {
  const told = new Set<string>();
  pi.on("session_start", () => told.clear());
  pi.on("thinking_level_select", (_event, ctx) => {
    const model = ctx.model;
    if (!model || model.provider !== "elitea" || told.has(model.id)) return;
    const control = controlOf(model.id);
    if (control !== "fixed_on" && control !== "fixed_off") return;
    told.add(model.id);
    ctx.ui.notify(
      control === "fixed_on"
        ? `${model.name} always thinks. Its thinking level cannot be changed.`
        : `${model.name} does not think on this deployment. The thinking level has no effect.`,
      "warning",
    );
  });
}
