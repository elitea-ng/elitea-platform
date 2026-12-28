// Inert hydration helper for Wave 7D Node.js 26 native bundles.
// Verifies envelope, bindings, record JSON, and extracts node_modules safely.
import { randomBytes } from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import {
  actualNodePlatform,
  bindNodeExecution,
  extractNodeModulesTarGz,
  fail,
  isNode26Revision,
  LOCK_RECORD_NAME,
  MAX_ENVELOPE_BYTES,
  MAX_REQUEST_BYTES,
  METADATA,
  NODE_MODULES_DIR,
  readRegularBounded,
  READY,
  sha256Hex,
  validateNodeEnvelope,
  validateNodeLockRecord,
  writeImmutableAtomic,
} from "./node_bundle.mjs";

const decoder = new TextDecoder("utf-8", { fatal: true });

class HydrationTimeoutError extends Error {
  constructor(message = "Hydration deadline exceeded") {
    super(message);
    this.name = "TimeoutError";
  }
}

export async function hydrateNode({
  workspace = "/workspace",
  platformCheck = actualNodePlatform,
  nodeVersion = process.versions.node,
  deadlineMonotonicMs = performance.now() + 25_000,
  ownedPhase = false,
  clock = () => performance.now(),
} = {}) {
  const checkDeadline = () => {
    if (!Number.isFinite(deadlineMonotonicMs)) {
      throw new RangeError("Hydration phase deadline is invalid");
    }
    if (clock() >= deadlineMonotonicMs) {
      throw new HydrationTimeoutError();
    }
  };

  const base = path.join(workspace, "native-bundle");
  const phaseRoot = ownedPhase ? path.join(base, ".elitea-native-finalizing") : base;
  const phaseStat = fs.lstatSync(phaseRoot);
  if (!phaseStat.isDirectory()) fail("Hydration phase root must be a real directory");
  checkDeadline();

  const request = JSON.parse(
    decoder.decode(readRegularBounded(path.join(workspace, ".elitea-code.json"), MAX_REQUEST_BYTES)),
  );
  const rawEnvelope = readRegularBounded(path.join(base, METADATA), MAX_ENVELOPE_BYTES);
  const record = validateNodeEnvelope(rawEnvelope, request.dependency_bundle_sha256);
  const requirements = bindNodeExecution(request, record);
  if (!platformCheck(record.platform) || !isNode26Revision(nodeVersion)) {
    fail("Node hydration requires Node.js 26 on matching platform");
  }

  const [recordObj, archiveObj] = record.payload.objects;
  const recordBlobPath = path.join(base, "objects", recordObj.name);
  const archiveBlobPath = path.join(base, "objects", archiveObj.name);

  checkDeadline();
  const recordBytes = readRegularBounded(recordBlobPath, recordObj.bytes);
  if (recordBytes.length !== recordObj.bytes || sha256Hex(recordBytes) !== recordObj.sha256) {
    fail("Node lock record blob digest mismatch");
  }
  validateNodeLockRecord(recordBytes, record.payload.profile.node_revision, requirements);

  checkDeadline();
  const archiveBytes = readRegularBounded(archiveBlobPath, archiveObj.bytes);
  if (archiveBytes.length !== archiveObj.bytes || sha256Hex(archiveBytes) !== archiveObj.sha256) {
    fail("Node modules archive blob digest mismatch");
  }

  const modulesPath = path.join(base, NODE_MODULES_DIR);
  const lockPath = path.join(base, LOCK_RECORD_NAME);
  let modulesExists = false;
  try {
    const existing = fs.lstatSync(modulesPath);
    if (!existing.isDirectory()) fail("Existing node_modules path is not a directory");
    modulesExists = true;
  } catch (error) {
    if (error?.code !== "ENOENT") throw error;
  }

  if (modulesExists) {
    // Reuse pre-existing node_modules only when the verified lock record already matches verbatim.
    const existingLock = readRegularBounded(lockPath, recordObj.bytes);
    if (
      existingLock.length !== recordBytes.length ||
      sha256Hex(existingLock) !== recordObj.sha256
    ) {
      fail("Existing node_modules lacks matching verified lock record");
    }
  } else {
    checkDeadline();
    writeImmutableAtomic(lockPath, recordBytes, 0o644);
    const stagingDir = path.join(
      phaseRoot,
      `hydrate-${process.pid}-${randomBytes(8).toString("hex")}`,
    );
    fs.mkdirSync(stagingDir, { mode: 0o755 });
    try {
      await extractNodeModulesTarGz(archiveBlobPath, stagingDir, checkDeadline);
      checkDeadline();
      try {
        fs.renameSync(stagingDir, modulesPath);
      } catch (error) {
        if (error?.code !== "EEXIST" && error?.code !== "ENOTEMPTY") throw error;
        if (!fs.lstatSync(modulesPath).isDirectory()) throw error;
      }
    } finally {
      fs.rmSync(stagingDir, { recursive: true, force: true });
    }
  }

  checkDeadline();
  writeImmutableAtomic(path.join(base, READY), rawEnvelope, 0o644);
  return record;
}

export function verifyNodeExecution(
  workspace = "/workspace",
  { platformCheck = actualNodePlatform, nodeVersion = process.versions.node } = {},
) {
  const base = path.join(workspace, "native-bundle");
  const request = JSON.parse(
    decoder.decode(readRegularBounded(path.join(workspace, ".elitea-code.json"), MAX_REQUEST_BYTES)),
  );
  const rawReady = readRegularBounded(path.join(base, READY), MAX_ENVELOPE_BYTES);
  const record = validateNodeEnvelope(rawReady, request.dependency_bundle_sha256);
  const requirements = bindNodeExecution(request, record);
  if (!platformCheck(record.platform) || !isNode26Revision(nodeVersion)) {
    fail("Node execution requires Node.js 26 on matching platform");
  }
  const [recordObj] = record.payload.objects;
  const lockBytes = readRegularBounded(path.join(base, LOCK_RECORD_NAME), recordObj.bytes);
  if (lockBytes.length !== recordObj.bytes || sha256Hex(lockBytes) !== recordObj.sha256) {
    fail("Node lock record mismatch during execution verification");
  }
  validateNodeLockRecord(lockBytes, record.payload.profile.node_revision, requirements);
  const modulesPath = path.join(base, NODE_MODULES_DIR);
  const modulesStat = fs.lstatSync(modulesPath);
  if (!modulesStat.isDirectory()) fail("Hydrated node_modules must be a real directory");
  return { record, allowedSpecs: new Set(requirements), nodeModulesRoot: modulesPath };
}

export function hydrationFailure(error) {
  return error?.name === "TimeoutError"
    ? { code: 124, line: '{"error":"native_hydration_deadline_exceeded"}\n' }
    : { code: 1, line: '{"error":"native_hydration_failed"}\n' };
}

const isEntrypoint =
  process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);

if (isEntrypoint) {
  try {
    if (process.argv.length !== 2) fail("Hydrator accepts no arguments");
    for (const method of ["log", "info", "warn", "error", "debug"]) {
      console[method] = () => {};
    }
    const rawDeadline = process.env.ELITEA_NATIVE_FINALIZATION_DEADLINE_UNIX_MS;
    if (!/^[0-9]{1,16}$/.test(rawDeadline ?? "")) fail("Invalid finalization deadline");
    const remainingMs = Number(rawDeadline) - Date.now();
    if (!Number.isSafeInteger(remainingMs) || remainingMs <= 0 || remainingMs > 27_000) {
      fail("Finalization deadline out of range");
    }
    await hydrateNode({
      deadlineMonotonicMs: performance.now() + remainingMs,
      ownedPhase: true,
    });
  } catch (error) {
    const failure = hydrationFailure(error);
    process.stderr.write(failure.line);
    process.exit(failure.code);
  }
}
