#!/usr/bin/env node
// The collector refuses an OTLP export without a client certificate
// (ADR-0058 §11, E8.6b1, #2440).
//
// deploy/helm/tests/render-otel-collector-mtls.sh proves the chart RENDERS a
// tls block with client_ca_file. This proves the collector ENFORCES it: the
// pinned collector image (the chart's otelCollector.image) runs the config the
// chart renders with otelCollector.mtls.enabled=true, and the collector's own
// telemetrygen of the same version exports one span three times:
//
//   no client certificate                          must be refused
//   a client certificate from ANOTHER CA           must be refused
//   a client certificate signed by the chart's CA  must be accepted
//
// The certificates are throwaway ones openssl makes in a temporary directory,
// laid out the way cert-manager writes the Secret (tls.crt, tls.key, ca.crt).
// The foreign CA carries the SAME name as the chart's CA with another key: a
// Go client sends its certificate only when its issuer's name is one the
// server asks for, so a differently named CA would never be presented and the
// case would only repeat "no certificate". With the same name the client
// presents it, and the collector must refuse it on the signature.
//
// telemetrygen exits 0 whether or not its export went through, so its exit
// code proves nothing. Each case is decided on evidence instead:
//
//   accepted  its service.name is in the collector's log (the debug exporter,
//             detailed), telemetrygen reported no export error, and the
//             collector logged no failed handshake while it ran
//   refused   its service.name is NOT in the collector's log, and the refusal
//             is on record: the collector's own log of the failed handshake
//             (deterministic: "client didn't provide a certificate", or
//             "failed to verify certificate" for the foreign one, which also
//             proves the certificate was presented), or the TLS alert in
//             telemetrygen's output ("certificate required"; "bad
//             certificate" / "unknown certificate authority")
//
// The client's alert text alone is not enough to rely on: in TLS 1.3 the
// client finishes its side of the handshake before it reads the server's
// alert, so it may report only "broken pipe" or "connection reset by peer".
// The collector runs this test with debug logs (withDebugLogs) so its gRPC
// server logs each failed handshake; each case reads only the part of the
// collector's log written while that case's telemetrygen ran.
//
// The absence checks run AFTER the accepted export shows up, so the pipeline
// has flushed. On any failure the collector's log and every telemetrygen
// output are printed.
//
// Needs docker, openssl and helm (the chart's dependencies built:
// deploy/helm/elitea/build-deps.sh). Runs with the runner's node; only the
// standard library.

import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const SELF = fileURLToPath(import.meta.url);
// docker on the runner; OTEL_MTLS_CONTAINER_CLI=podman on a workstation.
const CLI = process.env.OTEL_MTLS_CONTAINER_CLI || "docker";
const ROOT = path.resolve(path.dirname(SELF), "..", "..");

// The host the exporters dial; the server certificate names it, as the chart's
// does (templates/otelCollector/certificates.yaml).
export const COLLECTOR_HOST = "elitea-otel-collector";
export const TLS_DIR = "/etc/otel-collector-tls";
export const SERVICES = {
  none: "otel-mtls-no-client-cert",
  stranger: "otel-mtls-foreign-ca",
  trusted: "otel-mtls-trusted-client",
};

// The chart render this test runs against: the render tests' base values plus
// the switch, with the cert-manager API declared (the chart refuses mTLS
// without it). otelCollector.debug.enabled puts the debug exporter on the
// traces pipeline (no default pipeline has it, E8.15): the accepted export is
// read from its log lines.
export function helmArgs(chartDir, testsDir, template) {
  return [
    "template", "elitea", chartDir, "-n", "elitea",
    "-f", path.join(testsDir, "fixtures", "features-off.yaml"),
    "--set-string", "llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1",
    "--set-string", "llmGateway.egressPosture=public-unrestricted",
    "--set", "networkPolicies.main.noExternalIngress=true",
    // On by default (E8.6b3); in effect with an issuer and the cert-manager
    // API. Stated anyway, so the proof does not hang on the default.
    "--set", "otelCollector.mtls.enabled=true",
    "--set-string", "otelCollector.mtls.issuerRef.name=elitea-internal-ca",
    "--set", "otelCollector.debug.enabled=true",
    "--api-versions", "cert-manager.io/v1",
    "--show-only", `templates/otelCollector/${template}.yaml`,
  ];
}

// The collector config out of the rendered ConfigMap: the block scalar under
// `otel-collector-config.yaml: |`, de-indented.
export function extractConfig(configMapYaml) {
  const lines = configMapYaml.split("\n");
  const start = lines.findIndex((l) => /^\s+otel-collector-config\.yaml: \|\s*$/.test(l));
  if (start < 0) throw new Error("the rendered ConfigMap has no otel-collector-config.yaml block");
  const keyIndent = lines[start].match(/^\s*/)[0].length;
  const body = [];
  for (const line of lines.slice(start + 1)) {
    if (line.trim() === "") { body.push(""); continue; }
    const indent = line.match(/^\s*/)[0].length;
    if (indent <= keyIndent) break;
    body.push(line);
  }
  const strip = Math.min(...body.filter((l) => l !== "").map((l) => l.match(/^\s*/)[0].length));
  const config = body.map((l) => l.slice(strip)).join("\n").trimEnd() + "\n";
  if (!/client_ca_file:/.test(config)) throw new Error("the rendered collector config has no client_ca_file");
  return config;
}

// The collector image of the rendered Deployment.
export function extractImage(deploymentYaml) {
  const match = deploymentYaml.match(/^\s+image:\s*"?([^"\s]+)"?\s*$/m);
  if (!match) throw new Error("the rendered collector Deployment names no image");
  return match[1];
}

// The telemetrygen image of the collector's release: same version, contrib repo.
export function telemetrygenImage(collectorImage) {
  const tag = collectorImage.split(":").pop();
  if (!/^\d+\.\d+\.\d+$/.test(tag)) throw new Error(`the collector image tag ${tag} is not a plain version`);
  return `ghcr.io/open-telemetry/opentelemetry-collector-contrib/telemetrygen:v${tag}`;
}

// openssl invocations, in order: the chart's CA, the collector's server pair
// signed by it (SAN = COLLECTOR_HOST), a trusted client, and a foreign CA with
// a client of its own. Server files use cert-manager's Secret layout.
export function certificatePlan(dir) {
  const p = (name) => path.join(dir, name);
  const ec = ["-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes"];
  const ca = (name, cn) => ["openssl", ["req", "-x509", ...ec, "-keyout", p(`${name}.key`), "-out", p(`${name}.crt`),
    "-days", "1", "-subj", `/CN=${cn}`, "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "keyUsage=critical,keyCertSign"]];
  const csr = (name, cn) => ["openssl", ["req", "-new", ...ec, "-keyout", p(`${name}.key`), "-out", p(`${name}.csr`), "-subj", `/CN=${cn}`]];
  const sign = (name, issuer, ext) => {
    const extFile = p(`${name}.ext`);
    return { ext: [extFile, ext], cmd: ["openssl", ["x509", "-req", "-in", p(`${name}.csr`), "-CA", p(`${issuer}.crt`),
      "-CAkey", p(`${issuer}.key`), "-CAcreateserial", "-out", p(`${name}.crt`), "-days", "1", "-extfile", extFile]] };
  };
  return [
    ca("ca", "elitea-internal-ca-test"),
    csr("tls", COLLECTOR_HOST),
    sign("tls", "ca", `subjectAltName=DNS:${COLLECTOR_HOST}\nextendedKeyUsage=serverAuth\n`),
    csr("client", "elitea-worker"),
    sign("client", "ca", "extendedKeyUsage=clientAuth\n"),
    // The impostor: the chart CA's name, another key (see the header).
    ca("foreign-ca", "elitea-internal-ca-test"),
    csr("foreign-client", "elitea-worker"),
    sign("foreign-client", "foreign-ca", "extendedKeyUsage=clientAuth\n"),
  ];
}

// One telemetrygen export of one span, over gRPC with TLS to the collector.
// `client` is undefined (no client certificate), or the file stem of a pair.
export function telemetrygenArgs({ service, client }) {
  const args = ["traces", "--otlp-endpoint", `${COLLECTOR_HOST}:4317`, "--ca-cert", "/certs/ca.crt",
    "--traces", "1", "--service", service];
  if (client) args.push("--mtls", "--client-cert", `/certs/${client}.crt`, "--client-key", `/certs/${client}.key`);
  return args;
}

// Whether the debug exporter logged a span of `service`.
export function exported(logs, service) {
  return new RegExp(`service\\.name: Str\\(${service.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\)`).test(logs);
}

// The test's one change to the rendered config: debug logs, so the collector's
// gRPC server logs every failed handshake. The pipelines, receivers and TLS
// block under test are untouched.
export function withDebugLogs(config) {
  if (!/^service:\n/m.test(config)) throw new Error("the rendered collector config has no top-level service:");
  if (/^ {2}telemetry:/m.test(config)) throw new Error("the rendered collector config already sets service.telemetry");
  return config.replace(/^service:\n/m, "service:\n  telemetry:\n    logs:\n      level: debug\n");
}

// The collector's own log of a refused handshake (gRPC server, debug).
export const SERVER_NO_CERTIFICATE = /ServerHandshake\([^)]*\) failed: tls: client didn't provide a certificate/;
export const SERVER_UNTRUSTED_CERTIFICATE = /ServerHandshake\([^)]*\) failed: tls: failed to verify certificate/;
export const SERVER_HANDSHAKE_FAILED = /ServerHandshake\([^)]*\) failed/;

// The TLS alerts the collector sends, as telemetrygen reports them.
export const NO_CERTIFICATE = /remote error: tls: certificate required/;
export const UNTRUSTED_CERTIFICATE = /remote error: tls: (bad certificate|unknown certificate authority)/;
// Any export failure telemetrygen reports.
export const EXPORT_FAILED = /traces export: |remote error: tls: |authentication handshake failed/;

// The verdict over the collector's whole log (once the trusted export showed
// up), each case's telemetrygen output and each case's slice of the collector
// log ({none, stranger, trusted} each).
export function verdict(logs, outputs, server = {}) {
  const problems = [];
  if (!exported(logs, SERVICES.trusted)) problems.push("the export with a trusted client certificate was not accepted");
  if (EXPORT_FAILED.test(outputs.trusted ?? "")) problems.push("telemetrygen reported an export failure with the trusted client certificate");
  if (SERVER_HANDSHAKE_FAILED.test(server.trusted ?? "")) problems.push("the collector refused a handshake while the trusted client exported");
  if (exported(logs, SERVICES.none)) problems.push("the export WITHOUT a client certificate was accepted");
  if (!SERVER_NO_CERTIFICATE.test(server.none ?? "") && !NO_CERTIFICATE.test(outputs.none ?? "")) {
    problems.push("the export without a client certificate has no recorded refusal (neither the collector's \"client didn't provide a certificate\" nor the client's \"certificate required\")");
  }
  if (exported(logs, SERVICES.stranger)) problems.push("the export with a certificate from another CA was accepted");
  if (!SERVER_UNTRUSTED_CERTIFICATE.test(server.stranger ?? "") && !UNTRUSTED_CERTIFICATE.test(outputs.stranger ?? "")) {
    problems.push("the export with a certificate from another CA has no recorded refusal as an untrusted certificate");
  }
  return problems;
}

function run(cmd, args, opts = {}) {
  const r = spawnSync(cmd, args, { encoding: "utf8", ...opts });
  if (r.error) throw r.error;
  return r;
}

function must(cmd, args, opts) {
  const r = run(cmd, args, opts);
  if (r.status !== 0) throw new Error(`${cmd} ${args.join(" ")} failed (${r.status}):\n${r.stderr}${r.stdout}`);
  return r.stdout;
}

const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

async function waitFor(what, probe, attempts = 60, everyMs = 1000) {
  for (let i = 0; i < attempts; i += 1) {
    if (probe()) return;
    await pause(everyMs);
  }
  throw new Error(`timed out waiting for ${what}`);
}

async function main() {
  const chartDir = path.join(ROOT, "deploy", "helm", "elitea");
  const testsDir = path.join(ROOT, "deploy", "helm", "tests");
  const config = extractConfig(must("helm", helmArgs(chartDir, testsDir, "configmap")));
  const image = extractImage(must("helm", helmArgs(chartDir, testsDir, "deployment")));
  const generator = telemetrygenImage(image);

  const work = fs.mkdtempSync(path.join(os.tmpdir(), "otel-mtls-"));
  const certs = path.join(work, "certs");
  fs.mkdirSync(certs);
  for (const step of certificatePlan(certs)) {
    if (Array.isArray(step)) must(step[0], step[1]);
    else { fs.writeFileSync(step.ext[0], step.ext[1]); must(step.cmd[0], step.cmd[1]); }
  }
  // Throwaway test keys: readable by the collector's uid 10001.
  for (const f of fs.readdirSync(certs)) fs.chmodSync(path.join(certs, f), 0o644);
  const configFile = path.join(work, "otel-collector-config.yaml");
  fs.writeFileSync(configFile, withDebugLogs(config), { mode: 0o644 });

  const suffix = `${process.pid}`;
  const network = `otel-mtls-${suffix}`;
  const collector = `otel-mtls-collector-${suffix}`;
  const cleanup = () => {
    run(CLI, ["rm", "-f", collector]);
    run(CLI, ["network", "rm", network]);
    fs.rmSync(work, { recursive: true, force: true });
  };
  const outputs = {};
  const server = {};
  let logs = () => "";
  // Everything the run saw, printed when it fails for any reason (a timeout
  // included), so the CI log says why.
  const dump = () => {
    console.error("---- collector log ----");
    console.error(logs());
    for (const [name, out] of Object.entries(outputs)) {
      console.error(`---- telemetrygen ${SERVICES[name]} ----`);
      console.error(out);
    }
  };
  try {
    must(CLI, ["network", "create", network]);
    must(CLI, ["run", "-d", "--name", collector, "--network", network, "--network-alias", COLLECTOR_HOST,
      "-v", `${configFile}:/etc/otel-collector-config.yaml:ro`, "-v", `${certs}:${TLS_DIR}:ro`,
      image, "--config=/etc/otel-collector-config.yaml"]);
    logs = () => { const r = run(CLI, ["logs", collector]); return `${r.stdout}${r.stderr}`; };
    await waitFor("the collector to start", () => /Everything is ready/.test(logs()));

    const exportOnce = (key, service, client) => {
      const before = logs().length;
      const name = `otel-mtls-gen-${service}-${suffix}`;
      const r = run(CLI, ["run", "--rm", "--name", name, "--network", network, "-v", `${certs}:/certs:ro`,
        generator, ...telemetrygenArgs({ service, client })], { timeout: 90_000 });
      run(CLI, ["rm", "-f", name]);
      // The exit code is reported, never trusted (see the header).
      console.log(`telemetrygen ${service}: exit ${r.status ?? "timeout"}`);
      outputs[key] = `${r.stdout ?? ""}${r.stderr ?? ""}`;
      // The collector log written while this case ran (the log only grows).
      server[key] = logs().slice(before);
    };
    exportOnce("none", SERVICES.none);
    exportOnce("stranger", SERVICES.stranger, "foreign-client");
    exportOnce("trusted", SERVICES.trusted, "client");
    await waitFor("the trusted export in the collector log", () => exported(logs(), SERVICES.trusted));

    const problems = verdict(logs(), outputs, server);
    if (problems.length) {
      for (const p of problems) console.error(`otel-collector-mtls: ${p}`);
      process.exitCode = 1;
      return;
    }
    console.log("otel-collector-mtls: refused without a client certificate and with a foreign one (both on record), accepted with the chart CA's");
  } catch (error) {
    process.exitCode = 1;
    console.error(`otel-collector-mtls: ${error.message}`);
  } finally {
    if (process.exitCode) dump();
    cleanup();
  }
}

if (process.argv[1] === SELF) {
  main().catch((error) => {
    console.error(`otel-collector-mtls: ${error.message}`);
    process.exitCode = 1;
  });
}
