#!/usr/bin/env node
// The collector config the chart generates is one the pinned collector accepts
// (ADR-0058 §11, E8.15, #2453).
//
// deploy/helm/tests/render-otel-collector.sh proves what the chart RENDERS
// (three pipelines, no debug exporter, headers from Secrets). This runs the
// pinned collector image's own `validate` command on the config it renders
// for three value sets:
//
//   none     no exporter: the traces pipeline exports to nop
//   one      one OTLP/gRPC exporter for traces
//   all      an OTLP/gRPC and an OTLP/HTTP exporter (a header from a Secret,
//            TLS options, an extra setting) across traces, metrics and logs
//
// with mTLS off, the "all" set once more with otelCollector.mtls.enabled=true
// (the chart default, #3649: the gRPC receiver's tls block beside the
// exporters, with throwaway certificates mounted where the chart mounts
// cert-manager's), and on the compose stacks' copy,
// deploy/otel-collector-config.yaml. It also
// holds the compose copy's pipeline names to the chart's: both must name
// traces, metrics and logs.
//
// Needs docker, openssl and helm (the chart's dependencies built:
// deploy/helm/elitea/build-deps.sh). Runs with the runner's node; only the
// standard library.

import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { TLS_DIR, certificatePlan, extractImage } from "./otel-collector-mtls.mjs";

const SELF = fileURLToPath(import.meta.url);
// docker on the runner; OTEL_VALIDATE_CONTAINER_CLI=podman on a workstation.
const CLI = process.env.OTEL_VALIDATE_CONTAINER_CLI || "docker";
const ROOT = path.resolve(path.dirname(SELF), "..", "..");

/** The pipelines the chart renders with an exporter for every signal, and the compose copy names. */
export const PIPELINES = ["logs", "metrics", "traces"];

/** The header env var the "all" set's Secret header becomes (otel-collector.headerEnvName). */
export const HEADER_ENV = "OTELCOL_HEADER_VENDOR_0";

/** The value sets, as helm flags. */
export const VALUE_SETS = {
  none: [],
  one: [
    "--set-string", "otelCollector.exporters.backend.endpoint=tempo.example.invalid:4317",
    "--set", "otelCollector.exporters.backend.signals={traces}",
  ],
  all: [
    "--set-string", "otelCollector.exporters.tempo.endpoint=tempo.example.invalid:4317",
    "--set", "otelCollector.exporters.tempo.signals={traces}",
    "--set", "otelCollector.exporters.tempo.tls.insecure=true",
    "--set-string", "otelCollector.exporters.vendor.protocol=http",
    "--set-string", "otelCollector.exporters.vendor.endpoint=https://otlp.vendor.example.invalid",
    "--set", "otelCollector.exporters.vendor.signals={traces,metrics,logs}",
    "--set-string", "otelCollector.exporters.vendor.headers[0].name=Authorization",
    "--set-string", "otelCollector.exporters.vendor.headers[0].secretName=otlp-vendor",
    "--set-string", "otelCollector.exporters.vendor.headers[0].secretKey=authorization",
    "--set-string", "otelCollector.exporters.vendor.settings.compression=gzip",
  ],
};

/** The value sets validated a second time with the default mTLS on. */
export const MTLS_SETS = ["all"];

/**
 * The chart render of one value set: the render tests' base values plus the
 * set. `mtls` renders the default otelCollector.mtls.enabled=true (with the
 * cert-manager API it needs) instead of plaintext.
 */
export function helmArgs(chartDir, testsDir, set, template, { mtls = false } = {}) {
  return [
    "template", "elitea", chartDir, "-n", "elitea",
    "-f", path.join(testsDir, "fixtures", "features-off.yaml"),
    "--set-string", "llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1",
    "--set-string", "llmGateway.egressPosture=public-unrestricted",
    "--set", "networkPolicies.main.noExternalIngress=true",
    // Plaintext for the plain sets; the "-mtls" pass renders the default
    // otelCollector.mtls.enabled=true (#3649), validated with certificate
    // files mounted (validateArgs). otel-collector-mtls.mjs proves the
    // receiver enforces it.
    ...(mtls ? ["--set", "otelCollector.mtls.enabled=true", "--api-versions", "cert-manager.io/v1"]
      : ["--set", "otelCollector.mtls.enabled=false"]),
    ...VALUE_SETS[set],
    "--show-only", `templates/otelCollector/${template}.yaml`,
  ];
}

/** The collector config out of the rendered ConfigMap: the block scalar, de-indented. */
export function configBlock(configMapYaml) {
  const lines = configMapYaml.split("\n");
  const start = lines.findIndex((l) => /^\s+otel-collector-config\.yaml: \|[-+]?\s*$/.test(l));
  if (start < 0) throw new Error("the rendered ConfigMap has no otel-collector-config.yaml block");
  const keyIndent = lines[start].match(/^\s*/)[0].length;
  const body = [];
  for (const line of lines.slice(start + 1)) {
    if (line.trim() === "") { body.push(""); continue; }
    const indent = line.match(/^\s*/)[0].length;
    if (indent <= keyIndent) break;
    body.push(line);
  }
  const strip = Math.min(...body.filter((l) => l.trim()).map((l) => l.match(/^\s*/)[0].length));
  return body.map((l) => l.slice(strip)).join("\n").trimEnd() + "\n";
}

/**
 * The keys of a block mapping at `keyPath` (["service", "pipelines"]) in a
 * block-style YAML document, by indentation: enough for the chart's toYaml
 * output and the hand-written compose copy, which never use flow style for
 * these mappings. Comments and blank lines are skipped.
 */
export function mappingKeys(yamlText, keyPath) {
  const lines = yamlText.split("\n").filter((l) => l.trim() && !l.trim().startsWith("#"));
  const indentOf = (l) => l.match(/^\s*/)[0].length;
  // The direct children of the mapping whose body starts at `from` and is
  // indented deeper than `parent`: [line index, key].
  const children = (from, parent) => {
    const out = [];
    let level = null;
    for (let i = from; i < lines.length; i += 1) {
      const indent = indentOf(lines[i]);
      if (indent <= parent) break;
      level ??= indent;
      if (indent !== level) continue;
      const match = lines[i].trim().match(/^([A-Za-z0-9_/-]+):/);
      if (match) out.push([i, match[1]]);
    }
    return out;
  };
  let from = 0;
  let parent = -1;
  for (const key of keyPath) {
    const found = children(from, parent).find(([, name]) => name === key);
    if (!found) return null;
    parent = indentOf(lines[found[0]]);
    from = found[0] + 1;
  }
  return children(from, parent).map(([, name]) => name).sort();
}

/** The problems with one rendered config. */
export function renderProblems(set, config) {
  const problems = [];
  const exporters = mappingKeys(config, ["exporters"]) ?? [];
  const pipelines = mappingKeys(config, ["service", "pipelines"]) ?? [];
  if (exporters.includes("debug") || /^\s*- debug\s*$/m.test(config)) problems.push(`${set}: the debug exporter is in the rendered config`);
  if (!pipelines.includes("traces")) problems.push(`${set}: no traces pipeline`);
  if (set === "none" && !exporters.includes("nop")) problems.push("none: the traces pipeline has no nop exporter");
  const base = set.replace(/-mtls$/, "");
  if (set.endsWith("-mtls") && !/client_ca_file: \/etc\/otel-collector-tls\/ca\.crt/.test(config)) {
    problems.push(`${set}: the gRPC receiver has no client_ca_file`);
  }
  if (base === "all" && JSON.stringify(pipelines) !== JSON.stringify(PIPELINES)) {
    problems.push(`${set}: pipelines are ${JSON.stringify(pipelines)}, want ${JSON.stringify(PIPELINES)}`);
  }
  if (base === "all" && !config.includes(`\${env:${HEADER_ENV}}`)) problems.push(`${set}: the header is not the env reference \${env:${HEADER_ENV}}`);
  return problems;
}

/** The compose copy's pipeline names against the chart's. */
export function composeProblems(composeConfig) {
  const names = mappingKeys(composeConfig, ["service", "pipelines"]);
  if (JSON.stringify(names) !== JSON.stringify(PIPELINES)) {
    return [`deploy/otel-collector-config.yaml names pipelines ${JSON.stringify(names)}, the chart ${JSON.stringify(PIPELINES)}`];
  }
  return [];
}

/** The container run of `validate` on one config file; `certsDir` is mounted where the chart mounts the collector's Secret. */
export function validateArgs(image, configFile, certsDir) {
  return ["run", "--rm", "-e", `${HEADER_ENV}=Bearer validate-only`,
    "-v", `${configFile}:/etc/otel-collector-config.yaml:ro`,
    ...(certsDir ? ["-v", `${certsDir}:${TLS_DIR}:ro`] : []),
    image, "validate", "--config=/etc/otel-collector-config.yaml"];
}

function run(cmd, args, opts = {}) {
  const r = spawnSync(cmd, args, { encoding: "utf8", ...opts });
  if (r.error) throw r.error;
  return r;
}

function must(cmd, args) {
  const r = run(cmd, args);
  if (r.status !== 0) throw new Error(`${cmd} ${args.join(" ")} failed (${r.status}):\n${r.stderr}${r.stdout}`);
  return r.stdout;
}

function main() {
  const chartDir = path.join(ROOT, "deploy", "helm", "elitea");
  const testsDir = path.join(ROOT, "deploy", "helm", "tests");
  const image = extractImage(must("helm", helmArgs(chartDir, testsDir, "none", "deployment")));
  const work = fs.mkdtempSync(path.join(os.tmpdir(), "otel-validate-"));
  const problems = [];
  try {
    const configs = {};
    for (const set of Object.keys(VALUE_SETS)) {
      configs[set] = configBlock(must("helm", helmArgs(chartDir, testsDir, set, "configmap")));
      problems.push(...renderProblems(set, configs[set]));
    }
    for (const set of MTLS_SETS) {
      const name = `${set}-mtls`;
      configs[name] = configBlock(must("helm", helmArgs(chartDir, testsDir, set, "configmap", { mtls: true })));
      problems.push(...renderProblems(name, configs[name]));
    }
    // Throwaway certificates in cert-manager's Secret layout, for the -mtls configs.
    const certs = path.join(work, "certs");
    fs.mkdirSync(certs);
    for (const step of certificatePlan(certs)) {
      if (Array.isArray(step)) must(step[0], step[1]);
      else { fs.writeFileSync(step.ext[0], step.ext[1]); must(step.cmd[0], step.cmd[1]); }
    }
    for (const f of fs.readdirSync(certs)) fs.chmodSync(path.join(certs, f), 0o644);
    const compose = fs.readFileSync(path.join(ROOT, "deploy", "otel-collector-config.yaml"), "utf8");
    problems.push(...composeProblems(compose));
    configs.compose = compose;
    for (const [name, config] of Object.entries(configs)) {
      const file = path.join(work, `${name}.yaml`);
      fs.writeFileSync(file, config, { mode: 0o644 });
      const r = run(CLI, validateArgs(image, file, name.endsWith("-mtls") ? certs : undefined), { timeout: 120_000 });
      if (r.status === 0) {
        console.log(`otel-collector-validate: ${name}: valid`);
      } else {
        problems.push(`${name}: ${image} validate refused the config (exit ${r.status ?? "timeout"}):\n${r.stdout ?? ""}${r.stderr ?? ""}\n---- config ----\n${config}`);
      }
    }
  } finally {
    fs.rmSync(work, { recursive: true, force: true });
  }
  if (problems.length) {
    for (const p of problems) console.error(`otel-collector-validate: ${p}`);
    process.exitCode = 1;
    return;
  }
  console.log("otel-collector-validate: every rendered config and the compose copy validate; pipeline names agree");
}

if (process.argv[1] === SELF) {
  try {
    main();
  } catch (error) {
    console.error(`otel-collector-validate: ${error.message}`);
    process.exitCode = 1;
  }
}
