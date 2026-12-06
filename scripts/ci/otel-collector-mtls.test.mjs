// The pure parts of otel-collector-mtls.mjs: what it reads from the chart
// render, the certificates it makes, the exports it runs and its verdict.
// The docker run itself is the CI job (helm-lint.yml, otel-collector-mtls).

import assert from "node:assert/strict";
import { test } from "node:test";

import * as mtls from "./otel-collector-mtls.mjs";

const CONFIGMAP = `---
# Source: elitea/templates/otelCollector/configmap.yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: elitea-otel-collector-config
data:
  otel-collector-config.yaml: |
    exporters:
      debug:
        verbosity: detailed
    receivers:
      otlp:
        protocols:
          grpc:
            endpoint: 0.0.0.0:4317
            tls:
              client_ca_file: /etc/otel-collector-tls/ca.crt

          http:
            endpoint: 0.0.0.0:4318
`;

test("extractConfig de-indents the ConfigMap's block and keeps blank lines inside it", () => {
  const config = mtls.extractConfig(CONFIGMAP);
  assert.match(config, /^exporters:\n {2}debug:/);
  assert.match(config, /\n {6}grpc:\n {8}endpoint: 0\.0\.0\.0:4317\n {8}tls:\n {10}client_ca_file: \/etc\/otel-collector-tls\/ca\.crt\n\n {6}http:/);
  assert.ok(config.endsWith("4318\n"));
});

test("extractConfig refuses a config without client_ca_file (mTLS not rendered)", () => {
  assert.throws(() => mtls.extractConfig(CONFIGMAP.replace(/ +tls:\n +client_ca_file:[^\n]*\n/, "")), /client_ca_file/);
});

test("extractConfig refuses a render without the config block", () => {
  assert.throws(() => mtls.extractConfig("kind: ConfigMap\ndata: {}\n"), /no otel-collector-config\.yaml/);
});

test("extractImage and telemetrygenImage pin the generator to the collector's release", () => {
  const image = mtls.extractImage(`spec:\n  containers:\n    - name: otel-collector\n      image: "otel/opentelemetry-collector-contrib:0.114.0"\n`);
  assert.equal(image, "otel/opentelemetry-collector-contrib:0.114.0");
  assert.equal(mtls.telemetrygenImage(image), "ghcr.io/open-telemetry/opentelemetry-collector-contrib/telemetrygen:v0.114.0");
  assert.throws(() => mtls.telemetrygenImage("otel/opentelemetry-collector-contrib:latest"), /not a plain version/);
  assert.throws(() => mtls.extractImage("kind: Deployment\n"), /names no image/);
});

test("helmArgs renders with the switch on and the cert-manager API declared", () => {
  const args = mtls.helmArgs("/chart", "/tests", "configmap");
  assert.ok(args.includes("otelCollector.mtls.enabled=true"));
  assert.equal(args[args.indexOf("--api-versions") + 1], "cert-manager.io/v1");
  assert.equal(args.at(-1), "templates/otelCollector/configmap.yaml");
});

test("certificatePlan: the server pair names the dialled host, the clients are client-auth, one from a foreign CA", () => {
  const plan = mtls.certificatePlan("/w");
  const exts = plan.filter((s) => !Array.isArray(s));
  assert.equal(exts.length, 3);
  const [server, client, foreign] = exts;
  assert.match(server.ext[1], new RegExp(`DNS:${mtls.COLLECTOR_HOST}`));
  assert.match(server.ext[1], /serverAuth/);
  assert.ok(server.cmd[1].includes("/w/tls.crt") && server.cmd[1].includes("/w/ca.crt"));
  assert.match(client.ext[1], /clientAuth/);
  assert.ok(client.cmd[1].includes("/w/ca.key"));
  assert.ok(foreign.cmd[1].includes("/w/foreign-ca.key"), "the stranger is signed by the foreign CA");
  // The impostor CA has the chart CA's name, so a Go client presents its certificate.
  const subjects = plan.filter(Array.isArray).map(([, args]) => [args[args.indexOf("-keyout") + 1], args[args.indexOf("-subj") + 1]]);
  const subject = (key) => subjects.find(([k]) => k === key)[1];
  assert.equal(subject("/w/foreign-ca.key"), subject("/w/ca.key"));
  // cert-manager's Secret layout for the collector's mount.
  const files = plan.flatMap((s) => (Array.isArray(s) ? s[1] : s.cmd[1]));
  for (const f of ["/w/tls.crt", "/w/tls.key", "/w/ca.crt"]) assert.ok(files.includes(f), f);
});

test("telemetrygenArgs: TLS always, a client pair only when given", () => {
  const none = mtls.telemetrygenArgs({ service: "s" });
  assert.ok(none.includes("--ca-cert"));
  assert.ok(!none.includes("--mtls") && !none.includes("--client-cert"));
  assert.ok(!none.includes("--otlp-insecure"));
  const withPair = mtls.telemetrygenArgs({ service: "s", client: "client" });
  assert.deepEqual(withPair.slice(-5), ["--mtls", "--client-cert", "/certs/client.crt", "--client-key", "/certs/client.key"]);
});

test("verdict: accepted only with the trusted certificate, refusals proven by the TLS alert", () => {
  const line = (s) => `     -> service.name: Str(${s})\n`;
  const refused = {
    none: "traces export: rpc error: code = Unavailable desc = remote error: tls: certificate required",
    stranger: "traces export: rpc error: code = Unavailable desc = remote error: tls: bad certificate",
    trusted: "traces generated\nstopping the exporter\n",
  };
  const ok = line(mtls.SERVICES.trusted);
  assert.deepEqual(mtls.verdict(ok, refused), []);
  assert.deepEqual(mtls.verdict(ok, { ...refused, stranger: "remote error: tls: unknown certificate authority" }), []);
  assert.deepEqual(mtls.verdict("", refused), ["the export with a trusted client certificate was not accepted"]);
  assert.deepEqual(mtls.verdict(ok + line(mtls.SERVICES.none), refused),
    ["the export WITHOUT a client certificate was accepted"]);
  assert.deepEqual(mtls.verdict(ok + line(mtls.SERVICES.stranger), refused),
    ["the export with a certificate from another CA was accepted"]);
  // A refusal case that printed nothing (exit 0, no alert) proves nothing: it fails.
  assert.deepEqual(mtls.verdict(ok, { ...refused, none: "" }),
    ["the export without a client certificate was not refused with \"certificate required\""]);
  // The foreign certificate must be PRESENTED and refused, not left unsent.
  assert.deepEqual(mtls.verdict(ok, { ...refused, stranger: refused.none }),
    ["the export with a certificate from another CA was not refused as an untrusted certificate"]);
  assert.deepEqual(mtls.verdict(ok, { ...refused, trusted: "traces export: context deadline exceeded" }),
    ["telemetrygen reported an export failure with the trusted client certificate"]);
});

test("exported matches the service name exactly, not a prefix", () => {
  assert.equal(mtls.exported("service.name: Str(otel-mtls-trusted-client-x)", "otel-mtls-trusted-client"), false);
  assert.equal(mtls.exported("service.name: Str(otel-mtls-trusted-client)", "otel-mtls-trusted-client"), true);
});
