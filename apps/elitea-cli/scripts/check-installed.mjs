#!/usr/bin/env node
// What `npm install -g` would give works: pack the package, install the tarball
// into an empty directory, and run the installed `elitea` from there. The
// package has no runtime dependency, so nothing but the tarball is installed.
//
// Usage: node scripts/check-installed.mjs
import { execFileSync, spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const work = mkdtempSync(join(tmpdir(), "elitea-cli-installed-"));
const run = (cmd, args, cwd) => execFileSync(cmd, args, { cwd, encoding: "utf8", stdio: ["ignore", "pipe", "inherit"] });

try {
  const packDir = join(work, "pack");
  const empty = join(work, "empty");
  mkdirSync(packDir);
  mkdirSync(empty);
  // `npm pack` runs prepack, which builds the package.
  const tarball = JSON.parse(run("npm", ["pack", "--json", "--pack-destination", packDir], root))[0].filename;
  writeFileSync(join(empty, "package.json"), JSON.stringify({ name: "empty", private: true }));
  run("npm", ["install", "--no-audit", "--no-fund", "--prefer-offline", join(packDir, tarball)], empty);

  const installed = join(empty, "node_modules", "@elitea-ng", "cli");
  for (const file of ["bin/elitea.mjs", "dist/cli.js", "dist/core/auth.js", "dist/core/token-store.js"]) {
    if (!existsSync(join(installed, file))) throw new Error(`the installed package has no ${file}`);
  }
  const bin = join(empty, "node_modules", ".bin", process.platform === "win32" ? "elitea.cmd" : "elitea");
  const env = { ...process.env, ELITEA_CONFIG_DIR: join(work, "config"), ELITEA_URL: "" };
  const version = spawnSync(bin, ["--version"], { env, encoding: "utf8", shell: process.platform === "win32" });
  if (version.status !== 0 || !/^elitea \d+\.\d+\.\d+/.test(version.stdout)) throw new Error(`elitea --version failed: ${version.stdout}${version.stderr}`);
  // Signed out, `token` says so on standard error and prints nothing on standard output.
  const token = spawnSync(bin, ["token"], { env, encoding: "utf8", shell: process.platform === "win32" });
  if (token.status !== 3 || token.stdout !== "") throw new Error(`elitea token signed out: exit ${token.status}, stdout ${JSON.stringify(token.stdout)}`);
  console.log(`elitea-cli installed: ${version.stdout.trim()} runs from the tarball`);
} finally {
  rmSync(work, { recursive: true, force: true });
}
