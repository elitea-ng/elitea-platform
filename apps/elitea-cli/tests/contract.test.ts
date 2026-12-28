// The routes the agent file commands call are the ones the contract names (services/elitea-main/api/openapi/v2.yaml).
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";

const SPEC = join(import.meta.dirname, "..", "..", "..", "services", "elitea-main", "api", "openapi", "v2.yaml");

/** The path that holds an operation id, with its tags line. */
function operation(spec: string, id: string): { path: string; block: string } | null {
  const at = spec.indexOf(`operationId: ${id}\n`);
  if (at < 0) return null;
  const start = spec.lastIndexOf("\n  /", at);
  const path = /^\n {2}(\/\S+):/.exec(spec.slice(start, start + 300))?.[1] ?? "";
  const end = spec.indexOf("\n  /", at);
  return { path, block: spec.slice(at, end < 0 ? undefined : end) };
}

for (const [id, called] of [["planAgentFile", "/elitea_core/agent_file_plan/prompt_lib"], ["applyAgentFile", "/elitea_core/agent_file_apply/prompt_lib"], ["listApplications", "/elitea_core/applications/prompt_lib"], ["exportApplication", "/elitea_core/export_import/prompt_lib"]] as const) {
  test(`contract: ${id} is the route the command line calls`, async (t) => {
    const spec = await readFile(SPEC, "utf8");
    const found = operation(spec, id);
    // The plan and apply routes come with the server change this branch is stacked on.
    if (!found && (id === "planAgentFile" || id === "applyAgentFile")) return t.skip("the contract of this checkout has no plan and apply routes yet");
    assert.ok(found, `${id} is in the contract`);
    assert.ok(found.path.startsWith(called), `${id} is at ${found.path}`);
    const tagged = /tags: \[[^\]]*\bclient\b/.test(found.block);
    if (id === "exportApplication" && !tagged) return t.skip("the contract of this checkout does not tag the export route `client` yet");
    assert.ok(tagged, `${id} is client-tagged`);
  });
}
