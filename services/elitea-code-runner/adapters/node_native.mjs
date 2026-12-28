// Image-owned Node.js 26 native JS/TS Code adapter (Wave 7D).
// Pure Node built-ins only; zero Deno globals.
import fs, { constants as fsConstants } from "node:fs";
import moduleApi from "node:module";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { verifyNodeExecution } from "./hydrate_node_job.mjs";
import {
  MAX_REQUEST_BYTES,
  MAX_SOURCE_BYTES,
  NODE_EXECUTION_POLICY,
  parsePackageSpec,
  readRegularBounded,
} from "./node_bundle.mjs";
import { boundedJSON, decodeFrame, LIMITS, PlatformError, SandboxClient } from "./platform_client.mjs";
import { preparedCapabilities } from "./platform_prepared.mjs";

const encoder = new TextEncoder();
const decoder = new TextDecoder("utf-8", { fatal: true });
const RESULT_LIMIT = 256 * 1024;
const RESULT_PATH = "/workspace/.elitea-code-result";
const STDOUT_CONSOLE_METHODS = [
  "log",
  "info",
  "debug",
  "dir",
  "dirxml",
  "table",
  "count",
  "countReset",
  "time",
  "timeLog",
  "timeEnd",
  "group",
  "groupCollapsed",
  "groupEnd",
];
// The launcher (elitea-code-execute --node-launch) keeps the platform frames and
// the direct result on these descriptors; descriptor 0 is /dev/null and
// descriptor 1 is the log stream for everything the code itself prints.
export const PROTOCOL_IN_FD = 3;
export const PROTOCOL_OUT_FD = 4;
const MAX_PIPE_BUFFER_BYTES = 8 + LIMITS.reply + LIMITS.chunk;

const FORBIDDEN_SCHEME_RE = /^(?:http|https|data|blob|ftp|javascript|ws|wss|file):/i;

function isInsideDir(candidate, dirReal) {
  return candidate === dirReal || candidate.startsWith(dirReal + path.sep);
}

function realpathWithin(fileUrl, rootReal) {
  let filePath;
  try {
    filePath = fileURLToPath(fileUrl);
  } catch {
    throw new Error("Module URL is invalid");
  }
  const resolved = fs.realpathSync(filePath);
  if (!isInsideDir(resolved, rootReal)) {
    throw new Error("Module resolution escaped its allowed directory");
  }
  return resolved;
}

export function createResolveHook({
  allowedSpecs = new Set(),
  nodeModulesRoot = null,
  codeDir = null,
  userEntryUrl = null,
} = {}) {
  const nodeModulesReal = nodeModulesRoot ? fs.realpathSync(nodeModulesRoot) : null;
  if (nodeModulesReal !== null && path.basename(nodeModulesReal) !== "node_modules") {
    throw new Error("Node modules root directory must be named node_modules");
  }
  const codeDirReal = codeDir ? fs.realpathSync(codeDir) : null;
  const anchorUrl = nodeModulesReal
    ? pathToFileURL(path.join(path.dirname(nodeModulesReal), "__elitea_resolve_anchor__.mjs")).href
    : null;

  return function resolve(specifier, context, nextResolve) {
    if (typeof specifier !== "string" || specifier.length === 0 || specifier.includes("\0")) {
      throw new Error("Invalid module specifier");
    }
    const parentURL = context?.parentURL ?? "";

    // Always allow Node built-ins prefixed with node:.
    if (specifier.startsWith("node:")) {
      return nextResolve(specifier, context);
    }

    // Allow the runner to load the single generated user entry file.
    if (userEntryUrl && specifier === userEntryUrl) {
      return nextResolve(specifier, context);
    }

    let parentReal = null;
    if (parentURL.startsWith("file:")) {
      try {
        parentReal = fs.realpathSync(fileURLToPath(parentURL));
      } catch {
        parentReal = null;
      }
    }
    const parentInNodeModules =
      nodeModulesReal !== null && parentReal !== null && isInsideDir(parentReal, nodeModulesReal);
    const parentInCodeDir =
      codeDirReal !== null && parentReal !== null && isInsideDir(parentReal, codeDirReal);

    // Transitive imports from inside node_modules.
    if (parentInNodeModules) {
      if (moduleApi.isBuiltin(specifier)) {
        return nextResolve(specifier, context);
      }
      if (specifier.startsWith("npm:") || specifier.startsWith("jsr:")) {
        throw new Error("Transitive package scheme imports are forbidden");
      }
      if (specifier.startsWith("file:")) {
        realpathWithin(specifier, nodeModulesReal);
        return nextResolve(specifier, context);
      }
      if (FORBIDDEN_SCHEME_RE.test(specifier) || /^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(specifier)) {
        throw new Error("Remote or unsupported module scheme is forbidden");
      }
      const resolved = nextResolve(specifier, context);
      if (resolved.url.startsWith("node:") || moduleApi.isBuiltin(resolved.url)) {
        return resolved;
      }
      if (!resolved.url.startsWith("file:")) {
        throw new Error("Transitive module resolved outside filesystem");
      }
      realpathWithin(resolved.url, nodeModulesReal);
      return resolved;
    }

    // Explicit npm: / jsr: declarations from user code.
    if (specifier.startsWith("npm:") || specifier.startsWith("jsr:")) {
      if (!allowedSpecs.has(specifier) || !nodeModulesReal || !anchorUrl) {
        throw new Error("Package import is not in the admitted dependencies manifest");
      }
      const parsed = parsePackageSpec(specifier);
      const bareSpec = parsed.subpath ? `${parsed.npmName}/${parsed.subpath}` : parsed.npmName;
      const resolved = nextResolve(bareSpec, { ...context, parentURL: anchorUrl });
      if (!resolved.url.startsWith("file:")) {
        throw new Error("Declared package resolved to a non-file target");
      }
      realpathWithin(resolved.url, nodeModulesReal);
      return resolved;
    }

    // Block all remote/exotic schemes unconditionally.
    if (FORBIDDEN_SCHEME_RE.test(specifier)) {
      if (specifier.startsWith("file:") && parentInCodeDir && codeDirReal) {
        realpathWithin(specifier, codeDirReal);
        return nextResolve(specifier, context);
      }
      throw new Error("Remote or file module scheme is forbidden");
    }
    if (/^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(specifier)) {
      throw new Error("Unsupported module scheme is forbidden");
    }

    // Relative imports allowed only within the ephemeral code directory.
    if (specifier.startsWith("./") || specifier.startsWith("../")) {
      if (!parentInCodeDir || !codeDirReal) {
        throw new Error("Relative import outside user code directory is forbidden");
      }
      const resolved = nextResolve(specifier, context);
      if (!resolved.url.startsWith("file:")) {
        throw new Error("Relative import resolved to a non-file target");
      }
      realpathWithin(resolved.url, codeDirReal);
      return resolved;
    }

    // Absolute filesystem paths are forbidden from user code.
    if (path.isAbsolute(specifier)) {
      throw new Error("Absolute module paths are forbidden");
    }

    // Bare specifiers must match an admitted package name in node_modules.
    throw new Error("Undeclared bare module specifier is forbidden");
  };
}

export function retainedNodePipeExchange(readable, writable) {
  let busy = false;
  let unknown = false;
  let ended = false;
  let streamError = null;
  let buffered = [];
  let bufferedBytes = 0;
  let waiter = null;

  const invalid = () => {
    throw new PlatformError("observation_unknown");
  };

  const failWaiter = () => {
    if (waiter) {
      const w = waiter;
      waiter = null;
      w.reject(new PlatformError("observation_unknown"));
    }
  };

  const tryFulfill = () => {
    if (!waiter || bufferedBytes < waiter.length) return;
    const out = new Uint8Array(waiter.length);
    let offset = 0;
    while (offset < out.length) {
      const head = buffered[0];
      const take = Math.min(head.length, out.length - offset);
      out.set(head.subarray(0, take), offset);
      offset += take;
      bufferedBytes -= take;
      if (take === head.length) buffered.shift();
      else buffered[0] = head.subarray(take);
    }
    const w = waiter;
    waiter = null;
    w.resolve(out);
  };

  readable.on("data", (chunk) => {
    const buf = chunk instanceof Uint8Array ? chunk : Buffer.from(chunk);
    if (buf.length === 0) return;
    if (unknown || !busy || buf.length > MAX_PIPE_BUFFER_BYTES - bufferedBytes) {
      unknown = true;
      buffered = [];
      bufferedBytes = 0;
      failWaiter();
      if (typeof readable.destroy === "function") readable.destroy();
      return;
    }
    buffered.push(buf);
    bufferedBytes += buf.length;
    tryFulfill();
  });
  readable.on("end", () => {
    ended = true;
    if (waiter && bufferedBytes < waiter.length) failWaiter();
  });
  readable.on("error", (err) => {
    streamError = err;
    failWaiter();
  });
  readable.on("close", () => {
    ended = true;
    if (waiter && bufferedBytes < waiter.length) failWaiter();
  });

  const readExact = (length) => {
    if (unknown || streamError) return Promise.reject(new PlatformError("observation_unknown"));
    if (bufferedBytes >= length) {
      return new Promise((resolve, reject) => {
        waiter = { length, resolve, reject };
        tryFulfill();
      });
    }
    if (ended) return Promise.reject(new PlatformError("observation_unknown"));
    return new Promise((resolve, reject) => {
      waiter = { length, resolve, reject };
    });
  };

  const writeExact = (bytes) =>
    new Promise((resolve, reject) => {
      writable.write(Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength), (err) => {
        if (err) reject(new PlatformError("observation_unknown"));
        else resolve();
      });
    });

  return async (request) => {
    if (busy || unknown) invalid();
    const [header] = decodeFrame(request);
    busy = true;
    try {
      await writeExact(request);
      if (unknown) invalid();
      const prefix = await readExact(8);
      const lengths = new DataView(prefix.buffer, prefix.byteOffset, prefix.byteLength);
      const head = lengths.getUint32(0, false);
      const body = lengths.getUint32(4, false);
      if (head > LIMITS.reply || body > LIMITS.chunk) invalid();
      const reply = new Uint8Array(8 + head + body);
      reply.set(prefix);
      reply.set(await readExact(head + body), 8);
      if (bufferedBytes !== 0) invalid();
      const [response] = decodeFrame(reply, true);
      if (response.sequence !== header.sequence) invalid();
      return reply;
    } catch (error) {
      unknown = true;
      buffered = [];
      bufferedBytes = 0;
      throw error;
    } finally {
      busy = false;
    }
  };
}

function writeNodePlatformResult(result, targetPath = RESULT_PATH) {
  const bytes = boundedJSON({ revision: 1, result }, RESULT_LIMIT);
  const fd = fs.openSync(
    targetPath,
    fsConstants.O_WRONLY | fsConstants.O_CREAT | fsConstants.O_EXCL | fsConstants.O_NOFOLLOW,
    0o600,
  );
  try {
    let offset = 0;
    while (offset < bytes.length) {
      const n = fs.writeSync(fd, bytes, offset, bytes.length - offset);
      if (n <= 0) throw new Error("Short write publishing platform result");
      offset += n;
    }
    fs.fsyncSync(fd);
  } finally {
    fs.closeSync(fd);
  }
}

export function writeAll(fd, bytes) {
  let offset = 0;
  while (offset < bytes.length) {
    const n = fs.writeSync(fd, bytes, offset, bytes.length - offset);
    if (n <= 0) throw new Error("Short write on the result channel");
    offset += n;
  }
}

export async function executeNode(
  source,
  input,
  language,
  scratch,
  { platform = null, allowedSpecs = new Set(), nodeModulesRoot = null } = {},
) {
  if (!["javascript", "typescript"].includes(language)) {
    throw new Error("Unsupported Node.js runtime language");
  }
  if (typeof moduleApi.registerHooks !== "function") {
    throw new Error("Node.js runtime lacks module.registerHooks support");
  }
  const directory = fs.mkdtempSync(path.join(scratch, "code-"));
  const savedConsole = STDOUT_CONSOLE_METHODS.map((name) => ({
    name,
    hadOwn: Object.hasOwn(console, name),
    value: console[name],
  }));
  const previousState = globalThis.elitea_state;
  const previousLegacy = globalThis.alita_state;
  const hadClient = Object.hasOwn(globalThis, "elitea_client");
  const hadLegacyClient = Object.hasOwn(globalThis, "alita_client");
  const previousClient = globalThis.elitea_client;
  const previousLegacyClient = globalThis.alita_client;
  let hooks = null;
  try {
    globalThis.elitea_state = structuredClone(input);
    globalThis.alita_state = { ...globalThis.elitea_state };
    if (platform) {
      globalThis.elitea_client = platform;
      globalThis.alita_client = platform;
    }
    for (const name of STDOUT_CONSOLE_METHODS) {
      console[name] = (...args) => console.error(...args);
    }

    const entryPath = path.join(
      directory,
      language === "typescript" ? "user-code.ts" : "user-code.mjs",
    );
    fs.writeFileSync(entryPath, source, { mode: 0o600, flag: "wx" });
    const entryUrl = pathToFileURL(entryPath).href;

    const resolve = createResolveHook({
      allowedSpecs,
      nodeModulesRoot,
      codeDir: directory,
      userEntryUrl: entryUrl,
    });
    hooks = moduleApi.registerHooks({ resolve });

    const mod = await import(entryUrl);
    if (!Object.hasOwn(mod, "default")) {
      throw new Error("Code must export a default result or an async function returning a result");
    }
    const result = await (typeof mod.default === "function"
      ? mod.default(globalThis.elitea_state)
      : mod.default);
    const serialized = JSON.stringify(result, (_key, value) => {
      if (
        ["undefined", "function", "symbol", "bigint"].includes(typeof value) ||
        (typeof value === "number" && !Number.isFinite(value))
      ) {
        throw new Error("Code result must contain only finite JSON values");
      }
      return value;
    });
    if (typeof serialized !== "string" || encoder.encode(serialized).length > RESULT_LIMIT) {
      throw new Error("Code result exceeds the 256 KiB structured result limit");
    }
    return JSON.parse(serialized);
  } finally {
    if (hooks && typeof hooks.deregister === "function") {
      hooks.deregister();
    }
    for (const { name, hadOwn, value } of savedConsole) {
      if (hadOwn) console[name] = value;
      else delete console[name];
    }
    globalThis.elitea_state = previousState;
    globalThis.alita_state = previousLegacy;
    if (hadClient) globalThis.elitea_client = previousClient;
    else delete globalThis.elitea_client;
    if (hadLegacyClient) globalThis.alita_client = previousLegacyClient;
    else delete globalThis.alita_client;
    fs.rmSync(directory, { recursive: true, force: true });
  }
}

const isEntrypoint =
  process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);

if (isEntrypoint) {
  const [requestPath, scratch] = process.argv.slice(2);
  if (!requestPath || !scratch || process.argv.length !== 4) {
    throw new Error("Code request or scratch configuration is invalid");
  }
  const request = JSON.parse(decoder.decode(readRegularBounded(requestPath, MAX_REQUEST_BYTES)));
  const capability = preparedCapabilities(request);
  if (
    request.policy_revision !== NODE_EXECUTION_POLICY ||
    ![1, 3].includes(capability.baseRevision) ||
    typeof request.source !== "string" ||
    encoder.encode(request.source).length > MAX_SOURCE_BYTES ||
    !request.input ||
    Array.isArray(request.input) ||
    typeof request.input !== "object"
  ) {
    throw new Error("Code request is invalid for the Node.js native runtime");
  }

  let allowedSpecs = new Set();
  let nodeModulesRoot = null;
  if (capability.baseRevision === 3) {
    const verified = verifyNodeExecution(path.dirname(requestPath));
    allowedSpecs = verified.allowedSpecs;
    nodeModulesRoot = verified.nodeModulesRoot;
  } else if (
    Object.hasOwn(request, "native_dependencies") ||
    Object.hasOwn(request, "dependency_bundle_sha256")
  ) {
    throw new Error("Invalid legacy dependency request");
  }

  const platform = capability.broker
    ? new SandboxClient(
        retainedNodePipeExchange(
          fs.createReadStream(null, { fd: PROTOCOL_IN_FD, autoClose: false }),
          fs.createWriteStream(null, { fd: PROTOCOL_OUT_FD, autoClose: false }),
        ),
        capability.broker.max_calls,
      )
    : null;

  const result = await executeNode(request.source, request.input, request.language, scratch, {
    platform,
    allowedSpecs,
    nodeModulesRoot,
  });

  if (capability.broker) {
    writeNodePlatformResult(result);
  } else {
    writeAll(PROTOCOL_OUT_FD, encoder.encode(JSON.stringify({ revision: 1, result }) + "\n"));
  }
  // The frame reader keeps the event loop alive; the result is already written.
  process.exit(0);
}
