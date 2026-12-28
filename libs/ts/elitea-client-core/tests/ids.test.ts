import assert from "node:assert/strict";
import { test } from "node:test";
import { isObjectId, isOldNumberId, parseObjectId } from "../src/ids.ts";
import { PROJECT } from "./support/ids.ts";

test("an id is a GUID, in any case, and nothing else", () => {
  assert.equal(parseObjectId(PROJECT), PROJECT);
  assert.equal(parseObjectId(PROJECT.toUpperCase()), PROJECT);
  for (const bad of [7, "7", "07", 0, -1, 1.5, "", " ", null, undefined, {}, [], `${PROJECT}x`, ` ${PROJECT}`, "254d24d7d58243db8eba218657890e39"]) {
    assert.equal(parseObjectId(bad), null, String(bad));
    assert.equal(isObjectId(bad), false, String(bad));
  }
});

test("an old number is told from other bad input only for the message", () => {
  assert.equal(isOldNumberId(7), true);
  assert.equal(isOldNumberId("7"), true);
  assert.equal(isOldNumberId(" 42 "), true);
  for (const other of [0, "0", -3, 1.5, "", "abc", PROJECT, null, undefined]) assert.equal(isOldNumberId(other), false, String(other));
});
