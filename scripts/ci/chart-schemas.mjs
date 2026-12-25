#!/usr/bin/env node
// The JSON schemas of deploy/helm/schemas, which kubeconform reads in
// helm-lint.yml and in deploy/helm/tests. They are in the repository so that a
// failed download of a third party cannot fail a chart check (#4689).
//
//   node scripts/ci/chart-schemas.mjs check    (offline, in CI)
//       the folder holds exactly the files that sources.json lists, each with
//       the SHA-256 it records.
//   node scripts/ci/chart-schemas.mjs update   (network, by hand)
//       downloads every listed file from its pinned commit, drops the
//       description texts, writes the files and their SHA-256, and removes a
//       file that is no longer listed.
//
// kubeconform itself fails on a kind that has no schema here, so a new kind
// cannot pass unchecked.

import { createHash } from "node:crypto";
import fs from "node:fs";
import path from "node:path";

import { isEntrypoint } from "./py-compat.mjs";

const ROOT = path.resolve(import.meta.dirname, "..", "..");
export const FOLDER = path.join(ROOT, "deploy", "helm", "schemas");
// The files of the folder that are not schemas.
const OWN = new Set(["sources.json", "LICENSES.txt"]);
const FETCH_TIMEOUT_MS = 60_000;

const sha256 = (text) => createHash("sha256").update(text).digest("hex");

// Values of these keywords are data, not schemas: they stay as they are.
const DATA = new Set(["const", "default", "enum", "example", "examples"]);
// The keys under these keywords are names (a field may be called "description").
const NAMES = new Set(["properties", "patternProperties", "definitions", "$defs", "dependentSchemas"]);

/** The schema without its description texts. Nothing that decides a validation is dropped. */
export function withoutDescriptions(schema) {
  if (Array.isArray(schema)) return schema.map(withoutDescriptions);
  if (schema === null || typeof schema !== "object") return schema;
  const out = {};
  for (const [key, value] of Object.entries(schema)) {
    if (key === "description" && typeof value === "string") continue;
    if (DATA.has(key)) out[key] = value;
    else if (NAMES.has(key) && value && typeof value === "object" && !Array.isArray(value))
      out[key] = Object.fromEntries(Object.entries(value).map(([name, child]) => [name, withoutDescriptions(child)]));
    else out[key] = withoutDescriptions(value);
  }
  return out;
}

/** The text of a schema file as it is stored. */
export const stored = (upstream) => `${JSON.stringify(withoutDescriptions(JSON.parse(upstream)), null, 1)}\n`;

export function readSources(folder = FOLDER) {
  return JSON.parse(fs.readFileSync(path.join(folder, "sources.json"), "utf8"));
}

function filesIn(folder) {
  return fs
    .readdirSync(folder, { recursive: true, withFileTypes: true })
    .filter((entry) => !entry.isDirectory())
    .map((entry) => path.relative(folder, path.join(entry.parentPath, entry.name)).split(path.sep).join("/"))
    .filter((name) => !OWN.has(name))
    .sort();
}

/** What is wrong with the folder, one line each; empty when it is as listed. */
export function problems(folder = FOLDER) {
  const found = [];
  const listed = new Set();
  for (const source of readSources(folder).sources) {
    if (!/^[0-9a-f]{40}$/.test(source.commit)) found.push(`${source.name}: \`commit\` must be a full commit id`);
    if (!source.url.includes("{commit}") || !source.url.includes("{file}")) found.push(`${source.name}: \`url\` must hold {commit} and {file}`);
    if (!source.licence) found.push(`${source.name}: no \`licence\``);
    for (const [file, digest] of Object.entries(source.files)) {
      const name = `${source.folder}/${file}`;
      if (listed.has(name)) found.push(`${name}: listed twice`);
      listed.add(name);
      const at = path.join(folder, name);
      if (!fs.existsSync(at)) found.push(`${name}: listed, but not in the folder`);
      else if (sha256(fs.readFileSync(at)) !== digest) found.push(`${name}: its content is not the recorded one`);
    }
  }
  if (listed.size === 0) found.push("sources.json lists no file, so this check read nothing");
  for (const name of filesIn(folder)) if (!listed.has(name)) found.push(`${name}: in the folder, but not listed`);
  return found;
}

export async function update(folder = FOLDER, get = fetch) {
  const sources = readSources(folder);
  const texts = new Map();
  // Everything is downloaded before anything is written: a failed download changes nothing.
  for (const source of sources.sources) {
    for (const file of Object.keys(source.files).sort()) {
      const url = source.url.replace("{commit}", source.commit).replace("{file}", file);
      const response = await get(url, { signal: AbortSignal.timeout(FETCH_TIMEOUT_MS) });
      if (!response.ok) throw new Error(`${url}: HTTP ${response.status}`);
      const text = stored(await response.text());
      texts.set(`${source.folder}/${file}`, text);
      source.files[file] = sha256(text);
    }
  }
  for (const name of filesIn(folder)) if (!texts.has(name)) fs.rmSync(path.join(folder, name));
  for (const [name, text] of texts) {
    fs.mkdirSync(path.dirname(path.join(folder, name)), { recursive: true });
    fs.writeFileSync(path.join(folder, name), text);
  }
  fs.writeFileSync(path.join(folder, "sources.json"), `${JSON.stringify(sources, null, 2)}\n`);
  return texts.size;
}

export async function main(argv) {
  if (argv[0] === "update") {
    console.log(`chart-schemas: ${await update()} file(s) written`);
    return 0;
  }
  if (argv[0] !== "check") {
    console.error("usage: node scripts/ci/chart-schemas.mjs <check|update>");
    return 2;
  }
  const found = problems();
  for (const line of found) console.error(`::error::deploy/helm/schemas: ${line}`);
  if (found.length) console.error("To renew the folder, run: node scripts/ci/chart-schemas.mjs update");
  else console.log("chart-schemas: the folder holds the listed files, unchanged");
  return found.length ? 1 : 0;
}

if (isEntrypoint(import.meta.url)) process.exitCode = await main(process.argv.slice(2));
