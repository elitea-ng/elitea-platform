import assert from "node:assert/strict";
import { test } from "node:test";
import { resolveConfigValue } from "../src/config-value.ts";

test("config value: literals pass through", () => {
  assert.deepEqual(resolveConfigValue("elitea_pat_abc", {}), { kind: "literal", value: "elitea_pat_abc" });
});

test("config value: $NAME and ${NAME} resolve from the environment", () => {
  assert.deepEqual(resolveConfigValue("$MY_PAT", { MY_PAT: "tok" }), { kind: "env", value: "tok" });
  assert.deepEqual(resolveConfigValue("Bearer ${MY_PAT}", { MY_PAT: "tok" }), { kind: "env", value: "Bearer tok" });
});

test("config value: an unset variable is reported by name, not stored", () => {
  assert.deepEqual(resolveConfigValue("$NOPE", {}), { kind: "missing-env", names: ["NOPE"] });
});

test("config value: $$ and $! are escapes for a literal $ and !", () => {
  assert.deepEqual(resolveConfigValue("a$$b", {}), { kind: "literal", value: "a$b" });
  assert.deepEqual(resolveConfigValue("$!x", {}), { kind: "literal", value: "!x" });
});

test("config value: !command is left to Pi", () => {
  assert.deepEqual(resolveConfigValue("!pass show elitea", {}), { kind: "command" });
});
