import assert from "node:assert/strict";
import { test } from "node:test";
import { ApiError } from "../src/core/api.ts";
import { EXIT, NotSignedIn, Refused, Unsupported, failureOf } from "../src/failure.ts";
import { UsageError } from "../src/paths.ts";
import "../src/profile.ts";

test("exit codes: 0 to 6 and 130 keep their meaning, and 7 is only for a refusal", () => {
  assert.deepEqual(EXIT, { ok: 0, failed: 1, usage: 2, signedOut: 3, unsupported: 4, temporary: 5, pending: 6, refused: 7, interrupted: 130 });
  const code = (error: unknown) => failureOf(error).code;
  assert.equal(code(new UsageError("x")), 2);
  assert.equal(code(new NotSignedIn()), 3);
  assert.equal(code(new ApiError("unauthenticated", "401", 401)), 3);
  assert.equal(code(new Unsupported("x")), 4);
  assert.equal(code(new ApiError("upgrade-required", "426", 426)), 4);
  assert.equal(code(new ApiError("server", "503", 503)), 5);
  assert.equal(code(new ApiError("transport", "gone")), 5);
  assert.equal(code(new ApiError("rate-limit", "429", 429)), 5);
  assert.equal(code(new ApiError("not-found", "404", 404)), 1);
  assert.equal(code(new ApiError("conflict", "409", 409)), 1, "a server's conflict elsewhere is still a failure; only the agent files commands turn it into a refusal");
  assert.equal(code(new Error("x")), 1);
  assert.equal(code(new Error("Login cancelled")), 130);
  assert.equal(code(new Refused("x")), 7);
});
