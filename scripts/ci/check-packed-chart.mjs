#!/usr/bin/env node
// The published copy of the chart renders what the source renders (#4995).
//
//   node scripts/ci/check-packed-chart.mjs [--workflow .github/workflows/helm-lint.yml]
//
// pack-chart.mjs takes the Go template comments out of the copy of the chart
// that publish.yml packages. This proves, on every pull request that touches
// the chart, that nothing else changed: for every values file and fixture
// that helm-lint.yml renders (the cases below), it asks Helm for the release
// of the source and of the packed copy (`helm template`, no
// cluster) and compares the rendered manifests (hooks included) byte for byte, and the
// notes of the kind installation. It also compares every file outside templates/.
//
// It fails when it compared nothing: no case, a case that rendered no
// manifest, a packer that removed no comment, or a values file or fixture
// that helm-lint.yml renders and no case here covers (a new file there must
// be added here). Needs helm and node; the chart's dependencies built
// (deploy/helm/elitea/build-deps.sh).

import { execFile } from "node:child_process";
import { mkdtempSync, readFileSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import { packChart } from "./pack-chart.mjs";

const run = promisify(execFile);
const HERE = fileURLToPath(new URL(".", import.meta.url));
const REPO = resolve(HERE, "../..");

const ELITEA = "deploy/helm/elitea";
const SANDBOX = "deploy/helm/elitea-sandbox-runtime";
const V = (name) => ["-f", `${ELITEA}/${name}`];
const F = (name) => ["-f", `deploy/helm/tests/fixtures/${name}`];
const GATEWAY = ["--set-string", "llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://ci-render-only.example.invalid/llm/v1"];
const PUBLIC = [...GATEWAY, "--set-string", "llmGateway.egressPosture=public-unrestricted"];
// The matrix `values` of the template job in helm-lint.yml.
const STAGING = [...V("values-staging.yaml"), ...F("network-peers.yaml"), ...PUBLIC];

/** One render each: what helm-lint.yml renders, by the same values. */
export const CASES = [
  { name: "default (staging)", chart: ELITEA, args: STAGING },
  {
    name: "toggles",
    chart: ELITEA,
    args: [
      ...V("values-standalone.yaml"), ...F("network-peers.yaml"), ...GATEWAY,
      "--set-string", "llmGateway.egressPosture=allowlist",
      "--set-string", "llmGateway.env.GATEWAY_EGRESS_ALLOWLIST=ci-render-only.example.invalid:8000",
      "--set", "main.autoscaling.enabled=false", "--set", "main.podDisruptionBudget.enabled=false",
      "--set", "web.autoscaling.enabled=true", "--set", "otelCollector.enabled=false",
    ],
  },
  {
    name: "standalone capability + egress proxy",
    chart: ELITEA,
    args: [...V("values-standalone.yaml"), ...F("network-peers.yaml"), ...PUBLIC, "--set", "main.autoscaling.maxReplicas=3", ...F("egress-proxy-values.yaml")],
  },
  { name: "auth-minimal", chart: ELITEA, args: [...V("values-auth-minimal.yaml"), ...F("network-peers.yaml"), ...PUBLIC] },
  { name: "GKE example", chart: ELITEA, args: [...V("values-gke.yaml"), ...F("gke-operator-values.yaml")] },
  { name: "NATS HA over staging", chart: ELITEA, args: [...STAGING, ...V("values-nats-ha.yaml")] },
  { name: "shipped defaults", chart: ELITEA, args: F("operator-values.yaml") },
  { name: "Qdrant HA", chart: ELITEA, args: [...F("operator-values.yaml"), ...V("values-qdrant-ha.yaml")] },
  {
    name: "cloud executor on GKE",
    chart: ELITEA,
    args: [...V("values-gke.yaml"), ...F("gke-operator-values.yaml"), ...V("values-cloud-executor-gke.yaml"), ...F("cloud-executor-gke-operator-values.yaml")],
  },
  { name: "features off", chart: ELITEA, args: [...F("operator-values.yaml"), ...F("features-off.yaml")] },
  { name: "kind installation", chart: ELITEA, notes: true, args: ["-f", "deploy/kind/values-kind.yaml"] },
  { name: "sandbox runtime installer (default)", chart: SANDBOX, args: [] },
  { name: "sandbox runtime installer (containerd)", chart: SANDBOX, args: ["--set", "mode=containerd", "--set-string", "runtimeClass.overhead.cpu=100m"] },
];

/** The values files and fixtures a workflow renders: deploy/helm/... paths. */
export function referencedFiles(workflowText) {
  const found = workflowText.match(/deploy\/helm\/(?:elitea\/values-[a-z0-9-]+\.yaml|tests\/fixtures\/[A-Za-z0-9._-]+\.yaml)/g) ?? [];
  return [...new Set(found)].sort();
}

/** The same paths, as the cases use them. */
export function usedFiles(cases) {
  const used = new Set();
  for (const c of cases) {
    c.args.forEach((a, i) => {
      if (c.args[i - 1] === "-f") used.add(a);
    });
  }
  return used;
}

/** Workflow files with no case, and cases with a file nothing renders. */
export function coverage(workflowText, cases) {
  const referenced = referencedFiles(workflowText);
  const used = usedFiles(cases);
  return { uncovered: referenced.filter((f) => !used.has(f)) };
}

function* walk(dir, base = dir) {
  for (const e of readdirSync(dir, { withFileTypes: true })) {
    const p = join(dir, e.name);
    if (e.isDirectory()) yield* walk(p, base);
    else yield p.slice(base.length + 1);
  }
}

/** The files outside templates/ that differ, appear or vanish. */
export function otherFilesDiffer(source, packed) {
  const names = (dir) => [...walk(dir)].filter((f) => !f.startsWith("templates/")).sort();
  const a = names(source);
  const b = names(packed);
  const problems = [];
  for (const f of new Set([...a, ...b])) {
    if (!a.includes(f)) problems.push(`${f}: only in the packed copy`);
    else if (!b.includes(f)) problems.push(`${f}: missing from the packed copy`);
    else if (Buffer.compare(readFileSync(join(source, f)), readFileSync(join(packed, f))) !== 0) problems.push(`${f}: differs`);
  }
  const templates = (dir) => [...walk(join(dir, "templates"))].sort().join("\n");
  if (templates(source) !== templates(packed)) problems.push("templates/: the list of files differs");
  return problems;
}

/** The notes and hooks of a `helm install --dry-run=client -o json`, for comparing. */
export function essence(releaseJson) {
  const r = JSON.parse(releaseJson);
  return JSON.stringify({ manifest: r.manifest ?? "", hooks: (r.hooks ?? []).map((h) => [h.path, h.manifest]), notes: r.info?.notes ?? "" });
}

// `helm template` is what helm-lint.yml runs (hooks included, NOTES.txt not),
// with the cert-manager API a default install declares. `notes` cases also
// ask for the release, which holds the notes: `helm install` has no
// --api-versions, so only a case that needs none can.
async function release(chart, args, notes) {
  const common = { cwd: REPO, maxBuffer: 256 * 1024 * 1024 };
  const { stdout } = await run("helm", ["template", "--api-versions", "cert-manager.io/v1", "ci-release", chart, ...args], common);
  if (!notes) return JSON.stringify({ template: stdout });
  const r = await run("helm", ["install", "ci-release", chart, "--dry-run=client", "--namespace", "ci", "-o", "json", ...args], common);
  return JSON.stringify({ template: stdout, release: essence(r.stdout) });
}

async function pool(items, size, fn) {
  const results = new Array(items.length);
  let next = 0;
  await Promise.all(
    Array.from({ length: Math.min(size, items.length) }, async () => {
      while (next < items.length) {
        const i = next++;
        results[i] = await fn(items[i]);
      }
    }),
  );
  return results;
}

async function main() {
  const wf = process.argv.indexOf("--workflow");
  const workflow = wf > 0 ? process.argv[wf + 1] : ".github/workflows/helm-lint.yml";
  const problems = [];

  const { uncovered } = coverage(readFileSync(resolve(REPO, workflow), "utf8"), CASES);
  for (const f of uncovered) problems.push(`${workflow} renders ${f} and no case of check-packed-chart.mjs does: add one`);

  const work = mkdtempSync(join(tmpdir(), "packed-chart-"));
  try {
    const packed = new Map();
    for (const chart of new Set(CASES.map((c) => c.chart))) {
      const stats = packChart(resolve(REPO, chart), join(work, chart.split("/").pop()));
      console.log(`${chart}: ${stats.removed} comments removed, ${stats.emptied} emptied, templates ${stats.bytesBefore} -> ${stats.bytesAfter} bytes`);
      if (!stats.removed) problems.push(`${chart}: the packer removed no comment: this proof would compare two equal copies`);
      problems.push(...otherFilesDiffer(resolve(REPO, chart), stats.dest).map((p) => `${chart}: ${p}`));
      packed.set(chart, stats.dest);
    }

    const results = await pool(CASES, 4, async (c) => {
      try {
        const [a, b] = await Promise.all([release(resolve(REPO, c.chart), c.args, c.notes), release(packed.get(c.chart), c.args, c.notes)]);
        return { c, ok: a === b, empty: JSON.parse(a).template.length < 200, bytes: a.length };
      } catch (e) {
        return { c, error: String(e.stderr || e.message).trim().split("\n").slice(-6).join("\n") };
      }
    });
    let compared = 0;
    for (const r of results) {
      if (r.error) problems.push(`${r.c.name}: helm failed: ${r.error}`);
      else if (r.empty) problems.push(`${r.c.name}: the render holds no manifest: nothing was compared`);
      else if (!r.ok) problems.push(`${r.c.name}: the packed copy renders other bytes than the source`);
      else {
        compared++;
        console.log(`same  ${r.c.name} (${r.bytes} bytes${r.c.notes ? ", notes included" : ""})`);
      }
    }
    if (compared < CASES.length) problems.push(`compared ${compared} of ${CASES.length} cases`);
    if (compared === 0) problems.push("nothing was compared");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }

  if (problems.length) {
    for (const p of problems) console.error(`::error::${p}`);
    process.exit(1);
  }
  console.log(`PASS: the packed chart renders the same bytes as the source in ${CASES.length} cases`);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) await main();
