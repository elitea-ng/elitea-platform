// #3493: the author lock travels in the preparation request bytes, through
// the job decoder, to the preparer's integrity check. Offline: the injected
// preparer resolves a fixed lock and applies the real author-lock check to
// the options the job runner derived from the request bytes.
import { authorLockShape, decodeJob } from "./native_bundle.mjs";
import { runJavaScriptPreparation } from "./javascript_preparation_job.mjs";
import { checkAuthorLock } from "./prepare_javascript_code.mjs";

const encoder = new TextEncoder();
function assert(value, message = "Assertion failed") {
  if (!value) throw new Error(message);
}
async function rejects(fn) {
  try {
    await fn();
  } catch (error) {
    return error;
  }
  throw new Error("Expected a refusal");
}

const RESOLVED = {
  version: "5",
  npm: { "is-number@7.0.0": { integrity: "sha512-resolved" } },
};

function job(authorLock) {
  return {
    revision: 2,
    language: "typescript",
    source: 'import n from "npm:is-number@7.0.0"; export default n(1);',
    preparer_image_digest: "sha256:" + "a".repeat(64),
    policy_revision: "js-preparation-v2",
    timeout_seconds: 30,
    platform: { os: "linux", arch: "arm64", abi: "gnu" },
    execution_image_digest: "sha256:" + "b".repeat(64),
    execution_policy_revision: "js-offline-v2",
    packages: ["npm:is-number"],
    ...(authorLock === undefined ? {} : { author_lock: authorLock }),
  };
}

async function prepareFrom(request) {
  const workspace = await Deno.makeTempDir();
  const seen = [];
  try {
    await Deno.writeTextFile(`${workspace}/.elitea-code.json`, request);
    await runJavaScriptPreparation({
      workspace,
      platformCheck: () => true,
      prepare: (_cache, _source, _language, options) => {
        seen.push(options);
        checkAuthorLock(RESOLVED, options.authorLock);
        throw new Error("stop after the integrity check");
      },
    });
  } catch (error) {
    return { error, seen };
  } finally {
    await Deno.remove(workspace, { recursive: true });
  }
  return { error: null, seen };
}

Deno.test("the job decoder keeps the author lock in the worker's byte order", () => {
  const lock = {
    "https://jsr.io/@std/path/1.0.8/mod.ts": "c".repeat(64),
    "is-number@7.0.0": "sha512-resolved",
  };
  const bytes = encoder.encode(JSON.stringify(job(lock)));
  const decoded = decodeJob(bytes);
  assert(JSON.stringify(decoded.author_lock) === JSON.stringify(lock));
  // Keys out of byte order are not the worker's serialization.
  const reordered = JSON.stringify(job(lock)).replace(
    JSON.stringify(lock),
    JSON.stringify({
      "is-number@7.0.0": lock["is-number@7.0.0"],
      "https://jsr.io/@std/path/1.0.8/mod.ts": lock[
        "https://jsr.io/@std/path/1.0.8/mod.ts"
      ],
    }),
  );
  let refused = false;
  try {
    decodeJob(encoder.encode(reordered));
  } catch {
    refused = true;
  }
  assert(refused, "an unsorted lock decoded");
  for (
    const bad of [
      {},
      [],
      null,
      { "left-pad": "x" },
      { "a@1": "" },
      { "a@1": "two words" },
      { "a@1": 7 },
      { "a@1": "x".repeat(257) },
    ]
  ) {
    assert(!authorLockShape(bad), JSON.stringify(bad));
    let rejected = false;
    try {
      decodeJob(encoder.encode(JSON.stringify(job(bad))));
    } catch {
      rejected = true;
    }
    assert(rejected, JSON.stringify(bad));
  }
});

Deno.test("a hash mismatch in the request's author lock fails preparation (#3493)", async () => {
  const matching = await prepareFrom(
    JSON.stringify(job({ "is-number@7.0.0": "sha512-resolved" })),
  );
  assert(matching.seen.length === 1);
  assert(matching.seen[0].authorLock["is-number@7.0.0"] === "sha512-resolved");
  assert(matching.error?.message === "stop after the integrity check");

  for (
    const lock of [
      { "is-number@7.0.0": "sha512-changed" },
      { "is-number@7.0.1": "sha512-resolved" },
    ]
  ) {
    const mismatch = await prepareFrom(JSON.stringify(job(lock)));
    assert(mismatch.seen.length === 1);
    assert(
      /differs from the author lock/.test(mismatch.error?.message ?? ""),
      String(mismatch.error),
    );
  }

  // No lock in the request: the preparer gets none.
  const none = await prepareFrom(JSON.stringify(job()));
  assert(none.seen.length === 1 && !("authorLock" in none.seen[0]));
});

Deno.test("the Python job decoder keeps packages and the author lock", async () => {
  const { decodePreparationJob } = await import("./python_preparation_job.mjs");
  const python = {
    revision: 1,
    language: "python",
    source: "import numpy",
    preparer_image_digest: "sha256:" + "a".repeat(64),
    policy_revision: "python-v1",
    timeout_seconds: 30,
    packages: ["pypi:numpy"],
    author_lock: { "numpy@2.2.5": "d".repeat(64) },
  };
  const decoded = decodePreparationJob(
    encoder.encode(JSON.stringify(python)),
  );
  assert(JSON.stringify(decoded.packages) === '["pypi:numpy"]');
  assert(decoded.author_lock["numpy@2.2.5"] === "d".repeat(64));
});
