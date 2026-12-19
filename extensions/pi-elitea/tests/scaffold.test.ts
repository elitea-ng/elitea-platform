import assert from "node:assert/strict";
import { test } from "node:test";
import extension from "../index.ts";

test("scaffold: the extension loads and registers as a default factory", () => {
  assert.equal(typeof extension, "function");
});

test("scaffold: the factory accepts an ExtensionAPI without throwing", () => {
  assert.doesNotThrow(() => extension({} as never));
});
