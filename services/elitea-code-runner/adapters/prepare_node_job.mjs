// Trusted holding preparer for Wave 7D Node.js 26 native jobs.
// Never evaluates user code; installs only from approved HTTPS registries with scripts disabled.
import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import {
  admitPackages,
  admitResolved,
  parsePackages,
  preparerFailureCode,
} from "./code_packages.mjs";
import {
  actualNodePlatform,
  canonical,
  checkNodeAuthorLock,
  createNodeEnvelope,
  decodeNodeJob,
  fail,
  isNode26Revision,
  LOCK_RECORD_NAME,
  MAX_ARCHIVE_COMPRESSED_BYTES,
  MAX_RECORD_BYTES,
  MAX_REQUEST_BYTES,
  NODE_MODULES_DIR,
  OFFLINE_INVALID_REGISTRY,
  packNodeModulesTarGzToFile,
  parseDependenciesManifest,
  parseJsonNoDuplicates,
  parsePackageSpec,
  PUBLIC_JSR_NPM_REGISTRY,
  readRegularBounded,
  resolveNodeRegistries,
  sha256Hex,
  validateNodeEnvelope,
  validateNodeLockRecord,
  validatePackageLock,
  writeImmutableAtomic,
} from "./node_bundle.mjs";

const encoder = new TextEncoder();
const decoder = new TextDecoder("utf-8", { fatal: true });
const MAX_SUBPROCESS_OUTPUT_BYTES = 1024 * 1024;
const NPM_BIN = "/usr/local/bin/npm";

function buildPackageJson(requirements, registries) {
  const dependencies = Object.create(null);
  let usesNpm = false;
  let usesJsr = false;
  for (const entry of requirements) {
    const parsed = entry;
    if (parsed.ecosystem === "npm") usesNpm = true;
    else if (parsed.ecosystem === "jsr") usesJsr = true;
    else fail("Unsupported package ecosystem");
    const wantSpec = parsed.spec ?? "latest";
    if (Object.hasOwn(dependencies, parsed.npmName)) {
      if (dependencies[parsed.npmName] !== wantSpec) {
        fail("Conflicting version specifications for the same package");
      }
      continue;
    }
    dependencies[parsed.npmName] = wantSpec;
  }
  if (usesNpm && registries.npm === null) {
    fail("npm packages are unavailable because no npm mirror registry is configured");
  }
  if (usesJsr && registries.jsr === null) {
    fail("JSR packages are unavailable because no JSR mirror registry is configured");
  }
  const sortedDeps = Object.fromEntries(
    Object.keys(dependencies)
      .sort()
      .map((k) => [k, dependencies[k]]),
  );
  return { private: true, dependencies: sortedDeps };
}

function buildNpmrc(registries) {
  const npmUrl = registries.npm ?? OFFLINE_INVALID_REGISTRY;
  const jsrUrl = registries.jsr ?? (registries.isPublic ? PUBLIC_JSR_NPM_REGISTRY : OFFLINE_INVALID_REGISTRY);
  if (!npmUrl.startsWith("https://") || !jsrUrl.startsWith("https://")) {
    fail("Registry URL must use https:");
  }
  return [
    "ignore-scripts=true",
    "audit=false",
    "fund=false",
    "bin-links=false",
    "package-lock=true",
    "update-notifier=false",
    "loglevel=silent",
    `registry=${npmUrl}`,
    `@jsr:registry=${jsrUrl}`,
    "",
  ].join("\n");
}

function npmEnv(installDir, cacheDir, npmrcPath) {
  return {
    HOME: installDir,
    TMPDIR: installDir,
    PATH: "/usr/local/bin:/usr/bin:/bin",
    npm_config_userconfig: npmrcPath,
    npm_config_globalconfig: "/dev/null",
    npm_config_cache: cacheDir,
    npm_config_ignore_scripts: "true",
    NODE_NO_WARNINGS: "1",
  };
}

function runNpmInstall(installDir, cacheDir, npmrcPath, remainingMs, npmBin = NPM_BIN) {
  if (remainingMs <= 0) throw new Error("deadline_exceeded");
  return new Promise((resolve, reject) => {
    const child = spawn(
      npmBin,
      [
        "install",
        "--ignore-scripts",
        "--omit=dev",
        "--no-audit",
        "--no-fund",
        "--no-bin-links",
        "--package-lock=true",
      ],
      {
        cwd: installDir,
        env: npmEnv(installDir, cacheDir, npmrcPath),
        stdio: ["ignore", "pipe", "pipe"],
      },
    );
    let outputBytes = 0;
    let settled = false;
    const finish = (err) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      if (err) {
        try {
          child.kill("SIGKILL");
        } catch {
          // Process already exited.
        }
        reject(err);
      } else {
        resolve();
      }
    };
    const timer = setTimeout(() => finish(new Error("deadline_exceeded")), remainingMs);
    const onData = (chunk) => {
      outputBytes += chunk.length;
      if (outputBytes > MAX_SUBPROCESS_OUTPUT_BYTES) {
        finish(new Error("npm output exceeded size bound"));
      }
    };
    child.stdout?.on("data", onData);
    child.stderr?.on("data", onData);
    child.on("error", (err) => finish(err));
    child.on("close", (code) => {
      if (code === 0) finish(null);
      else finish(new Error("npm install failed"));
    });
  });
}

export async function runNodePreparation({
  workspace = "/workspace",
  platformCheck = actualNodePlatform,
  nodeVersion = process.versions.node,
  installFn = runNpmInstall,
  npmBin = NPM_BIN,
  sleep = (ms) => new Promise((r) => setTimeout(r, ms)),
  now = () => Date.now(),
  mono = () => performance.now(),
} = {}) {
  const start = now();
  const started = mono();
  const job = decodeNodeJob(readRegularBounded(`${workspace}/.elitea-code.json`, MAX_REQUEST_BYTES));
  if (!platformCheck(job.platform) || !isNode26Revision(nodeVersion)) {
    fail("Node preparation requires pinned Node.js 26 on matching platform");
  }
  let deadline = started + job.timeout_seconds * 1000;
  const remaining = () => {
    const ms = deadline - mono();
    if (ms <= 0) throw new Error("deadline_exceeded");
    return ms;
  };
  const dir = path.join(workspace, "native-dependencies");
  const objectsDir = path.join(dir, "objects");
  const markerPath = path.join(workspace, ".elitea-native-preparation.json");

  let marker = null;
  try {
    marker = JSON.parse(decoder.decode(readRegularBounded(markerPath, 256 * 1024)));
  } catch (error) {
    if (error?.code !== "ENOENT") throw error;
  }

  const requirements = parseDependenciesManifest(job.source);
  const allowlist = parsePackages(job.packages);
  const registries = resolveNodeRegistries(job.registries);

  if (marker) {
    if (
      marker.revision !== 2 ||
      marker.status !== "resolved" ||
      marker.source_sha256 !== sha256Hex(job.source) ||
      marker.preparer_image_digest !== job.preparer_image_digest ||
      marker.policy_revision !== job.policy_revision ||
      marker.timeout_seconds !== job.timeout_seconds ||
      !Number.isSafeInteger(marker.started_unix_ms) ||
      marker.started_unix_ms > start ||
      marker.started_unix_ms <= 0 ||
      marker.deadline_unix_ms - marker.started_unix_ms !== job.timeout_seconds * 1000
    ) {
      fail("Existing Node preparation marker does not match request");
    }
    deadline = Math.min(deadline, started + marker.deadline_unix_ms - start);
    remaining();
    const expectedRoot = marker.bundle?.digest;
    const envelopeRaw = encoder.encode(canonical(marker.bundle));
    const envelope = validateNodeEnvelope(envelopeRaw, expectedRoot);
    const [recordObj, archiveObj] = envelope.payload.objects;
    const recordBytes = readRegularBounded(
      path.join(objectsDir, recordObj.name),
      recordObj.bytes,
    );
    if (recordBytes.length !== recordObj.bytes || sha256Hex(recordBytes) !== recordObj.sha256) {
      fail("Existing Node lock record blob mismatch");
    }
    validateNodeLockRecord(recordBytes, envelope.payload.profile.node_revision, requirements);
    const archiveBytes = readRegularBounded(
      path.join(objectsDir, archiveObj.name),
      archiveObj.bytes,
    );
    if (
      archiveBytes.length !== archiveObj.bytes ||
      sha256Hex(archiveBytes) !== archiveObj.sha256
    ) {
      fail("Existing Node archive blob mismatch");
    }
    const expectedEnvelope = createNodeEnvelope(job, {
      nodeRevision: envelope.payload.profile.node_revision,
      recordBytes,
      archiveBytes,
    });
    if (canonical(expectedEnvelope) !== canonical(marker.bundle)) {
      fail("Existing Node preparation marker envelope mismatch");
    }
  } else {
    const parsedEntries = requirements.map(parsePackageSpec);
    // Enforce allowlist BEFORE creating package.json or invoking npm.
    admitPackages(
      allowlist,
      parsedEntries.map(({ ecosystem, name, spec }) => ({ ecosystem, name, spec })),
    );

    fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
    fs.mkdirSync(objectsDir, { recursive: true, mode: 0o700 });

    const stagingDir = path.join(dir, `.stage-${process.pid}`);
    fs.mkdirSync(stagingDir, { mode: 0o700 });
    const archiveTemp = path.join(stagingDir, "node_modules.tar.gz");
    try {
      let packageLock = null;
      const modulesDir = path.join(stagingDir, NODE_MODULES_DIR);

      if (parsedEntries.length > 0) {
        const installDir = path.join(stagingDir, "install");
        const cacheDir = path.join(stagingDir, "npm-cache");
        fs.mkdirSync(installDir, { mode: 0o700 });
        fs.mkdirSync(cacheDir, { mode: 0o700 });
        const pkgJson = buildPackageJson(parsedEntries, registries);
        const npmrc = buildNpmrc(registries);
        const npmrcPath = path.join(installDir, ".npmrc");
        fs.writeFileSync(path.join(installDir, "package.json"), JSON.stringify(pkgJson), {
          mode: 0o600,
        });
        fs.writeFileSync(npmrcPath, npmrc, { mode: 0o600 });

        await installFn(installDir, cacheDir, npmrcPath, remaining(), npmBin);
        remaining();

        const lockRaw = readRegularBounded(
          path.join(installDir, "package-lock.json"),
          MAX_RECORD_BYTES,
        );
        const lockObj = parseJsonNoDuplicates(decoder.decode(lockRaw));
        const lockIndex = validatePackageLock(lockObj, registries.hosts);
        admitResolved(allowlist, lockIndex.resolvedPackages);
        checkNodeAuthorLock(lockIndex, job.author_lock);
        packageLock = lockObj;

        const installedModules = path.join(installDir, NODE_MODULES_DIR);
        if (!fs.existsSync(installedModules)) {
          fail("npm install completed without producing node_modules");
        }
        await packNodeModulesTarGzToFile(installedModules, archiveTemp);
      } else {
        // Zero-dependency fast path: still enforce author_lock (fail closed if non-empty),
        // skip npm completely, and emit empty valid tar.gz.
        checkNodeAuthorLock(
          { resolvedPackages: [], byNameVersion: new Map(), byResolved: new Map() },
          job.author_lock,
        );
        await packNodeModulesTarGzToFile(modulesDir, archiveTemp);
      }

      const recordObjData = {
        allowed_packages: job.packages ?? null,
        node_revision: nodeVersion,
        package_lock: packageLock,
        registries: job.registries ?? null,
        requirements,
        revision: 1,
      };
      const recordBytes = encoder.encode(canonical(recordObjData));
      if (recordBytes.length > MAX_RECORD_BYTES) {
        fail("Node lock record exceeds size bound");
      }
      validateNodeLockRecord(recordBytes, nodeVersion, requirements);

      const archiveBytes = readRegularBounded(archiveTemp, MAX_ARCHIVE_COMPRESSED_BYTES);
      const bundle = createNodeEnvelope(job, {
        nodeRevision: nodeVersion,
        recordBytes,
        archiveBytes,
      });
      // Self-check envelope before publishing objects/marker.
      validateNodeEnvelope(encoder.encode(canonical(bundle)), bundle.digest);

      const [recordEntry, archiveEntry] = bundle.payload.objects;
      writeImmutableAtomic(path.join(objectsDir, recordEntry.name), recordBytes, 0o644);
      writeImmutableAtomic(path.join(objectsDir, archiveEntry.name), archiveBytes, 0o644);
      writeImmutableAtomic(path.join(dir, LOCK_RECORD_NAME), recordBytes, 0o644);

      marker = {
        revision: 2,
        status: "resolved",
        source_sha256: bundle.source_sha256,
        preparer_image_digest: job.preparer_image_digest,
        policy_revision: job.policy_revision,
        timeout_seconds: job.timeout_seconds,
        started_unix_ms: start,
        deadline_unix_ms: start + job.timeout_seconds * 1000,
        bundle,
      };
      remaining();
      writeImmutableAtomic(markerPath, encoder.encode(canonical(marker)), 0o644);
    } finally {
      fs.rmSync(stagingDir, { recursive: true, force: true });
    }
  }

  while (true) {
    const ms = remaining();
    try {
      const release = fs.lstatSync(path.join(workspace, ".elitea-native-preparation-release"));
      if (!release.isFile() || release.size !== 0) fail("Invalid preparation release marker");
      return marker;
    } catch (error) {
      if (error?.code !== "ENOENT") throw error;
    }
    await sleep(Math.min(100, ms));
  }
}

export function nodePreparationFailure(error) {
  return (
    JSON.stringify({
      revision: 2,
      status: "failed",
      error: preparerFailureCode(error) ?? "native_preparation_failed",
    }) + "\n"
  );
}

const isEntrypoint =
  process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);

if (isEntrypoint) {
  try {
    if (process.argv.length !== 2) fail("Preparer accepts no arguments");
    for (const method of ["log", "info", "warn", "error", "debug"]) {
      console[method] = () => {};
    }
    await runNodePreparation();
  } catch (error) {
    process.stderr.write(nodePreparationFailure(error));
    process.exit(1);
  }
}
