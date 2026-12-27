// The GitHub Actions recipe of the docs page, taken from the page itself and run against the fake deployment.
import assert from "node:assert/strict";
import { mkdir, mkdtemp, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { file, serveAgentFiles } from "./support/agent-files.ts";
import { serveAgents } from "./support/agents.ts";
import { run } from "./support/harness.ts";
import { PROJECT } from "./support/ids.ts";
import { inWorld } from "./support/world.ts";

const PAGE = join(import.meta.dirname, "..", "..", "elitea-docs", "src", "content", "docs", "how-tos", "agents-pipelines", "agents-in-git.mdx");
const KEY = "elitea_pat_0f9a8b7c_5e4d3c2b1a09f8e7d6c5b4a39281706f";

test("docs recipe: every command of the workflow is accepted, at the version this package has, and the workflow pins its actions like the repository", async () => {
  const text = await readFile(PAGE, "utf8");
  const yaml = [...text.matchAll(/```yaml\n([\s\S]*?)```/g)].map((m) => m[1]).find((block) => block.includes("name: Agents"));
  assert.ok(yaml, "the page has the workflow");
  const pkg = JSON.parse(await readFile(join(import.meta.dirname, "..", "package.json"), "utf8")) as { version: string };
  const commands = [...yaml.matchAll(/npx --yes @elitea-ng\/cli@(\S+) (.+)$/gm)];
  assert.equal(commands.length, 3);
  for (const m of commands) assert.equal(m[1], pkg.version, "the recipe names the version of this package");
  for (const m of yaml.matchAll(/uses: (\S+)/g)) assert.match(m[1], /^actions\/(checkout|setup-node)@v7$/, "the actions are pinned as the repository pins them");
  assert.match(yaml, /ELITEA_API_KEY: \$\{\{ secrets\.ELITEA_API_KEY \}\}/);
  assert.doesNotMatch(yaml, /--api-key|allow-live/);
  // The project and the key reach the script through env:, never as text of the script.
  for (const line of yaml.split("\n").filter((l) => l.includes("npx "))) assert.doesNotMatch(line, /\$\{\{/, "no expression inside a run line");
  assert.equal([...yaml.matchAll(/ELITEA_PROJECT: \$\{\{ vars\.ELITEA_PROJECT \}\}/g)].length, 2);
  assert.match(yaml, /check:\n(?: *#.*\n)? *if: github\.event_name == 'pull_request' && github\.event\.pull_request\.head\.repo\.full_name == github\.repository/, "forks are excluded in the job itself");

  await inWorld({}, async (w) => {
    const state = serveAgentFiles(w.deployment);
    serveAgents(w.deployment, []);
    w.deployment.apiKeys.add(KEY);
    const cwd = await mkdtemp(join(tmpdir(), "elitea-recipe-"));
    await mkdir(join(cwd, "agents"));
    await writeFile(join(cwd, "agents", "helper.agent.md"), file("helper"));
    const env = { ELITEA_URL: w.deployment.origin, ELITEA_API_KEY: KEY, ELITEA_CONFIG_DIR: join(cwd, "config"), PATH: w.env.PATH };
    for (const m of commands) {
      const args = m[2].replaceAll('"$ELITEA_PROJECT"', PROJECT).split(/\s+/);
      const result = await run({ env, cwd }, ...args);
      assert.equal(result.code, 0, `${args.join(" ")}: ${result.err}`);
    }
    assert.deepEqual(state.applies.map((a) => a.key), ["helper"], "the last step wrote the draft");
  });
});
