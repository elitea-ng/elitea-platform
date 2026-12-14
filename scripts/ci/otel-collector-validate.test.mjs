// The pure parts of otel-collector-validate.mjs: the value sets it renders,
// how it reads the rendered config, and the checks it makes before the
// collector's own `validate` runs. The docker run is the CI job (helm-lint.yml,
// otel-collector-validate).

import assert from "node:assert/strict";
import { test } from "node:test";

import * as validate from "./otel-collector-validate.mjs";

// What the chart renders for the "all" set (toYaml: sorted keys, block lists).
const ALL = `exporters:
  otlp_grpc/tempo:
    endpoint: tempo.example.invalid:4317
    tls:
      insecure: true
  otlp_http/vendor:
    compression: gzip
    endpoint: https://otlp.vendor.example.invalid
    headers:
      Authorization: \${env:OTELCOL_HEADER_VENDOR_0}
processors:
  batch: {}
  memory_limiter:
    check_interval: 1s
receivers:
  otlp:
    protocols:
      grpc:
        endpoint: 0.0.0.0:4317
service:
  pipelines:
    logs:
      exporters:
      - otlp_http/vendor
      processors:
      - memory_limiter
      - batch
      receivers:
      - otlp
    metrics:
      exporters:
      - otlp_http/vendor
    traces:
      exporters:
      - otlp_grpc/tempo
      - otlp_http/vendor
`;

const NONE = `exporters:
  nop: {}
service:
  pipelines:
    traces:
      exporters:
      - nop
`;

test("configBlock de-indents the ConfigMap's block", () => {
  const configMap = `data:\n  otel-collector-config.yaml: |\n    exporters:\n      nop: {}\n\n    service:\n      pipelines: {}\n`;
  assert.equal(validate.configBlock(configMap), "exporters:\n  nop: {}\n\nservice:\n  pipelines: {}\n");
  assert.throws(() => validate.configBlock("kind: ConfigMap\n"), /no otel-collector-config\.yaml/);
});

test("mappingKeys reads direct children only, at any depth of the path", () => {
  assert.deepEqual(validate.mappingKeys(ALL, ["service", "pipelines"]), ["logs", "metrics", "traces"]);
  // The pipelines' own `exporters:` lists are not the top-level mapping.
  assert.deepEqual(validate.mappingKeys(ALL, ["exporters"]), ["otlp_grpc/tempo", "otlp_http/vendor"]);
  assert.equal(validate.mappingKeys(ALL, ["extensions"]), null);
  const compose = "# comment\nservice:\n  pipelines:\n    traces:\n      exporters: [debug]\n    logs:\n      exporters: [debug]\n";
  assert.deepEqual(validate.mappingKeys(compose, ["service", "pipelines"]), ["logs", "traces"]);
});

test("renderProblems accepts the chart's renders", () => {
  assert.deepEqual(validate.renderProblems("all", ALL), []);
  assert.deepEqual(validate.renderProblems("none", NONE), []);
});

test("renderProblems refuses a debug exporter in any pipeline", () => {
  const withDebug = NONE.replace("  nop: {}", "  debug:\n    verbosity: detailed\n  nop: {}").replace("      - nop", "      - nop\n      - debug");
  assert.ok(validate.renderProblems("none", withDebug).some((p) => /debug exporter/.test(p)));
});

test("renderProblems wants three pipelines and the header as an env reference for the all set", () => {
  const twoPipelines = ALL.replace(/ {4}metrics:\n {6}exporters:\n {6}- otlp_http\/vendor\n/, "");
  assert.ok(validate.renderProblems("all", twoPipelines).some((p) => /pipelines are/.test(p)));
  const inline = ALL.replace("${env:OTELCOL_HEADER_VENDOR_0}", "Bearer literal");
  assert.ok(validate.renderProblems("all", inline).some((p) => /env reference/.test(p)));
});

test("renderProblems wants nop when no exporter is set", () => {
  assert.ok(validate.renderProblems("none", "exporters: {}\nservice:\n  pipelines:\n    traces: {}\n").some((p) => /nop/.test(p)));
});

test("composeProblems holds the compose copy's pipeline names to the chart's", () => {
  const compose = "service:\n  pipelines:\n    traces:\n      exporters: [debug]\n    metrics:\n      exporters: [debug]\n    logs:\n      exporters: [debug]\n";
  assert.deepEqual(validate.composeProblems(compose), []);
  assert.equal(validate.composeProblems("service:\n  pipelines:\n    traces: {}\n").length, 1);
});

test("the value sets: none sets nothing, one a single traces exporter, all three signals with a Secret header", () => {
  assert.deepEqual(validate.VALUE_SETS.none, []);
  assert.ok(validate.VALUE_SETS.one.includes("otelCollector.exporters.backend.signals={traces}"));
  assert.ok(validate.VALUE_SETS.all.includes("otelCollector.exporters.vendor.signals={traces,metrics,logs}"));
  assert.ok(validate.VALUE_SETS.all.includes("otelCollector.exporters.vendor.headers[0].secretName=otlp-vendor"));
  // No header value is ever given inline.
  assert.ok(!validate.VALUE_SETS.all.some((arg) => /headers\[0\]\.value=/.test(arg)));
});

test("helmArgs renders the chosen set and template", () => {
  const args = validate.helmArgs("/chart", "/tests", "one", "configmap");
  assert.equal(args.at(-1), "templates/otelCollector/configmap.yaml");
  assert.ok(args.includes("otelCollector.exporters.backend.endpoint=tempo.example.invalid:4317"));
});

test("helmArgs renders plaintext by default and the default mTLS on request", () => {
  const plain = validate.helmArgs("/chart", "/tests", "all", "configmap");
  assert.ok(plain.includes("otelCollector.mtls.enabled=false"));
  assert.ok(!plain.includes("cert-manager.io/v1"));
  const mtls = validate.helmArgs("/chart", "/tests", "all", "configmap", { mtls: true });
  assert.ok(mtls.includes("otelCollector.mtls.enabled=true"));
  assert.ok(mtls.includes("cert-manager.io/v1"));
  assert.ok(!mtls.includes("otelCollector.mtls.enabled=false"));
  assert.deepEqual(validate.MTLS_SETS, ["all"]);
});

test("renderProblems requires client_ca_file on an -mtls config", () => {
  const config = "exporters:\n  nop: {}\nservice:\n  pipelines:\n    traces:\n      exporters: [nop]\n";
  assert.ok(validate.renderProblems("none-mtls", config).some((p) => /client_ca_file/.test(p)));
  const withTls = config + "receivers:\n  otlp:\n    protocols:\n      grpc:\n        tls:\n          client_ca_file: /etc/otel-collector-tls/ca.crt\n";
  assert.ok(!validate.renderProblems("none-mtls", withTls).some((p) => /client_ca_file/.test(p)));
});

test("validateArgs mounts the certificates only when given", () => {
  assert.ok(!validate.validateArgs("img:1", "/w/all.yaml").some((a) => a.includes("/etc/otel-collector-tls")));
  assert.ok(validate.validateArgs("img:1", "/w/all.yaml", "/w/certs").includes("/w/certs:/etc/otel-collector-tls:ro"));
});

test("validateArgs runs the image's validate command on the mounted config", () => {
  const args = validate.validateArgs("otel/opentelemetry-collector-contrib:0.166.0", "/w/all.yaml");
  assert.deepEqual(args.slice(-3), ["otel/opentelemetry-collector-contrib:0.166.0", "validate", "--config=/etc/otel-collector-config.yaml"]);
  assert.ok(args.includes("/w/all.yaml:/etc/otel-collector-config.yaml:ro"));
});
