// Shared Wave 7D Node.js 26 native bundle helpers. Pure Node built-ins only.
import { createHash, randomBytes } from "node:crypto";
import fs, { constants as fsConstants } from "node:fs";
import path from "node:path";
import zlib from "node:zlib";
import {
  admitResolved,
  AuthorLockMismatch,
  authorLockShape,
  parsePackages,
  parseRegistries,
  registryDnsHost,
} from "./code_packages.mjs";
import { preparedCapabilities } from "./platform_prepared.mjs";

export { authorLockShape };

export const NODE_EXECUTION_POLICY = "node-native-v1";
export const NODE_PREPARATION_POLICY = "node-preparation-v1";
export const METADATA = "elitea-native-bundle-v2.json";
export const READY = "elitea-native-ready-v2.json";
export const LOCK_RECORD_NAME = "elitea-node-lock.json";
export const NODE_MODULES_DIR = "node_modules";
export const PUBLIC_JSR_NPM_REGISTRY = "https://npm.jsr.io/";
export const OFFLINE_INVALID_REGISTRY = "https://offline.invalid/";

export const MAX_REQUEST_BYTES = 1024 * 1024;
export const MAX_SOURCE_BYTES = 256 * 1024;
export const MAX_MANIFEST_BYTES = 64 * 1024;
export const MAX_REQUIREMENTS = 128;
export const MAX_ENVELOPE_BYTES = 128 * 1024;
export const MAX_PAYLOAD_BYTES = 126 * 1024;
export const MAX_RECORD_BYTES = 8 * 1024 * 1024;
export const MAX_ARCHIVE_COMPRESSED_BYTES = 128 * 1024 * 1024;
export const MAX_ARCHIVE_UNPACKED_BYTES = 256 * 1024 * 1024;
export const MAX_ARCHIVE_ENTRIES = 20_000;
export const MAX_ARCHIVE_PATH_DEPTH = 24;
export const MAX_ARCHIVE_PATH_LEN = 256;
export const MAX_JSON_DEPTH = 64;

const encoder = new TextEncoder();
const decoder = new TextDecoder("utf-8", { fatal: true });
const NOFOLLOW = fsConstants.O_NOFOLLOW;
const NONBLOCK = fsConstants.O_NONBLOCK;
const TAR_BLOCK = 512;
const ZERO_BLOCK = Buffer.alloc(TAR_BLOCK);
const MAX_TAR_HEADER_BYTES =
  MAX_ARCHIVE_UNPACKED_BYTES + MAX_ARCHIVE_ENTRIES * TAR_BLOCK * 2 + 65536;
const JSON_NUMBER_RE = /-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?/y;

export function fail(message = "Native dependencies differ from the admitted request") {
  throw new Error(message);
}

export function canonical(value) {
  if (Array.isArray(value)) return `[${value.map(canonical).join(",")}]`;
  if (value !== null && typeof value === "object") {
    return `{${Object.keys(value)
      .sort()
      .map((k) => `${JSON.stringify(k)}:${canonical(value[k])}`)
      .join(",")}}`;
  }
  return JSON.stringify(value);
}

export function sha256Hex(data) {
  const hash = createHash("sha256");
  hash.update(typeof data === "string" ? Buffer.from(data, "utf8") : data);
  return hash.digest("hex");
}

export function exactFields(value, names) {
  return (
    value !== null &&
    typeof value === "object" &&
    !Array.isArray(value) &&
    Object.keys(value).length === names.length &&
    names.every((k) => Object.hasOwn(value, k))
  );
}

export const isDigest = (value) =>
  typeof value === "string" && /^[a-f0-9]{64}$/.test(value);

export const isImageDigest = (value) =>
  typeof value === "string" && value.startsWith("sha256:") && isDigest(value.slice(7));

export function validPlatform(value) {
  return (
    exactFields(value, ["os", "arch", "abi"]) &&
    value.os === "linux" &&
    ["amd64", "arm64"].includes(value.arch) &&
    value.abi === "gnu"
  );
}

export function actualNodePlatform(value) {
  const arch =
    process.arch === "x64" ? "amd64" : process.arch === "arm64" ? "arm64" : "";
  return validPlatform(value) && process.platform === "linux" && value.arch === arch;
}

export function isNode26Revision(value) {
  return typeof value === "string" && /^26\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/.test(value);
}

// Strict JSON parser rejecting duplicate object keys, trailing tokens,
// non-finite numbers, and nesting deeper than maxDepth.
export function parseJsonNoDuplicates(text, maxDepth = MAX_JSON_DEPTH) {
  if (typeof text !== "string" || text.length === 0) fail("JSON input is invalid");
  let index = 0;
  const skipWs = () => {
    while (index < text.length) {
      const ch = text.charCodeAt(index);
      if (ch === 0x20 || ch === 0x09 || ch === 0x0a || ch === 0x0d) index++;
      else break;
    }
  };
  const readString = () => {
    const start = index++;
    let escaped = false;
    while (index < text.length) {
      const ch = text.charCodeAt(index++);
      if (!escaped && ch === 0x22) {
        try {
          return JSON.parse(text.slice(start, index));
        } catch {
          fail("JSON string is invalid");
        }
      }
      if (!escaped && ch < 0x20) fail("JSON string contains control character");
      escaped = !escaped && ch === 0x5c;
    }
    fail("JSON string is unterminated");
  };
  const readValue = (depth) => {
    if (depth > maxDepth) fail("JSON nesting depth exceeded");
    skipWs();
    if (index >= text.length) fail("Unexpected end of JSON input");
    const ch = text[index];
    if (ch === '"') return readString();
    if (ch === "{" || ch === "[") {
      const isObj = ch === "{";
      const end = isObj ? "}" : "]";
      const out = isObj ? Object.create(null) : [];
      index++;
      skipWs();
      if (text[index] === end) {
        index++;
        return out;
      }
      for (;;) {
        if (isObj) {
          if (text[index] !== '"') fail("JSON object key must be a string");
          const key = readString();
          if (Object.hasOwn(out, key)) fail("JSON object contains duplicate key");
          skipWs();
          if (text[index++] !== ":") fail("Expected colon after JSON object key");
          out[key] = readValue(depth + 1);
        } else {
          out.push(readValue(depth + 1));
        }
        skipWs();
        const next = text[index++];
        if (next === end) return out;
        if (next !== ",") fail("Expected comma or closing delimiter in JSON");
        skipWs();
      }
    }
    if (text.startsWith("null", index)) {
      index += 4;
      return null;
    }
    if (text.startsWith("true", index)) {
      index += 4;
      return true;
    }
    if (text.startsWith("false", index)) {
      index += 5;
      return false;
    }
    JSON_NUMBER_RE.lastIndex = index;
    const numMatch = JSON_NUMBER_RE.exec(text);
    if (!numMatch) fail("Invalid JSON token");
    index = JSON_NUMBER_RE.lastIndex;
    const num = Number(numMatch[0]);
    if (!Number.isFinite(num)) fail("Non-finite JSON number");
    return num;
  };
  const result = readValue(0);
  skipWs();
  if (index !== text.length) fail("Trailing data after JSON value");
  return result;
}

function assertNoFollowSupported() {
  if (!NOFOLLOW || !NONBLOCK) fail("Platform lacks O_NOFOLLOW/O_NONBLOCK support");
}

export function readRegularBounded(filePath, maximum) {
  assertNoFollowSupported();
  const before = fs.lstatSync(filePath);
  if (!before.isFile() || before.size > maximum) fail("Expected bounded regular file");
  const fd = fs.openSync(filePath, fsConstants.O_RDONLY | NOFOLLOW | NONBLOCK);
  try {
    const opened = fs.fstatSync(fd);
    if (
      !opened.isFile() ||
      opened.ino !== before.ino ||
      opened.dev !== before.dev ||
      opened.size !== before.size ||
      opened.size > maximum
    ) {
      fail("File changed during bounded read");
    }
    const buf = Buffer.allocUnsafe(opened.size);
    let offset = 0;
    while (offset < buf.length) {
      const n = fs.readSync(fd, buf, offset, buf.length - offset, null);
      if (n <= 0) fail("Unexpected EOF during bounded read");
      offset += n;
    }
    const extra = Buffer.allocUnsafe(1);
    if (fs.readSync(fd, extra, 0, 1, null) !== 0) fail("File grew during bounded read");
    return new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength);
  } finally {
    fs.closeSync(fd);
  }
}

export function writeImmutableAtomic(filePath, bytes, mode = 0o644) {
  assertNoFollowSupported();
  const data = Buffer.isBuffer(bytes) ? bytes : Buffer.from(bytes);
  const compareExisting = () => {
    const existing = readRegularBounded(filePath, data.length);
    if (existing.length !== data.length || sha256Hex(existing) !== sha256Hex(data)) {
      fail("Immutable file already exists with different bytes");
    }
  };
  try {
    compareExisting();
    return;
  } catch (error) {
    if (error?.code !== "ENOENT") throw error;
  }
  const dir = path.dirname(filePath);
  const tempPath = path.join(dir, `.native-publish-${process.pid}-${randomBytes(8).toString("hex")}`);
  let fd;
  try {
    fd = fs.openSync(
      tempPath,
      fsConstants.O_WRONLY | fsConstants.O_CREAT | fsConstants.O_EXCL | NOFOLLOW,
      mode,
    );
    let offset = 0;
    while (offset < data.length) {
      const n = fs.writeSync(fd, data, offset, data.length - offset);
      if (n <= 0) fail("Short write during atomic publish");
      offset += n;
    }
    fs.fsyncSync(fd);
    fs.closeSync(fd);
    fd = undefined;
    try {
      fs.linkSync(tempPath, filePath);
    } catch (error) {
      if (error?.code !== "EEXIST") throw error;
      compareExisting();
    }
  } finally {
    if (fd !== undefined) {
      try {
        fs.closeSync(fd);
      } catch {
        // Ignore close error on cleanup.
      }
    }
    try {
      fs.unlinkSync(tempPath);
    } catch {
      // Ignore missing temp file on cleanup.
    }
  }
}

function exactMatch(value, regex) {
  return typeof value === "string" && regex.exec(value)?.[0] === value;
}

export function packageReference(value) {
  if (typeof value !== "string" || value.length === 0 || value.length > 256) return false;
  if (value.split("/").some((part) => part === "." || part === "..")) return false;
  const version = "(?:@[a-zA-Z0-9*^~<>=|.+ -]+)?";
  const subpath = "(?:/[a-zA-Z0-9_.-]+)*";
  const matches =
    exactMatch(
      value,
      new RegExp(`^npm:(?:@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*${version}${subpath}$`),
    ) ||
    exactMatch(
      value,
      new RegExp(`^jsr:@[a-z0-9][a-z0-9_-]*/[a-z0-9][a-z0-9_-]*${version}${subpath}$`),
    );
  if (!matches) return false;
  const rest = value.slice(value.indexOf(":") + 1);
  const nameSegments = rest.startsWith("@") ? 2 : 1;
  const head = rest.split("/").slice(0, nameSegments).join("/");
  const at = head.startsWith("@") ? head.indexOf("@", 1) : head.indexOf("@");
  if (at >= 0) {
    const spec = head.slice(at + 1);
    if (spec.length === 0 || spec.trim() !== spec || spec === ".") {
      return false;
    }
  }
  return true;
}

export function parsePackageSpec(entry) {
  if (!packageReference(entry)) fail("Invalid package specifier in dependencies manifest");
  const colon = entry.indexOf(":");
  const ecosystem = entry.slice(0, colon);
  const rest = entry.slice(colon + 1);
  const nameSegments = rest.startsWith("@") ? 2 : 1;
  const parts = rest.split("/");
  const head = parts.slice(0, nameSegments).join("/");
  const subpathParts = parts.slice(nameSegments);
  const at = head.startsWith("@") ? head.indexOf("@", 1) : head.indexOf("@");
  const name = at < 0 ? head : head.slice(0, at);
  const spec = at < 0 ? null : head.slice(at + 1);
  if (!name || spec === "") fail("Invalid package name or version spec");
  let npmName = name;
  if (ecosystem === "jsr") {
    const slash = name.indexOf("/");
    if (!name.startsWith("@") || slash < 2) fail("Invalid JSR package name");
    const scope = name.slice(1, slash);
    const pkg = name.slice(slash + 1);
    npmName = `@jsr/${scope}__${pkg}`;
  }
  const subpath = subpathParts.length > 0 ? subpathParts.join("/") : null;
  return { ecosystem, name, spec, npmName, subpath, raw: entry };
}

export function parseDependenciesManifest(text) {
  if (
    typeof text !== "string" ||
    text.length === 0 ||
    !text.isWellFormed() ||
    text.includes("\0") ||
    encoder.encode(text).length > MAX_MANIFEST_BYTES
  ) {
    fail("Dependencies manifest is invalid");
  }
  let parsed;
  try {
    parsed = JSON.parse(text);
  } catch {
    fail("Dependencies manifest is not valid JSON");
  }
  if (!Array.isArray(parsed) || parsed.length > MAX_REQUIREMENTS) {
    fail("Dependencies manifest must be a bounded JSON array");
  }
  for (let i = 0; i < parsed.length; i++) {
    const entry = parsed[i];
    if (typeof entry !== "string" || !packageReference(entry)) {
      fail("Dependencies manifest contains an invalid package entry");
    }
    if (i > 0 && entry <= parsed[i - 1]) {
      fail("Dependencies manifest entries must be unique and sorted");
    }
  }
  if (JSON.stringify(parsed) !== text) {
    fail("Dependencies manifest must use canonical JSON array encoding");
  }
  return parsed;
}

const JOB_FIELDS = [
  "revision",
  "language",
  "source",
  "preparer_image_digest",
  "policy_revision",
  "timeout_seconds",
  "platform",
  "execution_image_digest",
  "execution_policy_revision",
];

function sortedLock(lock) {
  return Object.fromEntries(
    Object.keys(lock)
      .sort()
      .map((key) => [key, lock[key]]),
  );
}

export function decodeNodeJob(raw) {
  if (raw.length > MAX_REQUEST_BYTES) fail("Preparation job exceeds size bound");
  const text = decoder.decode(raw);
  const job = parseJsonNoDuplicates(text, 8);
  const hasPackages = Object.hasOwn(job, "packages");
  if (
    hasPackages &&
    (!Array.isArray(job.packages) || job.packages.some((v) => typeof v !== "string"))
  ) {
    fail("Preparation job packages field is invalid");
  }
  const hasRegistries = Object.hasOwn(job, "registries");
  if (hasRegistries) {
    try {
      parseRegistries(job.registries);
    } catch {
      fail("Preparation job registries field is invalid");
    }
  }
  const hasAuthorLock = Object.hasOwn(job, "author_lock");
  if (hasAuthorLock && !authorLockShape(job.author_lock)) {
    fail("Preparation job author_lock field is invalid");
  }
  const optional = [
    ...(hasPackages ? ["packages"] : []),
    ...(hasRegistries ? ["registries"] : []),
    ...(hasAuthorLock ? ["author_lock"] : []),
  ];
  if (
    !exactFields(job, [...JOB_FIELDS, ...optional]) ||
    job.revision !== 2 ||
    !["javascript", "typescript"].includes(job.language) ||
    !validPlatform(job.platform) ||
    job.policy_revision !== NODE_PREPARATION_POLICY ||
    job.execution_policy_revision !== NODE_EXECUTION_POLICY ||
    !isImageDigest(job.preparer_image_digest) ||
    !isImageDigest(job.execution_image_digest) ||
    !Number.isInteger(job.timeout_seconds) ||
    job.timeout_seconds < 1 ||
    job.timeout_seconds > 120
  ) {
    fail("Preparation job shape or policy revision is invalid");
  }
  parseDependenciesManifest(job.source);
  const ordered = {
    revision: job.revision,
    language: job.language,
    source: job.source,
    preparer_image_digest: job.preparer_image_digest,
    policy_revision: job.policy_revision,
    timeout_seconds: job.timeout_seconds,
    platform: {
      os: job.platform.os,
      arch: job.platform.arch,
      abi: job.platform.abi,
    },
    execution_image_digest: job.execution_image_digest,
    execution_policy_revision: job.execution_policy_revision,
    ...(hasPackages ? { packages: job.packages } : {}),
    ...(hasRegistries
      ? {
          registries: {
            ...(Object.hasOwn(job.registries, "npm") ? { npm: job.registries.npm } : {}),
            ...(Object.hasOwn(job.registries, "jsr") ? { jsr: job.registries.jsr } : {}),
          },
        }
      : {}),
    ...(hasAuthorLock ? { author_lock: sortedLock(job.author_lock) } : {}),
  };
  if (JSON.stringify(ordered) !== text) fail("Preparation job is not canonically serialized");
  return ordered;
}

export function preparationFingerprint(job) {
  const bytes = encoder.encode(JSON.stringify(job));
  const prefix = encoder.encode("elitea.sandbox.preparation-job.v1\0");
  const size = new Uint8Array(8);
  new DataView(size.buffer).setBigUint64(0, BigInt(bytes.length), false);
  const all = new Uint8Array(prefix.length + 8 + bytes.length);
  all.set(prefix);
  all.set(size, prefix.length);
  all.set(bytes, prefix.length + 8);
  return sha256Hex(all);
}

export function resolveNodeRegistries(rawRegistries) {
  if (rawRegistries === undefined) {
    return {
      isPublic: true,
      npm: "https://registry.npmjs.org/",
      jsr: PUBLIC_JSR_NPM_REGISTRY,
      hosts: { npm: ["registry.npmjs.org"], jsr: ["npm.jsr.io"] },
    };
  }
  const parsed = parseRegistries(rawRegistries);
  return {
    isPublic: false,
    npm: parsed.npm,
    jsr: parsed.jsr,
    hosts: parsed.hosts,
  };
}

function isValidIntegrity(integrity) {
  if (typeof integrity !== "string") return false;
  const match = /^(sha256|sha512)-([A-Za-z0-9+/]+={0,2})$/.exec(integrity);
  if (!match) return false;
  const expectedBytes = match[1] === "sha256" ? 32 : 64;
  const decoded = Buffer.from(match[2], "base64");
  return decoded.length === expectedBytes && decoded.toString("base64") === match[2];
}

function isValidLockPackageKey(key) {
  if (typeof key !== "string" || !key.startsWith("node_modules/") || key.length > 512) {
    return null;
  }
  if (key.includes("\\") || key.includes("\0") || /[\x00-\x1f\x7f]/.test(key)) return null;
  const parts = key.split("/");
  if (parts.some((seg) => !seg || seg === "." || seg === "..")) return null;
  const lastNm = key.lastIndexOf("node_modules/");
  const pkgName = key.slice(lastNm + "node_modules/".length);
  if (!pkgName) return null;
  const pkgParts = pkgName.split("/");
  if (pkgParts.length === 1 && /^[a-z0-9][a-z0-9._-]*$/.test(pkgParts[0])) {
    return pkgName;
  }
  if (
    pkgParts.length === 2 &&
    /^@[a-z0-9][a-z0-9._-]*$/.test(pkgParts[0]) &&
    /^[a-z0-9][a-z0-9._-]*$/.test(pkgParts[1])
  ) {
    return pkgName;
  }
  return null;
}

export function validatePackageLock(lock, registryHosts) {
  if (!lock || typeof lock !== "object" || Array.isArray(lock)) {
    fail("package-lock.json must be an object");
  }
  if (lock.lockfileVersion !== 2 && lock.lockfileVersion !== 3) {
    fail("package-lock.json must use lockfileVersion 2 or 3");
  }
  const packages = lock.packages;
  if (!packages || typeof packages !== "object" || Array.isArray(packages)) {
    fail("package-lock.json packages table is missing");
  }
  const resolvedPackages = [];
  const byNameVersion = new Map();
  const byResolved = new Map();
  const addIntegrity = (map, key, integrity) => {
    let set = map.get(key);
    if (!set) {
      set = new Set();
      map.set(key, set);
    }
    set.add(integrity);
  };
  for (const [key, entry] of Object.entries(packages)) {
    if (key === "") {
      if (!entry || typeof entry !== "object" || Array.isArray(entry)) {
        fail("package-lock.json root package entry is invalid");
      }
      if (entry.link === true) fail("package-lock.json root entry contains a forbidden link");
      if (Object.hasOwn(entry, "resolved")) {
        fail("package-lock.json root entry must not contain a resolved URL");
      }
      continue;
    }
    const pkgName = isValidLockPackageKey(key);
    if (!pkgName) fail("package-lock.json contains an invalid package path");
    if (!entry || typeof entry !== "object" || Array.isArray(entry)) {
      fail("package-lock.json contains an invalid package entry");
    }
    if (entry.link === true) fail(`Package ${pkgName} is a link to another folder; links are not allowed in the packages of a Code node`);
    if (entry.name !== undefined && entry.name !== pkgName) {
      fail(`Package ${key} is installed under another name (${entry.name}); aliased packages are not allowed`);
    }
    if (
      typeof entry.version !== "string" ||
      entry.version.length === 0 ||
      entry.version.length > 128 ||
      /[\x00-\x20\x7f]/.test(entry.version)
    ) {
      fail("package-lock.json contains an invalid package version");
    }
    if (typeof entry.resolved !== "string" || !entry.resolved.startsWith("https://")) {
      fail("package-lock.json contains a non-HTTPS or missing resolved URL");
    }
    let url;
    try {
      url = new URL(entry.resolved);
    } catch {
      fail("package-lock.json contains an unparseable resolved URL");
    }
    if (
      url.protocol !== "https:" ||
      url.username ||
      url.password ||
      url.port ||
      url.search ||
      url.hash ||
      !registryDnsHost(url.hostname)
    ) {
      fail("package-lock.json contains an unsafe resolved URL");
    }
    const isJsr = pkgName.startsWith("@jsr/");
    const allowedHosts = isJsr ? registryHosts.jsr : registryHosts.npm;
    if (!allowedHosts.includes(url.hostname)) {
      fail("package-lock.json resolved URL uses an unapproved registry host");
    }
    if (!isValidIntegrity(entry.integrity)) {
      fail(
        typeof entry.integrity === "string" && entry.integrity.startsWith("sha1-")
          ? `Package ${pkgName}@${entry.version} has only a sha1 checksum; a sha256 or sha512 checksum is required`
          : `Package ${pkgName}@${entry.version} has no valid sha256 or sha512 checksum`,
      );
    }
    if (isJsr) {
      const jsrMatch = /^@jsr\/([a-z0-9][a-z0-9_-]*)__([a-z0-9][a-z0-9_-]*)$/.exec(pkgName);
      if (!jsrMatch) fail("package-lock.json contains an invalid @jsr package name");
      const jsrName = `@${jsrMatch[1]}/${jsrMatch[2]}`;
      resolvedPackages.push({ ecosystem: "jsr", name: jsrName, spec: null });
      addIntegrity(byNameVersion, `${jsrName}@${entry.version}`, entry.integrity);
    } else {
      resolvedPackages.push({ ecosystem: "npm", name: pkgName, spec: null });
    }
    addIntegrity(byNameVersion, `${pkgName}@${entry.version}`, entry.integrity);
    addIntegrity(byResolved, entry.resolved, entry.integrity);
  }
  return { resolvedPackages, byNameVersion, byResolved };
}

export function checkNodeAuthorLock(lockIndex, authorLock) {
  if (authorLock === undefined || authorLock === null) return;
  if (!authorLockShape(authorLock)) fail("Author package lock is invalid");
  for (const [key, expected] of Object.entries(authorLock)) {
    const matches = key.startsWith("https://")
      ? lockIndex.byResolved.get(key)
      : lockIndex.byNameVersion.get(key);
    if (!matches || matches.size !== 1 || !matches.has(expected)) {
      throw new AuthorLockMismatch();
    }
  }
}

export function validateNodeLockRecord(recordBytes, expectedNodeRevision, expectedRequirements) {
  if (recordBytes.length === 0 || recordBytes.length > MAX_RECORD_BYTES) {
    fail("Node lock record exceeds size bound");
  }
  const text = decoder.decode(recordBytes);
  const record = parseJsonNoDuplicates(text, MAX_JSON_DEPTH);
  if (
    !exactFields(record, [
      "revision",
      "node_revision",
      "requirements",
      "package_lock",
      "registries",
      "allowed_packages",
    ]) ||
    record.revision !== 1 ||
    !isNode26Revision(record.node_revision) ||
    record.node_revision !== expectedNodeRevision ||
    !Array.isArray(record.requirements) ||
    canonical(record.requirements) !== canonical(expectedRequirements)
  ) {
    fail("Node lock record metadata is invalid");
  }
  const registries = resolveNodeRegistries(
    record.registries === null ? undefined : record.registries,
  );
  const allowlist = parsePackages(
    record.allowed_packages === null ? undefined : record.allowed_packages,
  );
  if (expectedRequirements.length === 0) {
    if (record.package_lock !== null) fail("Zero-dependency record must not carry a package lock");
    return record;
  }
  const lockIndex = validatePackageLock(record.package_lock, registries.hosts);
  admitResolved(allowlist, lockIndex.resolvedPackages);
  return record;
}

export function createNodeEnvelope(job, { nodeRevision, recordBytes, archiveBytes }) {
  if (!isNode26Revision(nodeRevision)) fail("Node runtime revision must be 26.x.x");
  if (recordBytes.length < 1 || recordBytes.length > MAX_RECORD_BYTES) {
    fail("Node lock record exceeds size bound");
  }
  if (archiveBytes.length < 1 || archiveBytes.length > MAX_ARCHIVE_COMPRESSED_BYTES) {
    fail("Node modules archive exceeds size bound");
  }
  const recordSha = sha256Hex(recordBytes);
  const archiveSha = sha256Hex(archiveBytes);
  if (recordSha === archiveSha) fail("Node bundle objects must have distinct digests");
  const preparationSha = preparationFingerprint(job);
  const declarationSha = sha256Hex(job.source);
  const payload = {
    declaration_sha256: declarationSha,
    objects: [
      { bytes: recordBytes.length, name: `${recordSha}.blob`, role: "record", sha256: recordSha },
      { bytes: archiveBytes.length, name: `${archiveSha}.blob`, role: "archive", sha256: archiveSha },
    ],
    preparation_sha256: preparationSha,
    profile: {
      arch: job.platform.arch,
      execution_image: job.execution_image_digest,
      node_revision: nodeRevision,
      os: job.platform.os,
      policy_revision: job.execution_policy_revision,
      preparation_image: job.preparer_image_digest,
    },
    revision: 1,
  };
  if (encoder.encode(canonical(payload)).length > MAX_PAYLOAD_BYTES) {
    fail("Node bundle payload exceeds size bound");
  }
  const content = {
    execution_image_digest: job.execution_image_digest,
    execution_policy_revision: job.execution_policy_revision,
    kind: "node",
    language: job.language,
    payload,
    platform: {
      abi: job.platform.abi,
      arch: job.platform.arch,
      os: job.platform.os,
    },
    preparation_sha256: preparationSha,
    revision: 2,
    source_sha256: declarationSha,
  };
  const envelope = {
    ...content,
    digest: sha256Hex(canonical(content)),
  };
  if (encoder.encode(canonical(envelope)).length > MAX_ENVELOPE_BYTES) {
    fail("Node bundle envelope exceeds size bound");
  }
  return envelope;
}

export function validateNodeEnvelope(raw, expectedRoot) {
  if (raw.length === 0 || raw.length > MAX_ENVELOPE_BYTES || !isDigest(expectedRoot)) {
    fail("Node bundle envelope size or digest is invalid");
  }
  const text = decoder.decode(raw);
  const r = parseJsonNoDuplicates(text, 16);
  if (
    !exactFields(r, [
      "revision",
      "kind",
      "language",
      "platform",
      "preparation_sha256",
      "source_sha256",
      "execution_image_digest",
      "execution_policy_revision",
      "payload",
      "digest",
    ]) ||
    r.revision !== 2 ||
    r.kind !== "node" ||
    !["javascript", "typescript"].includes(r.language) ||
    !validPlatform(r.platform) ||
    !isDigest(r.preparation_sha256) ||
    !isDigest(r.source_sha256) ||
    !isImageDigest(r.execution_image_digest) ||
    r.execution_policy_revision !== NODE_EXECUTION_POLICY ||
    r.digest !== expectedRoot ||
    canonical(r) !== text
  ) {
    fail("Node bundle envelope fields are invalid");
  }
  const p = r.payload;
  if (
    !exactFields(p, ["revision", "preparation_sha256", "declaration_sha256", "profile", "objects"]) ||
    p.revision !== 1 ||
    p.preparation_sha256 !== r.preparation_sha256 ||
    p.declaration_sha256 !== r.source_sha256 ||
    !Array.isArray(p.objects) ||
    p.objects.length !== 2
  ) {
    fail("Node bundle payload is invalid");
  }
  const prof = p.profile;
  if (
    !exactFields(prof, [
      "os",
      "arch",
      "node_revision",
      "execution_image",
      "preparation_image",
      "policy_revision",
    ]) ||
    prof.os !== r.platform.os ||
    prof.arch !== r.platform.arch ||
    !isNode26Revision(prof.node_revision) ||
    prof.execution_image !== r.execution_image_digest ||
    !isImageDigest(prof.preparation_image) ||
    prof.policy_revision !== r.execution_policy_revision
  ) {
    fail("Node bundle profile does not match envelope");
  }
  const [recordObj, archiveObj] = p.objects;
  if (
    !exactFields(recordObj, ["role", "name", "bytes", "sha256"]) ||
    recordObj.role !== "record" ||
    !isDigest(recordObj.sha256) ||
    recordObj.name !== `${recordObj.sha256}.blob` ||
    !Number.isSafeInteger(recordObj.bytes) ||
    recordObj.bytes < 1 ||
    recordObj.bytes > MAX_RECORD_BYTES ||
    !exactFields(archiveObj, ["role", "name", "bytes", "sha256"]) ||
    archiveObj.role !== "archive" ||
    !isDigest(archiveObj.sha256) ||
    archiveObj.name !== `${archiveObj.sha256}.blob` ||
    !Number.isSafeInteger(archiveObj.bytes) ||
    archiveObj.bytes < 1 ||
    archiveObj.bytes > MAX_ARCHIVE_COMPRESSED_BYTES ||
    recordObj.name === archiveObj.name
  ) {
    fail("Node bundle objects are invalid");
  }
  const { digest: _digest, ...content } = r;
  if (sha256Hex(canonical(content)) !== expectedRoot) {
    fail("Node bundle envelope digest mismatch");
  }
  return r;
}

export function bindNodeExecution(request, record) {
  const n = request?.native_dependencies;
  if (
    preparedCapabilities(request).baseRevision !== 3 ||
    request.dependency_bundle_sha256 !== record.digest ||
    !exactFields(n, [
      "kind",
      "platform",
      "preparation_sha256",
      "source_sha256",
      "dependencies_manifest",
    ]) ||
    n.kind !== "node" ||
    n.kind !== record.kind ||
    request.language !== record.language ||
    canonical(n.platform) !== canonical(record.platform) ||
    n.preparation_sha256 !== record.preparation_sha256 ||
    n.source_sha256 !== record.source_sha256 ||
    request.image_digest !== record.execution_image_digest ||
    request.policy_revision !== NODE_EXECUTION_POLICY ||
    request.policy_revision !== record.execution_policy_revision ||
    typeof request.source !== "string" ||
    encoder.encode(request.source).length > MAX_SOURCE_BYTES
  ) {
    fail("Node execution request does not match bundle envelope");
  }
  const requirements = parseDependenciesManifest(n.dependencies_manifest);
  if (sha256Hex(n.dependencies_manifest) !== record.source_sha256) {
    fail("Node dependencies manifest digest mismatch");
  }
  return requirements;
}

export function validateArchivePath(relPath) {
  if (typeof relPath !== "string" || relPath.length === 0) {
    fail("Archive entry path is empty");
  }
  if (Buffer.byteLength(relPath, "utf8") > MAX_ARCHIVE_PATH_LEN) {
    fail("Archive entry path exceeds maximum length");
  }
  if (
    relPath.startsWith("/") ||
    relPath.endsWith("/") ||
    relPath.includes("\\") ||
    /[\x00-\x1f\x7f]/.test(relPath)
  ) {
    fail("Archive entry path contains forbidden characters");
  }
  const segments = relPath.split("/");
  if (segments.length > MAX_ARCHIVE_PATH_DEPTH) {
    fail("Archive entry path exceeds maximum depth");
  }
  for (const seg of segments) {
    if (!seg || seg === "." || seg === "..") {
      fail("Archive entry path contains traversal or empty segment");
    }
  }
  return relPath;
}

function splitUstarPath(tarPath) {
  const bytes = Buffer.from(tarPath, "utf8");
  if (bytes.length <= 100) return { name: bytes, prefix: Buffer.alloc(0) };
  for (let i = Math.min(155, bytes.length - 1); i >= 1; i--) {
    if (bytes[i] === 0x2f && bytes.length - i - 1 <= 100 && bytes.length - i - 1 > 0) {
      return { name: bytes.subarray(i + 1), prefix: bytes.subarray(0, i) };
    }
  }
  fail("Archive entry path cannot be represented in POSIX ustar header");
}

function writeOctal(buf, offset, width, value) {
  const oct = value.toString(8);
  if (oct.length >= width) fail("Archive header numeric field overflow");
  buf.write(oct.padStart(width - 1, "0") + "\0", offset, width, "ascii");
}

function buildUstarHeader(tarPath, typeflag, size, mode) {
  const { name, prefix } = splitUstarPath(tarPath);
  const header = Buffer.alloc(TAR_BLOCK);
  name.copy(header, 0);
  writeOctal(header, 100, 8, mode);
  writeOctal(header, 108, 8, 0); // uid
  writeOctal(header, 116, 8, 0); // gid
  writeOctal(header, 124, 12, size);
  writeOctal(header, 136, 12, 0); // mtime
  header.fill(0x20, 148, 156); // checksum placeholder
  header[156] = typeflag.charCodeAt(0);
  header.write("ustar\0", 257, 6, "ascii");
  header.write("00", 263, 2, "ascii");
  if (prefix.length > 0) prefix.copy(header, 345);
  let sum = 0;
  for (let i = 0; i < TAR_BLOCK; i++) sum += header[i];
  const chk = sum.toString(8).padStart(6, "0") + "\0 ";
  header.write(chk, 148, 8, "ascii");
  return header;
}

function collectNodeModulesEntries(rootDir) {
  const entries = [];
  if (!fs.existsSync(rootDir)) return entries;
  const rootStat = fs.lstatSync(rootDir);
  if (!rootStat.isDirectory()) fail("node_modules must be a real directory");
  const walk = (relDir) => {
    const absDir = relDir ? path.join(rootDir, relDir) : rootDir;
    const names = fs.readdirSync(absDir).sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
    for (const name of names) {
      const relPath = relDir ? `${relDir}/${name}` : name;
      validateArchivePath(relPath);
      if (entries.length >= MAX_ARCHIVE_ENTRIES) {
        fail("node_modules archive exceeds maximum entry count");
      }
      const absPath = path.join(absDir, name);
      const stat = fs.lstatSync(absPath);
      if (stat.isDirectory()) {
        // Inherited POSIX setgid (0o2000) occurs on Linux/K8s fsGroup directories;
        // packer normalizes emitted tar directory headers to 0o755.
        if ((stat.mode & 0o5000) !== 0) {
          fail("node_modules contains forbidden setuid/sticky directory");
        }
        entries.push({ relPath, absPath, kind: "dir", size: 0, ino: stat.ino, dev: stat.dev });
        walk(relPath);
      } else if (stat.isFile()) {
        if ((stat.mode & 0o7000) !== 0) {
          fail("node_modules contains forbidden setuid/setgid/sticky entry");
        }
        if (stat.nlink > 1) fail("node_modules contains forbidden hardlink");
        entries.push({
          relPath,
          absPath,
          kind: "file",
          size: stat.size,
          ino: stat.ino,
          dev: stat.dev,
        });
      } else {
        fail("node_modules contains forbidden symlink or special file");
      }
    }
  };
  walk("");
  entries.sort((a, b) => (a.relPath < b.relPath ? -1 : a.relPath > b.relPath ? 1 : 0));
  return entries;
}

function writeGzipHeaderFixed(buffer) {
  if (buffer.length < 10 || buffer[0] !== 0x1f || buffer[1] !== 0x8b) {
    fail("Invalid gzip output header");
  }
  // Normalize mtime=0 and OS=unknown (0xff) for cross-platform determinism.
  buffer[4] = 0;
  buffer[5] = 0;
  buffer[6] = 0;
  buffer[7] = 0;
  buffer[9] = 0xff;
  return buffer;
}

function createTarBufferStream(entries) {
  let unpackedBytes = 0;
  const chunks = [];
  for (const entry of entries) {
    if (entry.kind === "dir") {
      chunks.push(buildUstarHeader(`${entry.relPath}/`, "5", 0, 0o755));
    } else {
      unpackedBytes += entry.size;
      if (unpackedBytes > MAX_ARCHIVE_UNPACKED_BYTES) {
        fail("node_modules archive exceeds unpacked size bound");
      }
      chunks.push(buildUstarHeader(entry.relPath, "0", entry.size, 0o644));
      assertNoFollowSupported();
      const fd = fs.openSync(entry.absPath, fsConstants.O_RDONLY | NOFOLLOW | NONBLOCK);
      try {
        const opened = fs.fstatSync(fd);
        if (
          !opened.isFile() ||
          opened.ino !== entry.ino ||
          opened.dev !== entry.dev ||
          opened.size !== entry.size ||
          opened.nlink > 1 ||
          (opened.mode & 0o7000) !== 0
        ) {
          fail("node_modules entry changed during packing");
        }
        if (entry.size > 0) {
          const buf = Buffer.allocUnsafe(entry.size);
          let off = 0;
          while (off < entry.size) {
            const n = fs.readSync(fd, buf, off, entry.size - off, null);
            if (n <= 0) fail("Unexpected EOF while packing node_modules");
            off += n;
          }
          chunks.push(buf);
          const rem = entry.size % TAR_BLOCK;
          if (rem !== 0) chunks.push(Buffer.alloc(TAR_BLOCK - rem));
        }
      } finally {
        fs.closeSync(fd);
      }
    }
  }
  chunks.push(ZERO_BLOCK, ZERO_BLOCK);
  return { tarBuffer: Buffer.concat(chunks), unpackedBytes };
}

export async function packNodeModulesTarGzToFile(dirPath, outPath) {
  assertNoFollowSupported();
  const entries = collectNodeModulesEntries(dirPath);
  const gzip = zlib.createGzip({ level: 6 });
  const tempPath = `${outPath}.${process.pid}.${randomBytes(8).toString("hex")}.tmp`;
  const outFd = fs.openSync(
    tempPath,
    fsConstants.O_WRONLY | fsConstants.O_CREAT | fsConstants.O_EXCL | NOFOLLOW,
    0o644,
  );
  let unpackedBytes = 0;
  let compressedBytes = 0;
  let headerNormalized = false;
  let writeError = null;
  let headerPrefix = Buffer.alloc(0);

  const flushChunk = (chunk) => {
    compressedBytes += chunk.length;
    if (compressedBytes > MAX_ARCHIVE_COMPRESSED_BYTES) {
      throw new Error("node_modules archive exceeds compressed size bound");
    }
    let off = 0;
    while (off < chunk.length) {
      const n = fs.writeSync(outFd, chunk, off, chunk.length - off);
      if (n <= 0) throw new Error("Short write while packing archive");
      off += n;
    }
  };

  try {
    const done = new Promise((resolve, reject) => {
      gzip.on("data", (chunk) => {
        if (writeError) return;
        try {
          if (!headerNormalized) {
            headerPrefix = Buffer.concat([headerPrefix, chunk]);
            if (headerPrefix.length < 10) return;
            writeGzipHeaderFixed(headerPrefix);
            headerNormalized = true;
            flushChunk(headerPrefix);
            headerPrefix = Buffer.alloc(0);
          } else {
            flushChunk(chunk);
          }
        } catch (err) {
          writeError = err;
          gzip.destroy(err);
        }
      });
      gzip.on("end", () => {
        if (writeError) reject(writeError);
        else if (!headerNormalized) reject(new Error("Truncated gzip output"));
        else resolve();
      });
      gzip.on("error", reject);
    });

    const writeTar = async (buf) => {
      if (writeError) throw writeError;
      if (!gzip.write(buf)) {
        await new Promise((resolve, reject) => {
          const onDrain = () => {
            cleanup();
            resolve();
          };
          const onErr = (err) => {
            cleanup();
            reject(err);
          };
          const cleanup = () => {
            gzip.off("drain", onDrain);
            gzip.off("error", onErr);
          };
          gzip.once("drain", onDrain);
          gzip.once("error", onErr);
        });
      }
    };

    const ioBuf = Buffer.allocUnsafe(64 * 1024);
    for (const entry of entries) {
      if (entry.kind === "dir") {
        await writeTar(buildUstarHeader(`${entry.relPath}/`, "5", 0, 0o755));
      } else {
        unpackedBytes += entry.size;
        if (unpackedBytes > MAX_ARCHIVE_UNPACKED_BYTES) {
          fail("node_modules archive exceeds unpacked size bound");
        }
        await writeTar(buildUstarHeader(entry.relPath, "0", entry.size, 0o644));
        const fd = fs.openSync(entry.absPath, fsConstants.O_RDONLY | NOFOLLOW | NONBLOCK);
        try {
          const opened = fs.fstatSync(fd);
          if (
            !opened.isFile() ||
            opened.ino !== entry.ino ||
            opened.dev !== entry.dev ||
            opened.size !== entry.size ||
            opened.nlink > 1 ||
            (opened.mode & 0o7000) !== 0
          ) {
            fail("node_modules entry changed during packing");
          }
          let left = entry.size;
          while (left > 0) {
            const want = Math.min(left, ioBuf.length);
            const n = fs.readSync(fd, ioBuf, 0, want, null);
            if (n <= 0) fail("Unexpected EOF while packing node_modules");
            await writeTar(Buffer.from(ioBuf.subarray(0, n)));
            left -= n;
          }
          const extra = Buffer.allocUnsafe(1);
          if (fs.readSync(fd, extra, 0, 1, null) !== 0) {
            fail("node_modules file grew during packing");
          }
        } finally {
          fs.closeSync(fd);
        }
        const rem = entry.size % TAR_BLOCK;
        if (rem !== 0) await writeTar(Buffer.alloc(TAR_BLOCK - rem));
      }
    }
    await writeTar(ZERO_BLOCK);
    await writeTar(ZERO_BLOCK);
    gzip.end();
    await done;
    fs.fsyncSync(outFd);
    fs.closeSync(outFd);
    fs.renameSync(tempPath, outPath);
    return { entries: entries.length, unpackedBytes, compressedBytes };
  } catch (error) {
    try {
      fs.closeSync(outFd);
    } catch {
      // Already closed.
    }
    try {
      fs.unlinkSync(tempPath);
    } catch {
      // Ignore cleanup errors.
    }
    throw error;
  }
}

export function packNodeModulesTarGz(dirPath) {
  const entries = collectNodeModulesEntries(dirPath);
  const { tarBuffer, unpackedBytes } = createTarBufferStream(entries);
  const gz = writeGzipHeaderFixed(Buffer.from(zlib.gzipSync(tarBuffer, { level: 6 })));
  if (gz.length > MAX_ARCHIVE_COMPRESSED_BYTES) {
    fail("node_modules archive exceeds compressed size bound");
  }
  return {
    archiveBytes: new Uint8Array(gz.buffer, gz.byteOffset, gz.byteLength),
    entries: entries.length,
    unpackedBytes,
  };
}

function readCString(buf, start, end) {
  const slice = buf.subarray(start, end);
  const nul = slice.indexOf(0);
  const content = nul < 0 ? slice : slice.subarray(0, nul);
  try {
    return decoder.decode(content);
  } catch {
    fail("Archive header contains invalid UTF-8");
  }
}

function parseOctalField(buf, start, end) {
  const raw = readCString(buf, start, end).trim();
  if (!/^[0-7]+$/.test(raw)) fail("Archive header contains invalid octal field");
  const value = Number.parseInt(raw, 8);
  if (!Number.isSafeInteger(value) || value < 0) fail("Archive header numeric field invalid");
  return value;
}

function isAllZero(buf) {
  for (let i = 0; i < buf.length; i++) {
    if (buf[i] !== 0) return false;
  }
  return true;
}

function ensureRealDirChain(destDir, relDir) {
  const parts = relDir.split("/");
  let current = destDir;
  for (const part of parts) {
    current = path.join(current, part);
    try {
      const stat = fs.lstatSync(current);
      if (!stat.isDirectory()) fail("Archive directory collides with non-directory");
    } catch (error) {
      if (error?.code !== "ENOENT") throw error;
      fs.mkdirSync(current, { mode: 0o755 });
    }
  }
}

export async function extractNodeModulesTarGz(archivePath, destDir, checkDeadline = () => {}) {
  assertNoFollowSupported();
  const before = fs.lstatSync(archivePath);
  if (!before.isFile() || before.size < 10 || before.size > MAX_ARCHIVE_COMPRESSED_BYTES) {
    fail("Archive file size is invalid");
  }
  const archiveFd = fs.openSync(archivePath, fsConstants.O_RDONLY | NOFOLLOW | NONBLOCK);
  let fdOwnedByStream = false;
  let stat;
  let input;
  try {
    stat = fs.fstatSync(archiveFd);
    if (
      !stat.isFile() ||
      stat.ino !== before.ino ||
      stat.dev !== before.dev ||
      stat.size !== before.size ||
      stat.size < 10 ||
      stat.size > MAX_ARCHIVE_COMPRESSED_BYTES
    ) {
      fail("Archive file changed before extraction");
    }
    fs.mkdirSync(destDir, { recursive: true, mode: 0o755 });
    const destStat = fs.lstatSync(destDir);
    if (!destStat.isDirectory()) fail("Extraction destination must be a real directory");
    input = fs.createReadStream("", {
      fd: archiveFd,
      autoClose: true,
      highWaterMark: 64 * 1024,
    });
    fdOwnedByStream = true;
  } finally {
    if (!fdOwnedByStream) {
      try {
        fs.closeSync(archiveFd);
      } catch {
        // Ignore close error on failure path.
      }
    }
  }
  const gunzip = zlib.createGunzip();

  let rawTarBytes = 0;
  let unpackedBytes = 0;
  let entryCount = 0;
  let compressedRead = 0;
  let zeroBlocks = 0;
  let pending = Buffer.alloc(0);
  let state = "header"; // "header" | "data" | "pad"
  let currentFd = undefined;
  let currentRemaining = 0;
  let currentPad = 0;
  const seenEntries = new Set();
  const seenFiles = new Set();
  const seenDirs = new Set();
  const seenLower = new Set();

  const handleHeader = (header) => {
    checkDeadline();
    if (isAllZero(header)) {
      zeroBlocks++;
      return;
    }
    if (zeroBlocks > 0) fail("Archive contains data after EOF blocks");
    if (header.subarray(257, 263).toString("ascii") !== "ustar\0") {
      fail("Archive header is not POSIX ustar");
    }
    if (header.subarray(263, 265).toString("ascii") !== "00") {
      fail("Archive header version is not 00");
    }
    const expectedChecksum = parseOctalField(header, 148, 156);
    let actualChecksum = 0;
    for (let i = 0; i < TAR_BLOCK; i++) {
      actualChecksum += i >= 148 && i < 156 ? 0x20 : header[i];
    }
    if (actualChecksum !== expectedChecksum) fail("Archive header checksum mismatch");
    const typeflag = String.fromCharCode(header[156]);
    if (typeflag !== "0" && typeflag !== "5") {
      fail("Archive contains forbidden entry type");
    }
    if (!isAllZero(header.subarray(157, 257))) {
      fail("Archive entry contains forbidden linkname");
    }
    const mode = parseOctalField(header, 100, 108);
    if ((mode & 0o7000) !== 0) {
      fail("Archive entry contains forbidden setuid/setgid/sticky bits");
    }
    const size = parseOctalField(header, 124, 136);
    const name = readCString(header, 0, 100);
    const prefix = readCString(header, 345, 500);
    let full = prefix ? `${prefix}/${name}` : name;
    if (typeflag === "5") {
      if (size !== 0) fail("Archive directory entry has non-zero size");
      if (full.endsWith("/")) full = full.slice(0, -1);
    }
    const relPath = validateArchivePath(full);
    if (++entryCount > MAX_ARCHIVE_ENTRIES) {
      fail("Archive exceeds maximum entry count");
    }
    const lower = relPath.toLowerCase();
    if (seenEntries.has(relPath) || seenLower.has(lower)) {
      fail(
        seenEntries.has(relPath)
          ? `Package files contain the path ${relPath} twice`
          : `Package files contain two paths that differ only in letter case (${relPath})`,
      );
    }
    seenEntries.add(relPath);
    seenLower.add(lower);

    // Ensure no ancestor was previously created as a regular file.
    const parts = relPath.split("/");
    if (parts.length > 1) {
      let ancestor = "";
      for (let i = 0; i < parts.length - 1; i++) {
        ancestor = ancestor ? `${ancestor}/${parts[i]}` : parts[i];
        if (seenFiles.has(ancestor)) fail("Archive file collides with parent directory");
      }
      ensureRealDirChain(destDir, parts.slice(0, -1).join("/"));
    }

    const absTarget = path.join(destDir, relPath);
    if (typeflag === "5") {
      if (seenFiles.has(relPath)) fail("Archive directory collides with file");
      seenDirs.add(relPath);
      try {
        const existing = fs.lstatSync(absTarget);
        if (!existing.isDirectory()) fail("Archive directory target is not a directory");
      } catch (error) {
        if (error?.code !== "ENOENT") throw error;
        fs.mkdirSync(absTarget, { mode: 0o755 });
      }
      state = "header";
      return;
    }

    if (seenDirs.has(relPath)) fail("Archive file collides with directory");
    unpackedBytes += size;
    if (unpackedBytes > MAX_ARCHIVE_UNPACKED_BYTES) {
      fail("Archive exceeds unpacked size bound");
    }
    seenFiles.add(relPath);
    currentFd = fs.openSync(
      absTarget,
      fsConstants.O_WRONLY | fsConstants.O_CREAT | fsConstants.O_EXCL | NOFOLLOW,
      0o644,
    );
    if (size === 0) {
      fs.closeSync(currentFd);
      currentFd = undefined;
      state = "header";
    } else {
      currentRemaining = size;
      currentPad = (TAR_BLOCK - (size % TAR_BLOCK)) % TAR_BLOCK;
      state = "data";
    }
  };

  const processChunk = (chunk) => {
    checkDeadline();
    rawTarBytes += chunk.length;
    if (rawTarBytes > MAX_TAR_HEADER_BYTES) {
      fail("Archive exceeds decompressed size bound");
    }
    pending = pending.length === 0 ? chunk : Buffer.concat([pending, chunk]);
    while (pending.length > 0) {
      if (state === "header") {
        if (pending.length < TAR_BLOCK) break;
        const header = pending.subarray(0, TAR_BLOCK);
        pending = pending.subarray(TAR_BLOCK);
        handleHeader(header);
      } else if (state === "data") {
        const take = Math.min(currentRemaining, pending.length);
        let off = 0;
        while (off < take) {
          const n = fs.writeSync(currentFd, pending, off, take - off);
          if (n <= 0) fail("Short write during archive extraction");
          off += n;
        }
        pending = pending.subarray(take);
        currentRemaining -= take;
        if (currentRemaining === 0) {
          fs.closeSync(currentFd);
          currentFd = undefined;
          state = currentPad > 0 ? "pad" : "header";
        }
      } else {
        const take = Math.min(currentPad, pending.length);
        for (let i = 0; i < take; i++) {
          if (pending[i] !== 0) fail("Archive data padding contains non-zero byte");
        }
        pending = pending.subarray(take);
        currentPad -= take;
        if (currentPad === 0) state = "header";
      }
    }
  };

  try {
    input.on("data", (chunk) => {
      compressedRead += chunk.length;
      if (compressedRead > stat.size) {
        input.destroy(new Error("Archive file grew during extraction"));
      }
    });
    await new Promise((resolve, reject) => {
      let failed = false;
      const onError = (err) => {
        if (failed) return;
        failed = true;
        input.destroy();
        gunzip.destroy();
        reject(err);
      };
      input.on("error", onError);
      gunzip.on("error", onError);
      gunzip.on("data", (chunk) => {
        if (failed) return;
        try {
          processChunk(chunk);
        } catch (err) {
          onError(err);
        }
      });
      gunzip.on("end", () => {
        if (failed) return;
        if (compressedRead !== stat.size) {
          onError(new Error("Archive file changed during extraction"));
          return;
        }
        if (state !== "header" || pending.length !== 0 || zeroBlocks < 2) {
          onError(new Error("Archive is truncated or missing EOF blocks"));
          return;
        }
        resolve();
      });
      input.pipe(gunzip);
    });
    return { entries: entryCount, unpackedBytes };
  } finally {
    if (currentFd !== undefined) {
      try {
        fs.closeSync(currentFd);
      } catch {
        // Ignore cleanup error.
      }
    }
  }
}
