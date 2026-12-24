// Unit tests for Wave 7D Node.js native execution adapter and resolve hooks.
import assert from "node:assert/strict";
import fs from "node:fs";
import moduleApi from "node:module";
import os from "node:os";
import path from "node:path";
import { spawnSync } from "node:child_process";
import { PassThrough } from "node:stream";
import test from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";
import { createResolveHook, executeNode, retainedNodePipeExchange } from "./node_native.mjs";
import { encodeFrame, LIMITS } from "./platform_client.mjs";

const HAS_REGISTER_HOOKS = typeof moduleApi.registerHooks === "function";

function makeTempDir() {
  return fs.mkdtempSync(path.join(os.tmpdir(), "elitea-node-native-test-"));
}

test(
  "executeNode runs JS/TS, isolates stdout, restores globals, and cleans scratch dir",
  { skip: !HAS_REGISTER_HOOKS && "Node runtime lacks module.registerHooks" },
  async () => {
    const scratch = makeTempDir();
    try {
      globalThis.elitea_state = { sentinel: true };
      const origLog = console.log;
      const origDebug = console.debug;
      const origTable = console.table;
      const origDir = console.dir;
      const origStdoutWrite = process.stdout.write.bind(process.stdout);
      const origStderrWrite = process.stderr.write.bind(process.stderr);
      let stdoutData = "";
      let stderrData = "";
      process.stdout.write = (chunk) => {
        stdoutData += String(chunk);
        return true;
      };
      process.stderr.write = (chunk) => {
        stderrData += String(chunk);
        return true;
      };
      let result;
      try {
        result = await executeNode(
          `import crypto from "node:crypto";
           export default async function(state) {
             console.log("debug-via-log");
             console.info("debug-via-info");
             console.debug("debug-via-debug");
             console.table([{ a: 1 }]);
             console.dir({ dirMarker: true });
             console.count("cnt");
             console.time("tm");
             console.timeEnd("tm");
             console.group("grp");
             console.groupEnd();
             return {
               doubled: state.value * 2,
               legacy: globalThis.alita_state.value,
               hashLen: crypto.createHash("sha256").update("ok").digest("hex").length,
             };
           }`,
          { value: 21 },
          "javascript",
          scratch,
        );
      } finally {
        process.stdout.write = origStdoutWrite;
        process.stderr.write = origStderrWrite;
      }
      assert.deepEqual(result, { doubled: 42, legacy: 21, hashLen: 64 });
      assert.equal(stdoutData, "");
      assert.match(stderrData, /debug-via-log/);
      assert.match(stderrData, /debug-via-info/);
      assert.match(stderrData, /debug-via-debug/);
      assert.match(stderrData, /dirMarker/);
      assert.match(stderrData, /cnt/);
      assert.match(stderrData, /tm/);
      assert.match(stderrData, /grp/);
      assert.equal(console.log, origLog);
      assert.equal(console.debug, origDebug);
      assert.equal(console.table, origTable);
      assert.equal(console.dir, origDir);
      assert.deepEqual(globalThis.elitea_state, { sentinel: true });
      assert.equal(fs.readdirSync(scratch).length, 0);

      // TypeScript native type stripping.
      const tsResult = await executeNode(
        `interface Input { n: number }
         export default (state: Input): { n: number } => ({ n: state.n + 1 });`,
        { n: 9 },
        "typescript",
        scratch,
      );
      assert.deepEqual(tsResult, { n: 10 });

      // Invalid results rejected.
      await assert.rejects(() => executeNode("export const x = 1;", {}, "javascript", scratch));
      await assert.rejects(() => executeNode("export default () => NaN;", {}, "javascript", scratch));
      await assert.rejects(() =>
        executeNode("export default () => 'x'.repeat(300000);", {}, "javascript", scratch),
      );
      assert.equal(fs.readdirSync(scratch).length, 0);
    } finally {
      delete globalThis.elitea_state;
      fs.rmSync(scratch, { recursive: true, force: true });
    }
  },
);

test(
  "executeNode maps declared npm:/jsr: packages, resolves transitive deps, and blocks escapes",
  { skip: !HAS_REGISTER_HOOKS && "Node runtime lacks module.registerHooks" },
  async () => {
    const scratch = makeTempDir();
    const nm = path.join(scratch, "node_modules");
    const outside = path.join(scratch, "outside.js");
    try {
      fs.writeFileSync(outside, "export default 'secret';\n");
      fs.mkdirSync(path.join(nm, "helper"), { recursive: true });
      fs.writeFileSync(
        path.join(nm, "helper", "package.json"),
        JSON.stringify({ name: "helper", version: "1.0.0", main: "index.js" }),
      );
      fs.writeFileSync(
        path.join(nm, "helper", "index.js"),
        "const path = require('path'); module.exports = { base: path.basename('/a/b.txt') };\n",
      );
      fs.mkdirSync(path.join(nm, "pkg"), { recursive: true });
      fs.writeFileSync(
        path.join(nm, "pkg", "package.json"),
        JSON.stringify({ name: "pkg", version: "1.0.0", main: "index.js" }),
      );
      fs.writeFileSync(
        path.join(nm, "pkg", "index.js"),
        "const h = require('helper'); module.exports = { helperBase: h.base };\n",
      );
      fs.mkdirSync(path.join(nm, "@jsr", "std__math"), { recursive: true });
      fs.writeFileSync(
        path.join(nm, "@jsr", "std__math", "package.json"),
        JSON.stringify({
          name: "@jsr/std__math",
          version: "1.0.0",
          type: "module",
          exports: { ".": "./index.js" },
        }),
      );
      fs.writeFileSync(
        path.join(nm, "@jsr", "std__math", "index.js"),
        "export const add = (a, b) => a + b;\n",
      );
      // Symlink escape inside node_modules.
      fs.mkdirSync(path.join(nm, "evil"), { recursive: true });
      fs.writeFileSync(
        path.join(nm, "evil", "package.json"),
        JSON.stringify({ name: "evil", version: "1.0.0", type: "module", main: "escape.js" }),
      );
      fs.symlinkSync(outside, path.join(nm, "evil", "escape.js"));

      const allowed = new Set(["npm:pkg@1.0.0", "jsr:@std/math@1.0.0", "npm:evil@1.0.0"]);
      const ok = await executeNode(
        `import pkg from "npm:pkg@1.0.0";
         import { add } from "jsr:@std/math@1.0.0";
         export default () => ({ base: pkg.helperBase, sum: add(3, 4) });`,
        {},
        "javascript",
        scratch,
        { allowedSpecs: allowed, nodeModulesRoot: nm },
      );
      assert.deepEqual(ok, { base: "b.txt", sum: 7 });

      // Undeclared npm:, jsr:, bare, remote schemes, file:, traversal, symlink escape ALL rejected.
      const forbidden = [
        'import x from "npm:other@1.0.0"; export default x;',
        'import x from "jsr:@std/other@1.0.0"; export default x;',
        'import x from "pkg"; export default x;',
        'import x from "https://example.com/evil.js"; export default x;',
        'import x from "http://example.com/evil.js"; export default x;',
        'import x from "data:text/javascript,export default 1"; export default x;',
        'import x from "blob:https://example.com/id"; export default x;',
        'import x from "ftp://example.com/a.js"; export default x;',
        `import x from ${JSON.stringify(pathToFileURL(outside).href)}; export default x;`,
        'import x from "../outside.js"; export default x;',
        'import x from "npm:evil@1.0.0"; export default x;',
      ];
      for (const source of forbidden) {
        await assert.rejects(
          () => executeNode(source, {}, "javascript", scratch, { allowedSpecs: allowed, nodeModulesRoot: nm }),
          `expected rejection for: ${source}`,
        );
      }

      // Base revision 1 fast path (empty allowedSpecs) blocks npm: and jsr:.
      await assert.rejects(() =>
        executeNode('import x from "npm:pkg@1.0.0"; export default x;', {}, "javascript", scratch),
      );
    } finally {
      fs.rmSync(scratch, { recursive: true, force: true });
    }
  },
);

test("createResolveHook blocks transitive escapes and exotic schemes directly", () => {
  const dir = makeTempDir();
  const nm = path.join(dir, "node_modules");
  const codeDir = path.join(dir, "code");
  fs.mkdirSync(nm, { recursive: true });
  fs.mkdirSync(codeDir, { recursive: true });
  try {
    const hook = createResolveHook({
      allowedSpecs: new Set(),
      nodeModulesRoot: nm,
      codeDir,
      userEntryUrl: pathToFileURL(path.join(codeDir, "user-code.mjs")).href,
    });
    const fakeParent = pathToFileURL(path.join(nm, "pkg", "index.js")).href;
    const passthrough = (spec) => ({ url: spec.startsWith("node:") ? spec : pathToFileURL(path.join(dir, "escaped.js")).href });
    assert.throws(() => hook("../../escaped.js", { parentURL: fakeParent }, passthrough));
    assert.throws(() => hook("npm:nested@1.0.0", { parentURL: fakeParent }, passthrough));
    assert.throws(() => hook("https://evil.example/x.js", { parentURL: fakeParent }, passthrough));
    assert.deepEqual(hook("node:path", { parentURL: fakeParent }, passthrough), { url: "node:path" });
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("retainedNodePipeExchange frames request/reply and fails closed on sequence mismatch or EOF", async () => {
  const toChild = new PassThrough();
  const fromChild = new PassThrough();
  const exchange = retainedNodePipeExchange(toChild, fromChild);

  const reqFrame = encodeFrame({
    revision: 1,
    sequence: 1,
    operation: "user_get",
    resource: { kind: "current_user" },
    arguments: {},
  });
  const replyFrame = encodeFrame(
    {
      revision: 1,
      sequence: 1,
      status: "ok",
      result: { id: 1 },
      receipt: { effect_id: "a".repeat(64), call_sha256: "b".repeat(64), state: "committed" },
    },
    new Uint8Array(),
    true,
  );

  const received = [];
  fromChild.on("data", (chunk) => received.push(chunk));
  const promise = exchange(reqFrame);
  // Deliver reply split across 1-byte/short chunks to verify exact assembly.
  toChild.write(replyFrame.subarray(0, 3));
  toChild.write(replyFrame.subarray(3, 11));
  toChild.end(replyFrame.subarray(11));

  const got = await promise;
  assert.deepEqual(got, replyFrame);
  assert.deepEqual(Buffer.concat(received), Buffer.from(reqFrame));

  // Sequence mismatch marks channel unknown and rejects subsequent calls.
  const badToChild = new PassThrough();
  const badFromChild = new PassThrough();
  const badExchange = retainedNodePipeExchange(badToChild, badFromChild);
  const wrongReply = encodeFrame(
    {
      revision: 1,
      sequence: 2,
      status: "ok",
      result: null,
      receipt: { effect_id: "a".repeat(64), call_sha256: "b".repeat(64), state: "committed" },
    },
    new Uint8Array(),
    true,
  );
  const p2 = badExchange(reqFrame);
  badToChild.end(wrongReply);
  await assert.rejects(p2);
  await assert.rejects(() => badExchange(reqFrame));

  // SEC-03: unsolicited bytes while idle destroy the stream and mark channel unknown.
  const idleIn = new PassThrough();
  const idleOut = new PassThrough();
  const idleExchange = retainedNodePipeExchange(idleIn, idleOut);
  idleIn.write(Buffer.from("unsolicited"));
  assert.equal(idleIn.destroyed, true);
  await assert.rejects(() => idleExchange(reqFrame));

  // SEC-03: oversized reply chunk exceeds buffer limit and fails closed.
  const bigIn = new PassThrough();
  const bigOut = new PassThrough();
  const bigExchange = retainedNodePipeExchange(bigIn, bigOut);
  const p3 = bigExchange(reqFrame);
  bigIn.write(Buffer.alloc(8 + LIMITS.reply + LIMITS.chunk + 1));
  await assert.rejects(p3);
  assert.equal(bigIn.destroyed, true);
  await assert.rejects(() => bigExchange(reqFrame));

  // SEC-03: trailing unsolicited bytes after valid reply fail closed.
  const trailIn = new PassThrough();
  const trailOut = new PassThrough();
  const trailExchange = retainedNodePipeExchange(trailIn, trailOut);
  const p4 = trailExchange(reqFrame);
  trailIn.write(Buffer.concat([Buffer.from(replyFrame), Buffer.from("x")]));
  await assert.rejects(p4);
  await assert.rejects(() => trailExchange(reqFrame));
});

// Runs the adapter as the image launcher does: the permission model with the
// same grants, descriptor 0 on /dev/null, descriptor 1 on the log file and the
// result on descriptor 4.
function runAdapter(source) {
  const dir = fs.realpathSync(makeTempDir());
  const scratch = path.join(dir, "tmp");
  fs.mkdirSync(scratch);
  const requestPath = path.join(dir, "request.json");
  fs.writeFileSync(
    requestPath,
    JSON.stringify({
      revision: 1,
      language: "javascript",
      policy_revision: "node-native-v1",
      source: source.replaceAll("__SCRATCH__", scratch),
      input: {},
    }),
  );
  const adapterDir = path.dirname(fileURLToPath(import.meta.url));
  const logPath = path.join(dir, "log");
  const resultPath = path.join(dir, "result");
  const log = fs.openSync(logPath, "w");
  const result = fs.openSync(resultPath, "w");
  const outcome = spawnSync(
    process.execPath,
    [
      "--permission",
      "--no-addons",
      "--disable-proto=throw",
      `--allow-fs-read=${adapterDir}`,
      `--allow-fs-read=${requestPath}`,
      `--allow-fs-read=${scratch}`,
      `--allow-fs-write=${scratch}`,
      path.join(adapterDir, "node_native.mjs"),
      requestPath,
      scratch,
    ],
    { stdio: ["ignore", log, log, "ignore", result], env: { NODE_NO_WARNINGS: "1" } },
  );
  fs.closeSync(log);
  fs.closeSync(result);
  const out = {
    status: outcome.status,
    log: fs.readFileSync(logPath, "utf8"),
    result: fs.readFileSync(resultPath, "utf8"),
    dir,
  };
  fs.rmSync(dir, { recursive: true, force: true });
  return out;
}

test(
  "adapter keeps writes to stdout and fd 1 out of the result",
  { skip: !HAS_REGISTER_HOOKS && "Node runtime lacks module.registerHooks" },
  () => {
    const run = runAdapter(`
      import fs from "node:fs";
      import { Console } from "node:console";
      export default () => {
        process.stdout.write("via-process-stdout\\n");
        fs.writeSync(1, "via-fd-1\\n");
        new Console(process.stdout).log("via-console-object");
        return { ok: true };
      };`);
    assert.equal(run.status, 0, run.log);
    assert.deepEqual(JSON.parse(run.result), { revision: 1, result: { ok: true } });
    for (const line of ["via-process-stdout", "via-fd-1", "via-console-object"]) {
      assert.match(run.log, new RegExp(line));
    }
  },
);

test(
  "adapter permission model allows scratch and built-ins and denies spawn, worker and outside reads",
  { skip: !HAS_REGISTER_HOOKS && "Node runtime lacks module.registerHooks" },
  () => {
    const run = runAdapter(`
      import fs from "node:fs";
      import crypto from "node:crypto";
      const attempt = async (fn) => { try { await fn(); return "allowed"; } catch (e) { return e.code ?? e.message; } };
      export default async () => {
        fs.writeFileSync("__SCRATCH__/note.txt", "ok");
        return {
          scratch: fs.readFileSync("__SCRATCH__/note.txt", "utf8"),
          hash: crypto.createHash("sha256").update("a").digest("hex").length,
          spawn: await attempt(async () => (await import("node:child_process")).spawnSync("ls")),
          worker: await attempt(async () => new (await import("node:worker_threads")).Worker("1", { eval: true })),
          readOutside: await attempt(() => fs.readFileSync("/etc/hosts")),
          writeOutside: await attempt(() => fs.writeFileSync("/etc/elitea-denied", "x")),
        };
      };`);
    assert.equal(run.status, 0, run.log);
    assert.deepEqual(JSON.parse(run.result).result, {
      scratch: "ok",
      hash: 64,
      spawn: "ERR_ACCESS_DENIED",
      worker: "ERR_ACCESS_DENIED",
      readOutside: "ERR_ACCESS_DENIED",
      writeOutside: "ERR_ACCESS_DENIED",
    });
  },
);
