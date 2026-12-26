import assert from "node:assert/strict";
import { test } from "node:test";
import { changeLine } from "../src/agents/report.ts";

test("a change line hides text that looks like a credential, whatever the server sent", () => {
  const line = changeLine({ path: "instructions", before: "use ghp_abcdefghijklmnopqrstuvwxyz0123456789 here", after: { note: "Bearer abcdefghijklmnopqrstuvwxyz012345" } });
  assert.doesNotMatch(line, /ghp_|Bearer abc/);
  assert.match(line, /\(hidden\)/);
  assert.match(changeLine({ path: "welcome_message", before: "hello", after: "hi" }), /"hello" -> "hi"/);
});
