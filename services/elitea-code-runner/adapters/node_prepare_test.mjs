// Unit tests for Wave 7D Node.js 26 bundle, preparation, and hydration adapters.
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import zlib from "node:zlib";
import {
  bindNodeExecution,
  canonical,
  checkNodeAuthorLock,
  createNodeEnvelope,
  decodeNodeJob,
  extractNodeModulesTarGz,
  isNode26Revision,
  LOCK_RECORD_NAME,
  METADATA,
  NODE_EXECUTION_POLICY,
  NODE_PREPARATION_POLICY,
  packNodeModulesTarGz,
  packNodeModulesTarGzToFile,
  parseDependenciesManifest,
  parseJsonNoDuplicates,
  READY,
  resolveNodeRegistries,
  sha256Hex,
  validateNodeEnvelope,
  validatePackageLock,
} from "./node_bundle.mjs";
import {
  hydrateNode,
  hydrationFailure,
  verifyNodeExecution,
} from "./hydrate_node_job.mjs";
import {
  nodePreparationFailure,
  runNodePreparation,
} from "./prepare_node_job.mjs";
import { admitResolved, AuthorLockMismatch, parsePackages } from "./code_packages.mjs";

const NODE_26 = "26.1.0";
const EXEC_IMG = "sha256:" + "b".repeat(64);
const PREP_IMG = "sha256:" + "a".repeat(64);
const VALID_SHA512 = "sha512-" + Buffer.alloc(64, 0x42).toString("base64");
const VALID_SHA512_ALT = "sha512-" + Buffer.alloc(64, 0x43).toString("base64");

function makeJob(overrides = {}) {
  return {
    revision: 2,
    language: "typescript",
    source: "[]",
    preparer_image_digest: PREP_IMG,
    policy_revision: NODE_PREPARATION_POLICY,
    timeout_seconds: 30,
    platform: { os: "linux", arch: "arm64", abi: "gnu" },
    execution_image_digest: EXEC_IMG,
    execution_policy_revision: NODE_EXECUTION_POLICY,
    ...overrides,
  };
}

function makeExecRequest(job, envelope, source = "export default () => ({ ok: true });") {
  return {
    revision: 3,
    language: job.language,
    source,
    input: { x: 1 },
    image_digest: job.execution_image_digest,
    policy_revision: job.execution_policy_revision,
    dependency_bundle_sha256: envelope.digest,
    native_dependencies: {
      kind: "node",
      platform: job.platform,
      preparation_sha256: envelope.preparation_sha256,
      source_sha256: envelope.source_sha256,
      dependencies_manifest: job.source,
    },
  };
}

function makeTempDir() {
  return fs.mkdtempSync(path.join(os.tmpdir(), "elitea-node-prep-test-"));
}

function buildManualTarGz(entries) {
  const blocks = [];
  for (const e of entries) {
    const h = Buffer.alloc(512);
    h.write(e.name, 0, "utf8");
    h.write((e.mode ?? 0o644).toString(8).padStart(7, "0") + "\0", 100, "ascii");
    h.write("0000000\0", 108, "ascii");
    h.write("0000000\0", 116, "ascii");
    const data = e.data ? Buffer.from(e.data) : Buffer.alloc(0);
    h.write(data.length.toString(8).padStart(11, "0") + "\0", 124, "ascii");
    h.write("00000000000\0", 136, "ascii");
    h.fill(0x20, 148, 156);
    h[156] = (e.typeflag ?? "0").charCodeAt(0);
    if (e.linkname) h.write(e.linkname, 157, "utf8");
    h.write(e.magic ?? "ustar\0", 257, "ascii");
    h.write(e.version ?? "00", 263, "ascii");
    if (e.prefix) h.write(e.prefix, 345, "utf8");
    let sum = 0;
    for (let i = 0; i < 512; i++) sum += h[i];
    if (e.badChecksum) sum += 1;
    h.write(sum.toString(8).padStart(6, "0") + "\0 ", 148, "ascii");
    blocks.push(h);
    if (data.length > 0) {
      blocks.push(data);
      const rem = data.length % 512;
      if (rem !== 0) {
        const pad = Buffer.alloc(512 - rem);
        if (e.badPad) pad[0] = 0x55;
        blocks.push(pad);
      }
    }
  }
  if (!entries.omitEof) {
    blocks.push(Buffer.alloc(1024));
  }
  return zlib.gzipSync(Buffer.concat(blocks));
}

test("parseDependenciesManifest validates canonical sorted unique entries and bounds", () => {
  assert.deepEqual(parseDependenciesManifest("[]"), []);
  assert.deepEqual(
    parseDependenciesManifest('["jsr:@std/path@1.0.8","npm:is-number@>=1.0.0 <2.0.0"]'),
    ["jsr:@std/path@1.0.8", "npm:is-number@>=1.0.0 <2.0.0"],
  );
  const max128 = Array.from({ length: 128 }, (_, i) =>
    `npm:pkg-${String(i).padStart(3, "0")}@1.0.0`,
  );
  assert.equal(parseDependenciesManifest(JSON.stringify(max128)).length, 128);
  const over128 = [...max128, "npm:pkg-999@1.0.0"];
  assert.throws(() => parseDependenciesManifest(JSON.stringify(over128)));

  for (const bad of [
    "",
    " []",
    '["npm:b","npm:a"]',
    '["npm:a","npm:a"]',
    '["npm:a", "npm:b"]',
    '["pypi:numpy"]',
    '["http://evil.example/a.js"]',
    '["npm:foo@file:../bar"]',
    '["npm:foo/../bar"]',
    '["npm:foo\0bar"]',
    '["npm:foo@"]',
    '["npm:foo@ "]',
    '["npm:foo@ 1.0.0"]',
    '["npm:foo@1.0.0 "]',
    '["npm:foo@."]',
    "{}",
    JSON.stringify([`npm:${"a".repeat(250)}@1.0.0`]),
  ]) {
    assert.throws(() => parseDependenciesManifest(bad), `expected reject: ${bad}`);
  }
  // > 64 KiB rejected even if syntax looks array-like.
  assert.throws(() => parseDependenciesManifest("[" + " ".repeat(64 * 1024) + "]"));
});

test("decodeNodeJob enforces exact field order, policy revision, and rejects duplicates", () => {
  const job = makeJob({
    source: '["npm:is-number@7.0.0"]',
    packages: ["npm:is-number"],
    registries: { npm: "https://npm.mirror.example/" },
    author_lock: {
      "https://npm.mirror.example/is-number/-/is-number-7.0.0.tgz": VALID_SHA512,
      "is-number@7.0.0": VALID_SHA512,
    },
  });
  const encoded = Buffer.from(JSON.stringify(job), "utf8");
  const decoded = decodeNodeJob(encoded);
  assert.deepEqual(decoded, job);

  // Wrong field order rejected.
  const reordered = JSON.stringify({ language: job.language, ...job });
  assert.throws(() => decodeNodeJob(Buffer.from(reordered, "utf8")));
  // Duplicate key rejected.
  const dup = JSON.stringify(job).replace('"revision":2,', '"revision":2,"revision":2,');
  assert.throws(() => decodeNodeJob(Buffer.from(dup, "utf8")));
  // Wrong policy revision rejected.
  assert.throws(() =>
    decodeNodeJob(Buffer.from(JSON.stringify(makeJob({ policy_revision: "js-preparation-v2" })))),
  );
  assert.throws(() =>
    decodeNodeJob(
      Buffer.from(JSON.stringify(makeJob({ execution_policy_revision: "deno-native-v2" }))),
    ),
  );
  // Duplicate keys in parseJsonNoDuplicates rejected.
  assert.throws(() => parseJsonNoDuplicates('{"a":1,"a":2}'));
  assert.throws(() => parseJsonNoDuplicates('{"a":{"b":1}}', 0));
  // PERF-01: number-dense JSON parses in linear bounded time using sticky regex.
  const manyNumbers = Array.from({ length: 50_000 }, (_, i) => i * 0.5);
  const startMs = performance.now();
  const parsedNumbers = parseJsonNoDuplicates(JSON.stringify(manyNumbers));
  const elapsedMs = performance.now() - startMs;
  assert.equal(parsedNumbers.length, manyNumbers.length);
  assert.equal(parsedNumbers[parsedNumbers.length - 1], manyNumbers[manyNumbers.length - 1]);
  assert.ok(elapsedMs < 2000, `number-dense JSON parse took too long: ${elapsedMs}ms`);
});

test("isNode26Revision enforces exact major 26 X.Y.Z without leading zeros", () => {
  for (const ok of ["26.0.0", "26.1.2", "26.12.34"]) assert.equal(isNode26Revision(ok), true);
  for (const bad of ["24.19.0", "25.0.0", "27.0.0", "26.01.0", "26.1.0-rc.1", "v26.1.0", ""]) {
    assert.equal(isNode26Revision(bad), false, `expected false: ${bad}`);
  }
});

test("node envelope validation and execution binding match Wave 7D contract", () => {
  const job = makeJob({ source: '["npm:is-number@7.0.0"]' });
  const recordBytes = Buffer.from('{"a":1}', "utf8");
  const archiveBytes = packNodeModulesTarGz(path.join(makeTempDir(), "nonexistent")).archiveBytes;
  const envelope = createNodeEnvelope(job, { nodeRevision: NODE_26, recordBytes, archiveBytes });
  const raw = Buffer.from(canonical(envelope), "utf8");

  assert.equal(envelope.revision, 2);
  assert.equal(envelope.kind, "node");
  assert.equal(envelope.execution_policy_revision, "node-native-v1");
  assert.equal(envelope.source_sha256, sha256Hex(job.source));
  assert.equal(envelope.payload.declaration_sha256, envelope.source_sha256);
  assert.equal(envelope.payload.preparation_sha256, envelope.preparation_sha256);
  assert.equal(envelope.payload.profile.node_revision, NODE_26);
  assert.deepEqual(
    envelope.payload.objects.map((o) => o.role),
    ["record", "archive"],
  );

  const validated = validateNodeEnvelope(raw, envelope.digest);
  const req = makeExecRequest(job, validated, "export default () => 42;");
  assert.deepEqual(bindNodeExecution(req, validated), ["npm:is-number@7.0.0"]);

  // source_sha256 binds dependencies_manifest, NOT source.
  const otherSourceReq = makeExecRequest(job, validated, "export default () => 999;");
  assert.deepEqual(bindNodeExecution(otherSourceReq, validated), ["npm:is-number@7.0.0"]);

  // Wrong manifest rejected.
  const badManifestReq = makeExecRequest(job, validated);
  badManifestReq.native_dependencies.dependencies_manifest = "[]";
  assert.throws(() => bindNodeExecution(badManifestReq, validated));

  // Kind mismatch / missing field / wrong policy rejected.
  const denoReq = makeExecRequest(job, validated);
  denoReq.native_dependencies.kind = "deno";
  assert.throws(() => bindNodeExecution(denoReq, validated));

  // Envelope digest tamper rejected.
  assert.throws(() => validateNodeEnvelope(raw, "0".repeat(64)));
  const tampered = { ...envelope, language: "javascript" };
  assert.throws(() => validateNodeEnvelope(Buffer.from(canonical(tampered)), envelope.digest));

  // Duplicate object names rejected.
  const sameObj = structuredClone(envelope);
  sameObj.payload.objects[1] = { ...sameObj.payload.objects[0], role: "archive" };
  const { digest: _d, ...content } = sameObj;
  sameObj.digest = sha256Hex(canonical(content));
  assert.throws(() =>
    validateNodeEnvelope(Buffer.from(canonical(sameObj)), sameObj.digest),
  );
});

test("deterministic ustar tar.gz packing and hardened extraction", async () => {
  const dir = makeTempDir();
  try {
    // Empty archive (zero-dep fast path).
    const emptyA = packNodeModulesTarGz(path.join(dir, "missing"));
    const emptyOut = path.join(dir, "empty.tar.gz");
    await packNodeModulesTarGzToFile(path.join(dir, "missing"), emptyOut);
    const emptyB = fs.readFileSync(emptyOut);
    assert.deepEqual(Buffer.from(emptyA.archiveBytes), emptyB);
    assert.equal(emptyA.entries, 0);
    assert.equal(emptyA.unpackedBytes, 0);
    const emptyDest = path.join(dir, "empty-out");
    const emptyRes = await extractNodeModulesTarGz(emptyOut, emptyDest);
    assert.deepEqual(emptyRes, { entries: 0, unpackedBytes: 0 });

    // Populated tree including nested path > 100 bytes (tests ustar prefix split).
    const src = path.join(dir, "nm");
    const deep = path.join(
      src,
      "@scope",
      "very-long-package-name-segment-one",
      "nested-directory-name-segment-two",
      "subdir-segment-three",
    );
    fs.mkdirSync(deep, { recursive: true });
    fs.writeFileSync(path.join(deep, "index.js"), "module.exports = 123;\n");
    fs.writeFileSync(path.join(src, "empty.txt"), "");
    const out1 = path.join(dir, "a.tar.gz");
    const out2 = path.join(dir, "b.tar.gz");
    const p1 = await packNodeModulesTarGzToFile(src, out1);
    const p2 = await packNodeModulesTarGzToFile(src, out2);
    assert.equal(p1.entries, p2.entries);
    assert.deepEqual(fs.readFileSync(out1), fs.readFileSync(out2));

    const dest = path.join(dir, "unpacked");
    const ex = await extractNodeModulesTarGz(out1, dest);
    assert.equal(ex.entries, p1.entries);
    assert.equal(
      fs.readFileSync(path.join(dest, path.relative(src, path.join(deep, "index.js"))), "utf8"),
      "module.exports = 123;\n",
    );
    assert.equal(fs.readFileSync(path.join(dest, "empty.txt"), "utf8"), "");

    // Packer rejects symlinks and hardlinks.
    const badSym = path.join(dir, "bad-sym");
    fs.mkdirSync(badSym);
    fs.symlinkSync("/etc/passwd", path.join(badSym, "evil"));
    assert.throws(() => packNodeModulesTarGz(badSym));

    const badHard = path.join(dir, "bad-hard");
    fs.mkdirSync(badHard);
    fs.writeFileSync(path.join(badHard, "a"), "x");
    fs.linkSync(path.join(badHard, "a"), path.join(badHard, "b"));
    assert.throws(() => packNodeModulesTarGz(badHard));

    // Inherited POSIX setgid (0o2000) on directories (e.g. Linux/K8s fsGroup) packs as 0o755,
    // while setgid/setuid bits on regular files are rejected.
    const sgidDir = path.join(dir, "sgid-nm");
    const sgidSub = path.join(sgidDir, "pkg");
    fs.mkdirSync(sgidSub, { recursive: true });
    fs.chmodSync(sgidSub, 0o2755);
    fs.writeFileSync(path.join(sgidSub, "index.js"), "export default 1;\n");
    const sgidPacked = packNodeModulesTarGz(sgidDir);
    const sgidTar = zlib.gunzipSync(sgidPacked.archiveBytes);
    assert.equal(sgidTar.subarray(100, 108).toString("ascii").replace(/\0/g, "").trim(), "0000755");
    const sgidOut = path.join(dir, "sgid-unpacked");
    await extractNodeModulesTarGz(
      (() => {
        const p = path.join(dir, "sgid.tar.gz");
        fs.writeFileSync(p, sgidPacked.archiveBytes);
        return p;
      })(),
      sgidOut,
    );
    assert.equal(
      fs.readFileSync(path.join(sgidOut, "pkg", "index.js"), "utf8"),
      "export default 1;\n",
    );

    for (const badMode of [0o2644, 0o4644]) {
      const badFileDir = path.join(dir, `bad-mode-${badMode.toString(8)}`);
      fs.mkdirSync(badFileDir);
      const badFile = path.join(badFileDir, "f.js");
      fs.writeFileSync(badFile, "x");
      fs.chmodSync(badFile, badMode);
      if ((fs.lstatSync(badFile).mode & 0o7000) !== 0) {
        assert.throws(() => packNodeModulesTarGz(badFileDir));
      }
    }

    // Extractor rejects traversal, symlinks, hardlinks, setuid, duplicates, bad checksum, bad magic, bad pad.
    const cases = [
      [{ name: "../escape.js", data: "x" }],
      [{ name: "/abs.js", data: "x" }],
      [{ name: "pkg/link.js", typeflag: "2", linkname: "/etc/passwd" }],
      [{ name: "pkg/hard.js", typeflag: "1", linkname: "other" }],
      [{ name: "pkg/suid.js", mode: 0o4755, data: "x" }],
      [{ name: "pkg/sgid.js", mode: 0o2755, data: "x" }],
      [{ name: "pkg/dup.js", data: "a" }, { name: "pkg/dup.js", data: "b" }],
      [{ name: "pkg/Case.js", data: "a" }, { name: "pkg/case.js", data: "b" }],
      [{ name: "pkg/bad.js", data: "a", badChecksum: true }],
      [{ name: "pkg/bad.js", data: "a", magic: "gnutar" }],
      [{ name: "pkg/bad.js", data: "a", badPad: true }],
      [{ name: "pkg/file", data: "a" }, { name: "pkg/file/child", data: "b" }],
    ];
    for (let i = 0; i < cases.length; i++) {
      const badTar = path.join(dir, `bad-${i}.tar.gz`);
      fs.writeFileSync(badTar, buildManualTarGz(cases[i]));
      await assert.rejects(
        () => extractNodeModulesTarGz(badTar, path.join(dir, `bad-out-${i}`)),
        `expected rejection for case ${i}`,
      );
    }

    // Data after EOF blocks rejected.
    const afterEof = Buffer.alloc(512);
    afterEof[0] = 1;
    const h = Buffer.alloc(512);
    h.write("ok.js", 0);
    h.write("0000644\0", 100);
    h.write("0000000\0", 108);
    h.write("0000000\0", 116);
    h.write("00000000000\0", 124);
    h.write("00000000000\0", 136);
    h.fill(0x20, 148, 156);
    h[156] = "0".charCodeAt(0);
    h.write("ustar\0", 257);
    h.write("00", 263);
    let s = 0;
    for (let i = 0; i < 512; i++) s += h[i];
    h.write(s.toString(8).padStart(6, "0") + "\0 ", 148);
    const eofFile = path.join(dir, "after-eof.tar.gz");
    fs.writeFileSync(eofFile, zlib.gzipSync(Buffer.concat([Buffer.alloc(1024), h])));
    await assert.rejects(() => extractNodeModulesTarGz(eofFile, path.join(dir, "after-eof-out")));

    // Missing EOF blocks rejected.
    const noEof = path.join(dir, "no-eof.tar.gz");
    fs.writeFileSync(noEof, zlib.gzipSync(h));
    await assert.rejects(() => extractNodeModulesTarGz(noEof, path.join(dir, "no-eof-out")));

    // SEC-06: invalid UTF-8 bytes in tar header path rejected via fatal decoder.
    const badUtf8 = Buffer.alloc(512);
    badUtf8[0] = 0xff;
    badUtf8[1] = 0xfe;
    badUtf8.write("0000644\0", 100);
    badUtf8.write("0000000\0", 108);
    badUtf8.write("0000000\0", 116);
    badUtf8.write("00000000000\0", 124);
    badUtf8.write("00000000000\0", 136);
    badUtf8.fill(0x20, 148, 156);
    badUtf8[156] = "0".charCodeAt(0);
    badUtf8.write("ustar\0", 257);
    badUtf8.write("00", 263);
    let bs = 0;
    for (let i = 0; i < 512; i++) bs += badUtf8[i];
    badUtf8.write(bs.toString(8).padStart(6, "0") + "\0 ", 148);
    const badUtf8File = path.join(dir, "bad-utf8.tar.gz");
    fs.writeFileSync(badUtf8File, zlib.gzipSync(Buffer.concat([badUtf8, Buffer.alloc(1024)])));
    await assert.rejects(() => extractNodeModulesTarGz(badUtf8File, path.join(dir, "bad-utf8-out")));

    // SEC-06: symlink archive path rejected by O_NOFOLLOW.
    const symArchive = path.join(dir, "sym.tar.gz");
    fs.symlinkSync(out1, symArchive);
    await assert.rejects(() => extractNodeModulesTarGz(symArchive, path.join(dir, "sym-out")));
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("validatePackageLock and checkNodeAuthorLock enforce HTTPS, mirrors, allowlist, and integrity", () => {
  const pubHosts = resolveNodeRegistries(undefined).hosts;
  const lock = {
    lockfileVersion: 3,
    packages: {
      "": {},
      "node_modules/is-number": {
        version: "7.0.0",
        resolved: "https://registry.npmjs.org/is-number/-/is-number-7.0.0.tgz",
        integrity: VALID_SHA512,
      },
      "node_modules/@jsr/std__path": {
        version: "1.0.8",
        resolved: "https://npm.jsr.io/~/11/@jsr/std__path/1.0.8.tgz",
        integrity: VALID_SHA512_ALT,
      },
    },
  };
  const idx = validatePackageLock(lock, pubHosts);
  admitResolved(parsePackages(["npm:is-number", "jsr:@std/path"]), idx.resolvedPackages);
  assert.throws(() => admitResolved(parsePackages(["npm:is-number"]), idx.resolvedPackages));

  checkNodeAuthorLock(idx, {
    "is-number@7.0.0": VALID_SHA512,
    "@std/path@1.0.8": VALID_SHA512_ALT,
    "https://registry.npmjs.org/is-number/-/is-number-7.0.0.tgz": VALID_SHA512,
  });
  assert.throws(
    () => checkNodeAuthorLock(idx, { "is-number@7.0.0": VALID_SHA512_ALT }),
    AuthorLockMismatch,
  );
  assert.throws(
    () => checkNodeAuthorLock(idx, { "missing@1.0.0": VALID_SHA512 }),
    AuthorLockMismatch,
  );

  // Off-mirror host rejected.
  const mirrorHosts = resolveNodeRegistries({ npm: "https://npm.mirror.example/" }).hosts;
  assert.throws(() => validatePackageLock(lock, mirrorHosts));

  // Unsafe lock entries rejected.
  for (const badRoot of [{ link: true }, { resolved: "https://registry.npmjs.org/r.tgz" }, null]) {
    assert.throws(() =>
      validatePackageLock({ lockfileVersion: 3, packages: { "": badRoot } }, pubHosts),
    );
  }
  for (const badEntry of [
    { version: "1.0.0", link: true, resolved: "https://registry.npmjs.org/a.tgz", integrity: VALID_SHA512 },
    { name: "other", version: "1.0.0", resolved: "https://registry.npmjs.org/a.tgz", integrity: VALID_SHA512 },
    { version: "1.0.0", resolved: "http://registry.npmjs.org/a.tgz", integrity: VALID_SHA512 },
    { version: "1.0.0", resolved: "git+https://github.com/a/b.git", integrity: VALID_SHA512 },
    { version: "1.0.0", resolved: "https://user:pass@registry.npmjs.org/a.tgz", integrity: VALID_SHA512 },
    { version: "1.0.0", resolved: "https://registry.npmjs.org:8443/a.tgz", integrity: VALID_SHA512 },
    { version: "1.0.0", resolved: "https://registry.npmjs.org/a.tgz?tok=1", integrity: VALID_SHA512 },
    { version: "1.0.0", resolved: "https://registry.npmjs.org/a.tgz", integrity: "sha512-===" },
    { version: "1.0.0", resolved: "https://registry.npmjs.org/a.tgz" },
  ]) {
    assert.throws(() =>
      validatePackageLock({ lockfileVersion: 3, packages: { "node_modules/a": badEntry } }, pubHosts),
    );
  }
});

test("runNodePreparation zero-dep fast path skips npm, resumes marker, and hydrates cleanly", async () => {
  const ws = makeTempDir();
  try {
    const job = makeJob({ source: "[]" });
    fs.writeFileSync(path.join(ws, ".elitea-code.json"), JSON.stringify(job));
    fs.writeFileSync(path.join(ws, ".elitea-native-preparation-release"), "");
    let npmCalled = false;
    const marker = await runNodePreparation({
      workspace: ws,
      platformCheck: () => true,
      nodeVersion: NODE_26,
      installFn: async () => {
        npmCalled = true;
      },
    });
    assert.equal(npmCalled, false);
    assert.equal(marker.revision, 2);
    assert.equal(marker.status, "resolved");
    assert.equal(marker.bundle.kind, "node");
    const resumed = await runNodePreparation({
      workspace: ws,
      platformCheck: () => true,
      nodeVersion: NODE_26,
      installFn: async () => {
        npmCalled = true;
      },
    });
    assert.equal(npmCalled, false);
    assert.equal(resumed.bundle.digest, marker.bundle.digest);

    // Hydrate into a second workspace simulating execution pod.
    const execWs = makeTempDir();
    try {
      const nb = path.join(execWs, "native-bundle");
      fs.mkdirSync(path.join(nb, "objects"), { recursive: true });
      fs.writeFileSync(path.join(nb, METADATA), canonical(marker.bundle));
      for (const obj of marker.bundle.payload.objects) {
        fs.copyFileSync(
          path.join(ws, "native-dependencies", "objects", obj.name),
          path.join(nb, "objects", obj.name),
        );
      }
      fs.writeFileSync(
        path.join(execWs, ".elitea-code.json"),
        JSON.stringify(makeExecRequest(job, marker.bundle)),
      );
      await hydrateNode({ workspace: execWs, platformCheck: () => true, nodeVersion: NODE_26 });
      assert.ok(fs.existsSync(path.join(nb, READY)));
      assert.ok(fs.existsSync(path.join(nb, LOCK_RECORD_NAME)));
      assert.ok(fs.lstatSync(path.join(nb, "node_modules")).isDirectory());
      const verified = verifyNodeExecution(execWs, {
        platformCheck: () => true,
        nodeVersion: NODE_26,
      });
      assert.equal(verified.allowedSpecs.size, 0);
    } finally {
      fs.rmSync(execWs, { recursive: true, force: true });
    }
  } finally {
    fs.rmSync(ws, { recursive: true, force: true });
  }
});

test("runNodePreparation enforces allowlist, mirror refusal, author lock, and hydration checks", async () => {
  // 1. Disallowed package rejected BEFORE npm install.
  {
    const ws = makeTempDir();
    try {
      const job = makeJob({
        source: '["npm:left-pad@1.3.0"]',
        packages: ["npm:is-number"],
      });
      fs.writeFileSync(path.join(ws, ".elitea-code.json"), JSON.stringify(job));
      let called = false;
      await assert.rejects(
        () =>
          runNodePreparation({
            workspace: ws,
            platformCheck: () => true,
            nodeVersion: NODE_26,
            installFn: async () => {
              called = true;
            },
          }),
        (err) => {
          assert.equal(
            nodePreparationFailure(err),
            '{"revision":2,"status":"failed","error":"package_not_allowed"}\n',
          );
          return true;
        },
      );
      assert.equal(called, false);
    } finally {
      fs.rmSync(ws, { recursive: true, force: true });
    }
  }

  // 1b. SEC-01: zero-dep fast path still enforces non-empty author_lock.
  {
    const ws = makeTempDir();
    try {
      const job = makeJob({
        source: "[]",
        author_lock: { "is-number@7.0.0": VALID_SHA512 },
      });
      fs.writeFileSync(path.join(ws, ".elitea-code.json"), JSON.stringify(job));
      let called = false;
      await assert.rejects(
        () =>
          runNodePreparation({
            workspace: ws,
            platformCheck: () => true,
            nodeVersion: NODE_26,
            installFn: async () => {
              called = true;
            },
          }),
        (err) => {
          assert.equal(
            nodePreparationFailure(err),
            '{"revision":2,"status":"failed","error":"author_lock_mismatch"}\n',
          );
          return true;
        },
      );
      assert.equal(called, false);
    } finally {
      fs.rmSync(ws, { recursive: true, force: true });
    }
  }

  // 2. Mirror mode missing required registry fails closed before npm install.
  {
    const ws = makeTempDir();
    try {
      const job = makeJob({
        source: '["jsr:@std/path@1.0.8"]',
        registries: { npm: "https://npm.mirror.example/" },
      });
      fs.writeFileSync(path.join(ws, ".elitea-code.json"), JSON.stringify(job));
      let called = false;
      await assert.rejects(() =>
        runNodePreparation({
          workspace: ws,
          platformCheck: () => true,
          nodeVersion: NODE_26,
          installFn: async () => {
            called = true;
          },
        }),
      );
      assert.equal(called, false);
    } finally {
      fs.rmSync(ws, { recursive: true, force: true });
    }
  }

  // 3. Full mocked install with npm + jsr + author lock + hydration + tamper checks.
  {
    const ws = makeTempDir();
    try {
      const job = makeJob({
        source: '["jsr:@std/path@1.0.8","npm:is-number@7.0.0"]',
        packages: ["jsr:@std/path", "npm:is-number"],
        author_lock: {
          "@std/path@1.0.8": VALID_SHA512_ALT,
          "is-number@7.0.0": VALID_SHA512,
        },
      });
      fs.writeFileSync(path.join(ws, ".elitea-code.json"), JSON.stringify(job));
      fs.writeFileSync(path.join(ws, ".elitea-native-preparation-release"), "");

      let seenPkg = null;
      let seenNpmrc = null;
      const marker = await runNodePreparation({
        workspace: ws,
        platformCheck: () => true,
        nodeVersion: NODE_26,
        installFn: async (installDir) => {
          seenPkg = JSON.parse(fs.readFileSync(path.join(installDir, "package.json"), "utf8"));
          seenNpmrc = fs.readFileSync(path.join(installDir, ".npmrc"), "utf8");
          fs.writeFileSync(
            path.join(installDir, "package-lock.json"),
            JSON.stringify({
              lockfileVersion: 3,
              packages: {
                "": {},
                "node_modules/is-number": {
                  version: "7.0.0",
                  resolved: "https://registry.npmjs.org/is-number/-/is-number-7.0.0.tgz",
                  integrity: VALID_SHA512,
                },
                "node_modules/@jsr/std__path": {
                  version: "1.0.8",
                  resolved: "https://npm.jsr.io/~/11/@jsr/std__path/1.0.8.tgz",
                  integrity: VALID_SHA512_ALT,
                },
              },
            }),
          );
          fs.mkdirSync(path.join(installDir, "node_modules", "is-number"), { recursive: true });
          fs.writeFileSync(
            path.join(installDir, "node_modules", "is-number", "index.js"),
            "module.exports = (v) => typeof v === 'number';\n",
          );
          fs.mkdirSync(path.join(installDir, "node_modules", "@jsr", "std__path"), {
            recursive: true,
          });
          fs.writeFileSync(
            path.join(installDir, "node_modules", "@jsr", "std__path", "index.js"),
            "export const join = (...p) => p.join('/');\n",
          );
        },
      });
      assert.deepEqual(seenPkg, {
        private: true,
        dependencies: {
          "@jsr/std__path": "1.0.8",
          "is-number": "7.0.0",
        },
      });
      assert.match(seenNpmrc, /ignore-scripts=true/);
      assert.match(seenNpmrc, /bin-links=false/);
      assert.match(seenNpmrc, /registry=https:\/\/registry\.npmjs\.org\//);
      assert.match(seenNpmrc, /@jsr:registry=https:\/\/npm\.jsr\.io\//);

      // Hydrate and verify tamper rejections + deadline code 124.
      const execWs = makeTempDir();
      try {
        const nb = path.join(execWs, "native-bundle");
        fs.mkdirSync(path.join(nb, "objects"), { recursive: true });
        fs.writeFileSync(path.join(nb, METADATA), canonical(marker.bundle));
        for (const obj of marker.bundle.payload.objects) {
          fs.copyFileSync(
            path.join(ws, "native-dependencies", "objects", obj.name),
            path.join(nb, "objects", obj.name),
          );
        }
        fs.writeFileSync(
          path.join(execWs, ".elitea-code.json"),
          JSON.stringify(makeExecRequest(job, marker.bundle)),
        );

        await assert.rejects(
          () =>
            hydrateNode({
              workspace: execWs,
              platformCheck: () => true,
              nodeVersion: NODE_26,
              deadlineMonotonicMs: 0,
              clock: () => 10,
            }),
          (err) => {
            assert.deepEqual(hydrationFailure(err), {
              code: 124,
              line: '{"error":"native_hydration_deadline_exceeded"}\n',
            });
            return true;
          },
        );
        // Reject Node 24 runtime.
        await assert.rejects(() =>
          hydrateNode({
            workspace: execWs,
            platformCheck: () => true,
            nodeVersion: "24.19.0",
          }),
        );
        // Valid hydrate.
        await hydrateNode({ workspace: execWs, platformCheck: () => true, nodeVersion: NODE_26 });
        const verified = verifyNodeExecution(execWs, {
          platformCheck: () => true,
          nodeVersion: NODE_26,
        });
        assert.deepEqual([...verified.allowedSpecs], ["jsr:@std/path@1.0.8", "npm:is-number@7.0.0"]);

        // Tamper lock record and confirm verifyNodeExecution rejects.
        fs.writeFileSync(path.join(nb, LOCK_RECORD_NAME), "{}");
        assert.throws(() =>
          verifyNodeExecution(execWs, { platformCheck: () => true, nodeVersion: NODE_26 }),
        );
        // SEC-06: pre-existing node_modules with missing/mismatched lock record fails hydration.
        fs.unlinkSync(path.join(nb, READY));
        await assert.rejects(() =>
          hydrateNode({ workspace: execWs, platformCheck: () => true, nodeVersion: NODE_26 }),
        );
        fs.unlinkSync(path.join(nb, LOCK_RECORD_NAME));
        await assert.rejects(() =>
          hydrateNode({ workspace: execWs, platformCheck: () => true, nodeVersion: NODE_26 }),
        );
        // Crash-resume: matching lock record + pre-existing node_modules succeeds and writes READY.
        const [recordObj] = marker.bundle.payload.objects;
        fs.copyFileSync(path.join(nb, "objects", recordObj.name), path.join(nb, LOCK_RECORD_NAME));
        await hydrateNode({ workspace: execWs, platformCheck: () => true, nodeVersion: NODE_26 });
        assert.ok(fs.existsSync(path.join(nb, READY)));
      } finally {
        fs.rmSync(execWs, { recursive: true, force: true });
      }
    } finally {
      fs.rmSync(ws, { recursive: true, force: true });
    }
  }

  // 4. Author lock mismatch emits typed code.
  {
    const ws = makeTempDir();
    try {
      const job = makeJob({
        source: '["npm:is-number@7.0.0"]',
        author_lock: { "is-number@7.0.0": VALID_SHA512_ALT },
      });
      fs.writeFileSync(path.join(ws, ".elitea-code.json"), JSON.stringify(job));
      await assert.rejects(
        () =>
          runNodePreparation({
            workspace: ws,
            platformCheck: () => true,
            nodeVersion: NODE_26,
            installFn: async (installDir) => {
              fs.writeFileSync(
                path.join(installDir, "package-lock.json"),
                JSON.stringify({
                  lockfileVersion: 3,
                  packages: {
                    "": {},
                    "node_modules/is-number": {
                      version: "7.0.0",
                      resolved: "https://registry.npmjs.org/is-number/-/is-number-7.0.0.tgz",
                      integrity: VALID_SHA512,
                    },
                  },
                }),
              );
              fs.mkdirSync(path.join(installDir, "node_modules", "is-number"), { recursive: true });
              fs.writeFileSync(
                path.join(installDir, "node_modules", "is-number", "index.js"),
                "module.exports = true;\n",
              );
            },
          }),
        (err) => {
          assert.equal(
            nodePreparationFailure(err),
            '{"revision":2,"status":"failed","error":"author_lock_mismatch"}\n',
          );
          return true;
        },
      );
    } finally {
      fs.rmSync(ws, { recursive: true, force: true });
    }
  }
});

test("validatePackageLock names the package and the reason for a refused entry", () => {
  const hosts = resolveNodeRegistries(undefined).hosts;
  const lockWith = (entry) => ({
    lockfileVersion: 3,
    packages: {
      "": {},
      "node_modules/is-number": {
        version: "7.0.0",
        resolved: "https://registry.npmjs.org/is-number/-/is-number-7.0.0.tgz",
        integrity: VALID_SHA512,
        ...entry,
      },
    },
  });
  assert.throws(
    () => validatePackageLock(lockWith({ integrity: "sha1-AAAAAAAAAAAAAAAAAAAAAAAAAAA=" }), hosts),
    /is-number@7\.0\.0 has only a sha1 checksum/,
  );
  assert.throws(
    () => validatePackageLock(lockWith({ integrity: undefined }), hosts),
    /is-number@7\.0\.0 has no valid sha256 or sha512 checksum/,
  );
  assert.throws(
    () => validatePackageLock(lockWith({ link: true }), hosts),
    /Package is-number is a link to another folder/,
  );
  assert.throws(
    () => validatePackageLock(lockWith({ name: "other" }), hosts),
    /installed under another name \(other\)/,
  );
});
