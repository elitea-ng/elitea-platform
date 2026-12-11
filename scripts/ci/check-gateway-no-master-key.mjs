// The LLM gateway holds no vault master key (#2974, #2975): it takes every
// provider and guardrail secret from elitea-main's ProviderCredentialService.
// This check fails when a deployment file gives the gateway one again:
//
//   * a compose service whose name contains "llm-gateway" with SECRETS_MASTER_KEY
//     or ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS in its environment;
//   * a process entry of deploy/native/*.mjs named "...llm-gateway..." that sets either;
//   * a Helm values file whose top-level `llmGateway:` block sets either.
//
// The chart refuses the same values while rendering (templates/llmGateway/
// _helpers.tpl, asserted by deploy/helm/tests/render-gateway-master-key.sh);
// this reads the files the chart never renders.
//
// Run with the runner's node; only the standard library.

import path from "node:path";
import { fileURLToPath } from "node:url";

import { isEntrypoint, readStrictUtf8, splitlines, trackedFiles } from "./py-compat.mjs";

const REPOSITORY_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..");

const FORBIDDEN = ["SECRETS_MASTER_KEY", "ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS"];
const NAME = FORBIDDEN.join("|");
// `KEY: value`, `- KEY=value` and `"KEY": value` in YAML and JS object literals.
const ASSIGNMENT = new RegExp(`^\\s*(?:-\\s+)?["']?(${NAME})["']?\\s*(?::|=)`);

export function isComposeFile(name) {
  return /^deploy\/docker-compose[^/]*\.ya?ml$/.test(name);
}
export function isNativeFile(name) {
  return /^deploy\/native\/[^/]+\.mjs$/.test(name);
}
export function isValuesFile(name) {
  return /^deploy\/(helm|kind|argocd)\/.*values[^/]*\.ya?ml$/.test(name);
}

function isComment(line, style) {
  return style === "js" ? /^\s*\/\//.test(line) : /^\s*#/.test(line);
}

// The owner of a line: a compose service (or x- fragment), a native process or
// the values block. A native process must list `name:` before its `env:`; the
// owner is the nearest earlier name.
function ownerOf(name, line, current) {
  if (isComposeFile(name)) {
    const service = /^  ([A-Za-z0-9_.-]+):\s*(?:#.*)?$/.exec(line);
    // A top-level x- fragment (an anchor a service merges) is owned by its name.
    const fragment = /^(x-[A-Za-z0-9_.-]+):/.exec(line);
    return service ? service[1] : fragment ? fragment[1] : current;
  }
  if (isNativeFile(name)) {
    const proc = /^\s*name:\s*["']([^"']+)["']/.exec(line);
    return proc ? proc[1] : current;
  }
  const top = /^([A-Za-z0-9_-]+):/.exec(line);
  return top ? top[1] : current;
}

function ownsGateway(name, owner) {
  return isValuesFile(name) ? owner === "llmGateway" : /(llm-)?gateway/.test(owner);
}

export function scan(root, files) {
  const violations = [];
  for (const name of files) {
    if (!isComposeFile(name) && !isNativeFile(name) && !isValuesFile(name)) continue;
    const text = readStrictUtf8(path.join(root, name));
    if (text === null) continue;
    const style = isNativeFile(name) ? "js" : "yaml";
    let owner = "";
    splitlines(text).forEach((line, index) => {
      if (isComment(line, style)) return;
      owner = ownerOf(name, line, owner);
      const match = ASSIGNMENT.exec(line);
      if (match && ownsGateway(name, owner)) {
        violations.push(`${name}:${index + 1}: ${match[1]} is given to the LLM gateway (${owner}); the gateway holds no vault master key (#2975)`);
      }
    });
  }
  return violations;
}

export function main(root = REPOSITORY_ROOT, log = console.log, files = trackedFiles(root)) {
  const checked = files.filter((f) => isComposeFile(f) || isNativeFile(f) || isValuesFile(f));
  if (checked.length === 0) {
    log("::error::no tracked deploy files to read; a check that reads nothing proves nothing");
    return 1;
  }
  const violations = scan(root, checked);
  for (const violation of violations) log(`::error::${violation}`);
  if (violations.length) return 1;
  log(`gateway-no-master-key: ${checked.length} deploy files give the LLM gateway no vault master key`);
  return 0;
}

if (isEntrypoint(import.meta.url)) {
  process.exitCode = main();
}
