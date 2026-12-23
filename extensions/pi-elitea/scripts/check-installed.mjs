#!/usr/bin/env node
// What `pi install npm:pi-elitea-ng` gets works: pack the package, install the
// tarball into an empty directory (with its peer dependencies, as Pi's
// installer does), and load the extension from there.
//
// Pi loads the TypeScript sources in the installed package directly, so the
// load here goes through tsx as well, from node_modules, with this checkout
// nowhere on the module path. The extension must register its provider with
// Pi's real ModelRuntime and its tools on the extension API, and the shared
// client core must be in the installed files.
//
// Usage: node scripts/check-installed.mjs     (needs network for the install)
import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const work = mkdtempSync(join(tmpdir(), "pi-elitea-installed-"));
const run = (cmd, args, cwd) => execFileSync(cmd, args, { cwd, encoding: "utf8", stdio: ["ignore", "pipe", "inherit"] });

try {
  const packDir = join(work, "pack");
  const empty = join(work, "empty");
  mkdirSync(packDir);
  mkdirSync(empty);
  // `npm pack` runs prepack, which copies the shared core into the package.
  const tarball = JSON.parse(run("npm", ["pack", "--json", "--pack-destination", packDir], root))[0].filename;
  writeFileSync(join(empty, "package.json"), JSON.stringify({ name: "empty", private: true, type: "module" }));
  run("npm", ["install", "--no-audit", "--no-fund", "--prefer-offline", join(packDir, tarball), "tsx@4"], empty);

  const installed = join(empty, "node_modules", "pi-elitea-ng");
  for (const file of ["index.ts", "src/core/api.ts", "src/core/auth.ts", "src/core/projects.ts", "src/core/events.ts", "src/profile.ts"]) {
    if (!existsSync(join(installed, file))) throw new Error(`the installed package has no ${file}`);
  }
  writeFileSync(join(empty, "load.mjs"), `
    import { mkdtemp } from "node:fs/promises";
    import { tmpdir } from "node:os";
    import { join } from "node:path";
    import { ModelRuntime } from "@earendil-works/pi-coding-agent";
    import extension from "pi-elitea-ng";
    const dir = await mkdtemp(join(tmpdir(), "pi-elitea-load-"));
    const runtime = await ModelRuntime.create({ authPath: join(dir, "auth.json"), modelsPath: join(dir, "models.json"), modelsStorePath: join(dir, "store.json") });
    const seen = { providers: [], tools: [], commands: [] };
    const api = new Proxy({
      registerProvider: (id, config) => { seen.providers.push(id); return runtime.registerProvider(id, config); },
      registerTool: (tool) => { seen.tools.push(tool.name); },
      registerCommand: (name) => { seen.commands.push(name); },
      getFlag: () => undefined,
    }, { get: (target, key) => target[key] ?? (() => {}) });
    extension(api);
    if (!seen.providers.includes("elitea")) throw new Error("the elitea provider was not registered");
    if (seen.tools.length < 5) throw new Error("the tools were not registered: " + seen.tools.join(","));
    console.log(JSON.stringify({ providers: seen.providers, tools: seen.tools.length, commands: seen.commands.length }));
  `);
  const out = run(process.execPath, ["--import", "tsx", "load.mjs"], empty).trim().split("\n").pop();
  console.log(`pi-elitea installed check: loaded from the tarball in an empty directory: ${out}`);
} finally {
  rmSync(work, { recursive: true, force: true });
}
