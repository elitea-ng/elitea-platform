import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai";
import { createExtension } from "../src/extension.ts";
import { catalogueRow, registerThinkingNotice, toPiModel, type CatalogueItem } from "../src/models.ts";
import { PROJECT, TOKEN, startElitea } from "./support/elitea.ts";
import { makePi, withAgentDir } from "./support/pi.ts";
import { json } from "./support/stub.ts";
import { OTHER_PROJECT } from "./support/ids.ts";

const BASE = "https://elitea.example.com/llm/v1";
/** A `reviewed` row of ConfigurationModelItem (services/elitea-main/internal/application/configurations/models.go). */
const row = (over: CatalogueItem = {}): CatalogueItem => ({
  name: "large", display_name: "Large", project_id: PROJECT, shared: true, default: false,
  context_window: 400_000, max_output_tokens: 64_000, supports_reasoning: true, reasoning_control: "effort", supports_vision: true,
  input_cost_per_1m_tokens: 3, output_cost_per_1m_tokens: 15, cached_input_cost_per_1m_tokens: 3, currency: "USD", ...over,
});
const levels = (item: CatalogueItem) => getSupportedThinkingLevels({ ...toPiModel("large", "large", BASE, [item]), provider: "elitea" } as never);

test("models: the catalogue row fills limits, prices, vision and thinking", () => {
  const model = toPiModel("large", "large", BASE, [row()]);
  assert.deepEqual(
    { name: model.name, contextWindow: model.contextWindow, maxTokens: model.maxTokens, input: model.input, cost: model.cost, reasoning: model.reasoning },
    { name: "Large", contextWindow: 400_000, maxTokens: 64_000, input: ["text", "image"], cost: { input: 3, output: 15, cacheRead: 3, cacheWrite: 3 }, reasoning: true },
  );
});

test("models: no row, no numbers or hidden prices keep Pi's defaults", () => {
  const model = toPiModel("large", "large", BASE, []);
  assert.equal(model.contextWindow, 128_000);
  assert.equal(model.maxTokens, 16_384);
  assert.equal(model.reasoning, false);
  const hidden = toPiModel("large", "large", BASE, [row({ context_window: null, max_output_tokens: 0, input_cost_per_1m_tokens: null, output_cost_per_1m_tokens: undefined })]);
  assert.equal(hidden.contextWindow, 128_000);
  assert.equal(hidden.maxTokens, 16_384);
  assert.deepEqual(hidden.cost, { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 });
});

test("models: the join uses gateway_model_id, then one equal name, and never guesses", () => {
  const byId = row({ name: "other", gateway_model_id: "large" });
  assert.equal(catalogueRow([byId, row()], "large"), byId);
  assert.equal(catalogueRow([row(), row({ project_id: OTHER_PROJECT })], "large"), null, "two rows with the name");
  assert.equal(catalogueRow([row({ gateway_model_id: "vendor/large" })], "large"), null, "the row belongs to another gateway id");
  assert.equal(catalogueRow([row({ name: "vendor/large" })], "large"), null, "a similar name is not the same model");
  assert.equal(catalogueRow([row({ name: "x", gateway_model_id: "X" }), row()], "large"), null, "the gateway does not serve the row without an id");
  const old = row();
  assert.equal(catalogueRow([row({ name: "x" }), old], "large"), old, "an older server states no id: one equal name");
});

test("models: the join gives each gateway model its own row, on the ids that Main and the gateway test", () => {
  // Main proves that the catalogue states these ids, the gateway that it lists them.
  const file = "../../../services/elitea-main/internal/application/configurations/testdata/gateway_model_ids.json";
  const ids = JSON.parse(readFileSync(new URL(file, import.meta.url), "utf8")) as { listed: string[]; catalogue: Array<{ scope: string; name: string; gateway_model_id: string }> };
  const rows = ids.catalogue.map(({ scope, name, gateway_model_id }) => row({ name, scope, ...(gateway_model_id ? { gateway_model_id } : {}) }));
  const joined = ids.listed.map((id) => [id, catalogueRow(rows, id)?.gateway_model_id ?? null]);
  const stated = new Set(ids.catalogue.map((item) => item.gateway_model_id).filter((id) => id !== ""));
  assert.deepEqual(joined, ids.listed.map((id) => [id, stated.has(id) ? id : null]));
  assert.equal(joined.filter(([, id]) => id !== null).length, stated.size, "every stated id is used");
});

test("models: /thinking offers what the model accepts", () => {
  assert.deepEqual(levels(row()), ["off", "low", "medium", "high"]);
  assert.deepEqual(levels(row({ reasoning_control: "toggle" })), ["off", "medium"]);
  assert.deepEqual(levels(row({ reasoning_control: "fixed_on" })), ["medium"]);
  assert.deepEqual(levels(row({ reasoning_control: "fixed_off" })), ["off"]);
  assert.deepEqual(levels(row({ supports_reasoning: false, reasoning_control: undefined })), ["off"]);
});

test("models: a toggle model sends its switch where the gateway forwards it; a fixed model sends nothing", () => {
  // services/elitea-llm-gateway/internal/llmproxy/chat_template_kwargs.go: chat completions only.
  const toggle = toPiModel("large", "large", BASE, [row({ reasoning_control: "toggle" })]);
  assert.equal(toggle.api, "openai-completions");
  assert.deepEqual(toggle.compat, { thinkingFormat: "qwen-chat-template" });
  const fixed = toPiModel("large", "large", BASE, [row({ reasoning_control: "fixed_on" })]);
  assert.equal(fixed.api, "openai-completions");
  assert.deepEqual(fixed.compat, { supportsReasoningEffort: false });
});

test("models: refresh reads the personal project's catalogue; a failed read keeps the last limits", async () => {
  const elitea = await startElitea();
  let up = true;
  elitea.intercept = (req, res) => {
    if (req.url.startsWith("/llm/v1/models")) return json(res, 200, { object: "list", data: [{ id: "large", object: "model" }] }), true;
    if (req.url.startsWith(`/api/v2/configurations/models/${PROJECT}`)) return up ? json(res, 200, { items: [row()], total: 1 }) : json(res, 403, { error: "forbidden" }), true;
    return false;
  };
  try {
    await withAgentDir(elitea.origin, async (dir) => {
      const context = { allowNetwork: true, publish: async () => true, credential: { type: "api_key", key: TOKEN } } as never;
      const extension = createExtension({ getAgentDir: () => dir });
      const read = async () => (await extension.refreshModels(context))[0] as { contextWindow: number };
      assert.equal((await read()).contextWindow, 400_000);
      const url = elitea.requests.find((r) => r.url.includes("/configurations/models/"))?.url ?? "";
      assert.match(url, /section=llm/);
      assert.match(url, /include_shared=true/);
      up = false;
      assert.equal((await read()).contextWindow, 400_000);
      assert.equal(((await createExtension({ getAgentDir: () => dir }).refreshModels(context))[0] as { contextWindow: number }).contextWindow, 128_000);
    });
  } finally {
    await elitea.close();
  }
});

test("thinking: a fixed model says once why the level does not change; other models say nothing", async () => {
  const h = makePi();
  registerThinkingNotice(h.pi, (id) => (id === "on" ? "fixed_on" : id === "off" ? "fixed_off" : "effort"));
  const select = async (id: string, provider = "elitea") => {
    (h.ctx as { model: unknown }).model = { id, name: id, provider };
    await h.emit("thinking_level_select", { level: "medium", previousLevel: "high" });
  };
  await select("free");
  await select("on", "other");
  assert.deepEqual(h.notes, []);
  await select("on");
  await select("on");
  await select("off");
  assert.equal(h.notes.length, 2);
  assert.match(h.notes[0], /always thinks/);
  assert.match(h.notes[1], /does not think/);
});

test("models: names of the server reach the model list without control characters", () => {
  const row = { name: "m", display_name: "Nice\u001b[2J model" } as unknown as CatalogueItem;
  assert.equal(toPiModel("m", "m", "http://127.0.0.1", [row]).name, "Nice\\u{1b}[2J model");
  assert.equal(toPiModel("m", "\u009bx", "http://127.0.0.1", []).name, "\\u{9b}x");
});
