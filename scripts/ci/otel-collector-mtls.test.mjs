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
  // The default-on switch takes effect only with an issuer (E8.6b3).
  assert.ok(args.includes("otelCollector.mtls.issuerRef.name=elitea-internal-ca"));
  // The accepted export is read from the debug exporter's log lines.
  assert.ok(args.includes("otelCollector.debug.enabled=true"));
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
  // A refusal case that printed nothing (exit 0, no alert) and left no server record proves nothing.
  assert.deepEqual(mtls.verdict(ok, { ...refused, none: "" }),
    ["the export without a client certificate has no recorded refusal (neither the collector's \"client didn't provide a certificate\" nor the client's \"certificate required\")"]);
  // The foreign certificate must be PRESENTED and refused, not left unsent.
  assert.deepEqual(mtls.verdict(ok, { ...refused, stranger: refused.none }),
    ["the export with a certificate from another CA has no recorded refusal as an untrusted certificate"]);
  assert.deepEqual(mtls.verdict(ok, { ...refused, trusted: "traces export: context deadline exceeded" }),
    ["telemetrygen reported an export failure with the trusted client certificate"]);
});

// What CI saw (#3306): in TLS 1.3 the client may report only a broken pipe.
const SERVER = {
  none: 'grpc: Server.Serve failed to create ServerTransport: connection error: desc = "ServerHandshake(\\"10.89.0.3:40466\\") failed: tls: client didn\'t provide a certificate"\n',
  stranger: 'grpc: Server.Serve failed to create ServerTransport: connection error: desc = "ServerHandshake(\\"10.89.0.4:59666\\") failed: tls: failed to verify certificate: x509: certificate signed by unknown authority"\n',
  trusted: "Traces\t{\"resource spans\": 1}\n",
};
const BROKEN_PIPE = "traces export: context deadline exceeded: rpc error: code = Unavailable desc = write tcp 10.89.0.3:54318->10.89.0.2:4317: write: broken pipe";
const RESET = "traces export: context deadline exceeded: rpc error: code = Unavailable desc = read tcp 10.89.0.4:1->10.89.0.2:4317: read: connection reset by peer";

test("verdict: a broken pipe on the client is a refusal when the collector logged the refused handshake", () => {
  const ok = `     -> service.name: Str(${mtls.SERVICES.trusted})\n`;
  const outputs = { none: BROKEN_PIPE, stranger: RESET, trusted: "traces generated\n" };
  assert.deepEqual(mtls.verdict(ok, outputs, SERVER), []);
  // Without the collector's record, a broken pipe proves nothing.
  assert.deepEqual(mtls.verdict(ok, outputs, { ...SERVER, none: "" }),
    ["the export without a client certificate has no recorded refusal (neither the collector's \"client didn't provide a certificate\" nor the client's \"certificate required\")"]);
  // "didn't provide" for the foreign case means its certificate was never presented.
  assert.deepEqual(mtls.verdict(ok, outputs, { ...SERVER, stranger: SERVER.none }),
    ["the export with a certificate from another CA has no recorded refusal as an untrusted certificate"]);
});

test("verdict: a no-certificate export that got through fails, whatever was logged", () => {
  const logs = `     -> service.name: Str(${mtls.SERVICES.trusted})\n     -> service.name: Str(${mtls.SERVICES.none})\n`;
  const outputs = { none: "traces generated\nstopping the exporter\n", stranger: RESET, trusted: "traces generated\n" };
  assert.deepEqual(mtls.verdict(logs, outputs, SERVER), ["the export WITHOUT a client certificate was accepted"]);
  // A handshake refused while the trusted client ran is a failure too.
  assert.deepEqual(mtls.verdict(`     -> service.name: Str(${mtls.SERVICES.trusted})\n`, outputs, { ...SERVER, none: SERVER.none, trusted: SERVER.none }),
    ["the collector refused a handshake while the trusted client exported"]);
});

test("withDebugLogs adds debug logs under service and refuses a config that sets telemetry", () => {
  const config = "receivers:\n  otlp: {}\nservice:\n  pipelines:\n    traces: {}\n";
  assert.equal(mtls.withDebugLogs(config),
    "receivers:\n  otlp: {}\nservice:\n  telemetry:\n    logs:\n      level: debug\n  pipelines:\n    traces: {}\n");
  assert.throws(() => mtls.withDebugLogs("service:\n  telemetry: {}\n"), /already sets service\.telemetry/);
  assert.throws(() => mtls.withDebugLogs("receivers: {}\n"), /no top-level service/);
});

test("exported matches the service name exactly, not a prefix", () => {
  assert.equal(mtls.exported("service.name: Str(otel-mtls-trusted-client-x)", "otel-mtls-trusted-client"), false);
  assert.equal(mtls.exported("service.name: Str(otel-mtls-trusted-client)", "otel-mtls-trusted-client"), true);
});
