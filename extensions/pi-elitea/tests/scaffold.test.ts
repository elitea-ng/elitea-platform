import assert from "node:assert/strict";
import { test } from "node:test";
import extension from "../index.ts";

/** A minimal stand-in for the extension API: the factory must not throw on it. */
const fakeApi = {
  registerTool: () => {},
    registerMessageRenderer: () => {},
  registerCommand: () => {},
  on: () => {},
  registerProvider: () => {},
  registerFlag: () => {},
  getFlag: () => undefined,
} as never;

test("scaffold: the extension is a default factory", () => {
  assert.equal(typeof extension, "function");
});

test("scaffold: the factory accepts the extension API and does not throw", () => {
  assert.doesNotThrow(() => extension(fakeApi));
});
