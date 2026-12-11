// Scenarios for check-gateway-no-master-key.mjs. The workflow step runs the
// check against the repository itself, so no scenario here repeats that scan.

import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";

import { main } from "./check-gateway-no-master-key.mjs";

function tree(t, files) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "gateway-key-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  for (const [name, text] of Object.entries(files)) {
    fs.mkdirSync(path.dirname(path.join(root, name)), { recursive: true });
    fs.writeFileSync(path.join(root, name), text);
  }
  return [root, Object.keys(files)];
}

function run(root, files) {
  const lines = [];
  return [main(root, (line) => lines.push(line), files), lines.join("\n")];
}

test("the key on the gateway compose service is a violation, on elitea-main it is not", (t) => {
  const [root, files] = tree(t, {
    "deploy/docker-compose.x.yml": [
      "services:",
      "  elitea-llm-gateway:",
      "    environment:",
      '      SECRETS_MASTER_KEY: "${SECRETS_MASTER_KEY:-}"',
      "  elitea-main:",
      "    environment:",
      '      SECRETS_MASTER_KEY: "${SECRETS_MASTER_KEY:-}"',
      "",
    ].join("\n"),
  });
  const [code, out] = run(root, files);
  assert.equal(code, 1);
  assert.match(out, /docker-compose\.x\.yml:4: SECRETS_MASTER_KEY is given to the LLM gateway/);
  assert.doesNotMatch(out, /:7:/);
});

test("the opt-out, the list form and a native process entry are read too", (t) => {
  const [root, files] = tree(t, {
    "deploy/docker-compose.y.yml": "services:\n  gw-llm-gateway:\n    environment:\n      - ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS=true\n",
    "deploy/native/stack.mjs": 'x = [{\n  name: "elitea-llm-gateway",\n  env: {\n    SECRETS_MASTER_KEY: d("K", ""),\n  },\n}];\n',
  });
  const [code, out] = run(root, files);
  assert.equal(code, 1);
  assert.match(out, /docker-compose\.y\.yml:4: ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS/);
  assert.match(out, /stack\.mjs:4: SECRETS_MASTER_KEY/);
});

test("a values file is read under llmGateway only; comments and other blocks pass", (t) => {
  const [root, files] = tree(t, {
    "deploy/kind/values-kind.yaml": "main:\n  secrets:\n    SECRETS_MASTER_KEY: {}\nllmGateway:\n  # SECRETS_MASTER_KEY is gone\n  secrets:\n    SECRETS_MASTER_KEY: {}\n",
  });
  const [code, out] = run(root, files);
  assert.equal(code, 1);
  assert.match(out, /values-kind\.yaml:7:/);
  assert.doesNotMatch(out, /:3:|:5:/);
});

test("a gateway-named x- fragment is read too", (t) => {
  const [root, files] = tree(t, {
    "deploy/docker-compose.w.yml": "x-gateway-env: &gw\n  SECRETS_MASTER_KEY: x\nservices:\n  a:\n    image: i\n",
  });
  const [code, out] = run(root, files);
  assert.equal(code, 1);
  assert.match(out, /docker-compose\.w\.yml:2:/);
});

test("a clean tree passes, and an empty one fails", (t) => {
  const [root, files] = tree(t, {
    "deploy/docker-compose.z.yml": "services:\n  elitea-llm-gateway:\n    environment:\n      GATEWAY_IDENTITY_SECRET: x\n",
  });
  assert.equal(run(root, files)[0], 0);
  assert.equal(run(root, [])[0], 1);
});
