// Trusted package-preparation entry point. It never executes the supplied Code.
import { loadPyodide } from "npm:pyodide@0.29.0";
import { preparePythonPackages } from "./preload.mjs";
import { discoverPythonRequirements } from "./python_requirements.mjs";
import {
  admitPackages,
  admitResolved,
  AuthorLockMismatch,
  declaredPython,
  parsePackages,
  parsePythonRegistries,
} from "./code_packages.mjs";

const encoder = new TextEncoder();
const MAX_FILE_BYTES = 32 * 1024 * 1024;
const MAX_BUNDLE_BYTES = 128 * 1024 * 1024;
const LOCK_NAME = "elitea-python-lock.json";
const BUNDLE_NAME = "elitea-python-bundle.json";

async function digest(bytes) {
  return Array.from(
    new Uint8Array(await crypto.subtle.digest("SHA-256", bytes)),
  )
    .map((byte) => byte.toString(16).padStart(2, "0")).join("");
}
function safeName(name, pattern) {
  return typeof name === "string" && name.length <= 256 &&
    pattern.exec(name)?.[0] === name;
}
function validDigest(value) {
  return typeof value === "string" && value.length === 64 &&
    /^[a-f0-9]+$/.test(value);
}
async function readRegular(path, maximum) {
  const stat = await Deno.lstat(path);
  if (!stat.isFile || stat.size > maximum) {
    throw new Error("Prepared package content requires a bounded regular file");
  }
  using file = await Deno.open(path, { read: true });
  const opened = await file.stat();
  if (!opened.isFile || opened.size !== stat.size || opened.ino !== stat.ino) {
    throw new Error("Prepared package content changed during verification");
  }
  const bytes = new Uint8Array(stat.size);
  let offset = 0;
  while (offset < bytes.length) {
    const count = await file.read(bytes.subarray(offset));
    if (count === null) {
      throw new Error("Prepared package content changed during verification");
    }
    offset += count;
  }
  if (await file.read(new Uint8Array(1)) !== null) {
    throw new Error("Prepared package content changed beyond its size bound");
  }
  return bytes;
}
async function fileEntry(directory, name) {
  if (!safeName(name, /^[A-Za-z0-9_.+-]+\.(whl|json)$/)) {
    throw new Error("Prepared package content requires a safe file name");
  }
  const path = `${directory}/${name}`;
  const maximum = name === LOCK_NAME ? 1024 * 1024 : MAX_FILE_BYTES;
  const bytes = await readRegular(path, maximum);
  return { name, bytes: bytes.length, sha256: await digest(bytes) };
}
async function inventory(directory, lock) {
  const names = new Set([LOCK_NAME]);
  const integrity = new Map();
  for (const entry of Object.values(lock.packages)) {
    if (
      !safeName(entry.file_name, /^[A-Za-z0-9_.+-]+\.whl$/) ||
      !validDigest(entry.sha256)
    ) {
      throw new Error(
        "Prepared Python lock contains invalid content references",
      );
    }
    if (
      integrity.has(entry.file_name) &&
      integrity.get(entry.file_name) !== entry.sha256
    ) {
      throw new Error("Prepared Python lock contains conflicting content");
    }
    integrity.set(entry.file_name, entry.sha256);
    names.add(entry.file_name);
  }
  if (names.size > 257) {
    throw new Error("Prepared Python bundle exceeds its file-count limit");
  }
  const files = [];
  let total = 0;
  for (const name of [...names].sort()) {
    const entry = await fileEntry(directory, name);
    total += entry.bytes;
    if (total > MAX_BUNDLE_BYTES) {
      throw new Error("Prepared Python bundle exceeds 128 MiB");
    }
    if (integrity.has(name) && integrity.get(name) !== entry.sha256) {
      throw new Error("Prepared Python wheel does not match the native lock");
    }
    files.push(entry);
  }
  return files;
}

// The preparer's own tooling: `preparePythonPackages` loads these from the
// Pyodide distribution before any requirement resolves. They are not a
// requirement of the Code, so the allowlist does not name them.
const PREPARER_TOOLING = new Set(["micropip", "packaging"]);

/**
 * The packages of a resolved Pyodide lock, transitive ones too, without the
 * preparer's own tooling. A resolved package is admitted by its name.
 */
export function resolvedPython(lock) {
  return Object.entries(lock?.packages ?? {})
    .map(([key, entry]) => entry?.name ?? key)
    .filter((name) => !PREPARER_TOOLING.has(String(name).toLowerCase()))
    .map((name) => ({ ecosystem: "pypi", name: String(name), spec: null }));
}

function pythonName(name) {
  return String(name).toLowerCase().replace(/[-_.]+/g, "-");
}

/**
 * An author lock (#3493) pins resolved wheels: an object of
 * `<name>@<version>` to the wheel's sha256 (the Pyodide lock's `sha256`).
 * Every pinned entry must be in the resolved lock with that digest (hex,
 * compared case-insensitively);
 * preparation fails otherwise. A package the author did not pin is not
 * checked here.
 */
export function checkPythonAuthorLock(lock, authorLock) {
  if (authorLock === undefined) return;
  const entries = authorLock && typeof authorLock === "object" &&
      !Array.isArray(authorLock)
    ? Object.entries(authorLock)
    : [];
  if (entries.length === 0) throw new Error("Author package lock is invalid");
  const resolved = new Map();
  for (const [key, entry] of Object.entries(lock?.packages ?? {})) {
    resolved.set(
      `${pythonName(entry?.name ?? key)}@${entry?.version}`,
      entry?.sha256,
    );
  }
  for (const [key, expected] of entries) {
    const at = key.lastIndexOf("@");
    const pinned = at > 0
      ? `${pythonName(key.slice(0, at))}@${key.slice(at + 1)}`
      : key;
    // The Pyodide lock records lowercase hex; a pin copied in uppercase
    // names the same digest.
    if (
      typeof expected !== "string" ||
      resolved.get(pinned) !== expected.toLowerCase()
    ) {
      // #3667: a typed refusal, reported as `author_lock_mismatch`.
      throw new AuthorLockMismatch();
    }
  }
}

export async function preparePythonCodePackages(
  directory,
  source,
  options = {},
) {
  try {
    await Deno.lstat(`${directory}/${BUNDLE_NAME}`);
    throw new Error(
      "Resolved bundles require verified reuse, not preparation in place",
    );
  } catch (error) {
    if (!(error instanceof Deno.errors.NotFound)) throw error;
  }
  // #3666: in mirror mode the Pyodide distribution mirror serves the
  // packages Pyodide itself distributes (the preparer's micropip and
  // packaging too), and micropip resolves from the PyPI mirror only.
  const registries = parsePythonRegistries(options.registries);
  const python = await loadPyodide({
    packageCacheDir: directory,
    ...(registries.pyodide ? { packageBaseUrl: registries.pyodide } : {}),
  });
  const plan = discoverPythonRequirements(python, source);
  if (plan.dynamic_installs) {
    throw new Error(
      "Dynamic package expressions are unsupported; use literal requirements in micropip.install",
    );
  }
  // #3492: the run's allowlist applies to every discovered requirement,
  // auto-loaded imports included (discovery adds them as requirements),
  // before micropip resolves or downloads anything.
  const allowlist = parsePackages(options.packages);
  admitPackages(allowlist, plan.requirements.map(declaredPython));
  const lock = await preparePythonPackages(directory, plan.requirements, {
    requireExactVersions: false,
    interpreter: python,
    ...(registries.pypi ? { indexUrls: [registries.pypi] } : {}),
    ...(registries.pyodide ? { packageBaseUrl: registries.pyodide } : {}),
    wheelHosts: registries.wheelHosts,
  });
  // Every resolved package, transitive ones too, before the bundle is
  // recorded: a refusal leaves only the staging directory, which the
  // caller discards.
  admitResolved(allowlist, resolvedPython(lock));
  checkPythonAuthorLock(lock, options.authorLock);
  const content = {
    revision: 1,
    runtime: "pyodide-0.29.0",
    requirements: plan.requirements,
    files: await inventory(directory, lock),
  };
  const bundle = {
    ...content,
    digest: await digest(encoder.encode(JSON.stringify(content))),
  };
  await Deno.writeTextFile(
    `${directory}/${BUNDLE_NAME}`,
    JSON.stringify(bundle),
    { createNew: true },
  );
  return bundle;
}

// Receipt reuse validates every byte. It never performs registry resolution.
export async function verifyPythonCodePackages(directory, expectedDigest) {
  if (
    !validDigest(expectedDigest)
  ) {
    throw new Error(
      "Bundle reuse requires its previously recorded content digest",
    );
  }
  const decoder = new TextDecoder("utf-8", { fatal: true });
  const bundle = JSON.parse(decoder.decode(
    await readRegular(`${directory}/${BUNDLE_NAME}`, 128 * 1024),
  ));
  if (bundle.revision !== 1 || bundle.runtime !== "pyodide-0.29.0") {
    throw new Error("Prepared Python bundle has an unsupported revision");
  }
  const lock = JSON.parse(decoder.decode(
    await readRegular(`${directory}/${LOCK_NAME}`, 1024 * 1024),
  ));
  const files = await inventory(directory, lock);
  const content = {
    revision: bundle.revision,
    runtime: bundle.runtime,
    requirements: bundle.requirements,
    files,
  };
  if (
    !Array.isArray(bundle.requirements) || bundle.requirements.length > 128 ||
    bundle.requirements.some((value) =>
      typeof value !== "string" || value.length === 0 || value.length > 256 ||
      !/^[\x20-\x7e]+$/.test(value)
    ) ||
    bundle.digest !== expectedDigest ||
    JSON.stringify(bundle.files) !== JSON.stringify(files) ||
    await digest(encoder.encode(JSON.stringify(content))) !== bundle.digest
  ) {
    throw new Error("Prepared Python bundle content changed after resolution");
  }
  return bundle;
}

if (import.meta.main) {
  if (Deno.args.length === 3 && Deno.args[0] === "--verify") {
    console.log(JSON.stringify(
      await verifyPythonCodePackages(Deno.args[1], Deno.args[2]),
    ));
  } else if (Deno.args.length === 2) {
    const [directory, sourcePath] = Deno.args;
    const bundle = await preparePythonCodePackages(
      directory,
      new TextDecoder("utf-8", { fatal: true }).decode(
        await readRegular(sourcePath, 256 * 1024),
      ),
    );
    console.log(JSON.stringify(bundle));
  } else {
    throw new Error(
      "Use <private-directory> <source-file>, or --verify <directory> <recorded-digest>",
    );
  }
}
