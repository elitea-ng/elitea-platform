// The Code-node package allowlist (#2969), the preparer's side. The worker
// copies the run's list, canonical and sorted, into the preparation request
// (`packages`); Main's grant binds the request by digest. A preparer applies
// it to the packages it discovers BEFORE it resolves any of them.
//
// Entry: `<ecosystem>:<name>` or `<ecosystem>:<name>@<spec>`. No spec admits
// any declared version; a spec admits only that exact declared text. No range
// is evaluated. The worker's parser (code_packages.rs) has the same rules.
// After resolution every package of the lock, transitive ones too, must be
// named by the list; a resolved package is compared by name only.

export class PackageNotAllowed extends Error {
  constructor(packageName) {
    super("A declared package is outside the Code package allowlist");
    this.code = "package_not_allowed";
    this.package = packageName;
  }
}

/** A resolved package differs from the node author's lock (#3493). */
export class AuthorLockMismatch extends Error {
  constructor() {
    super("Resolved package content differs from the author lock");
    this.code = "author_lock_mismatch";
  }
}

/**
 * The typed refusal code a preparation job reports in its failure marker
 * (#3667), or null for any other failure. The supervisor passes only these
 * two codes through; every other failure stays generic.
 */
export function preparerFailureCode(error) {
  if (error instanceof PackageNotAllowed) return "package_not_allowed";
  if (error instanceof AuthorLockMismatch) return "author_lock_mismatch";
  return null;
}

function normalize(ecosystem, name) {
  if (ecosystem === "pypi") {
    return name.toLowerCase().replace(/[-_.]+/g, "-").replace(/^-|-$/g, "");
  }
  if (ecosystem === "crates") return name.toLowerCase().replaceAll("-", "_");
  return name;
}

function splitSpec(rest) {
  const at = rest.startsWith("@") ? rest.indexOf("@", 1) : rest.indexOf("@");
  return at < 0 ? [rest, null] : [rest.slice(0, at), rest.slice(at + 1)];
}

/** The decoded allowlist, or null when the request carries none (open). */
export function parsePackages(packages) {
  if (packages === undefined) return null;
  if (!Array.isArray(packages) || packages.length > 256) {
    throw new Error("Code package allowlist is invalid");
  }
  return packages.map((entry) => {
    if (typeof entry !== "string" || !entry || entry.length > 256) {
      throw new Error("Code package allowlist is invalid");
    }
    const colon = entry.indexOf(":");
    const ecosystem = entry.slice(0, colon);
    if (!["npm", "jsr", "pypi", "crates"].includes(ecosystem)) {
      throw new Error("Code package allowlist is invalid");
    }
    const [name, spec] = splitSpec(entry.slice(colon + 1));
    if (!name || spec === "") {
      throw new Error("Code package allowlist is invalid");
    }
    return { ecosystem, name: normalize(ecosystem, name), spec };
  });
}

/** Refuse the first declared package the list does not admit. */
export function admitPackages(allowlist, declared) {
  if (allowlist === null) return;
  for (const { ecosystem, name, spec } of declared) {
    const normalized = normalize(ecosystem, name);
    const admitted = allowlist.some((entry) =>
      entry.ecosystem === ecosystem && entry.name === normalized &&
      (entry.spec === null || entry.spec === spec)
    );
    if (!admitted) {
      throw new PackageNotAllowed(
        `${ecosystem}:${name}${spec === null ? "" : "@" + spec}`,
      );
    }
  }
}

/**
 * The packages of a resolved Deno lock (version 5): every `npm` key
 * (`name@version`, a transitive dependency too) and every `jsr` key. A
 * resolved package is admitted by its name: the lock holds the resolved
 * version, not the declared text a spec is compared with.
 */
export function resolvedJavaScript(lock) {
  const packages = [];
  for (const [ecosystem, table] of [["npm", lock?.npm], ["jsr", lock?.jsr]]) {
    for (const key of Object.keys(table ?? {})) {
      const [name] = splitSpec(key);
      packages.push({ ecosystem, name, spec: null });
    }
  }
  return packages;
}

/** Refuse the first resolved package whose name the list does not admit. */
export function admitResolved(allowlist, resolved) {
  if (allowlist === null) return;
  admitPackages(
    allowlist.map((entry) => ({ ...entry, spec: null })),
    resolved,
  );
}

/** An `npm:` or `jsr:` import specifier as a declared package. */
export function declaredJavaScript(specifier) {
  const colon = specifier.indexOf(":");
  const ecosystem = specifier.slice(0, colon);
  const rest = specifier.slice(colon + 1);
  const segments = rest.startsWith("@") ? 2 : 1;
  const head = rest.split("/").slice(0, segments).join("/");
  const [name, spec] = splitSpec(head);
  return { ecosystem, name, spec };
}

/** A Python requirement (`numpy`, `numpy==2.1.0`) as a declared package. */
export function declaredPython(requirement) {
  const match = /^([A-Za-z0-9._-]+)\s*(.*)$/.exec(requirement);
  if (!match) return { ecosystem: "pypi", name: requirement, spec: null };
  return { ecosystem: "pypi", name: match[1], spec: match[2] || null };
}

// Mirror mode (#3490): the operator's npm and JSR mirrors replace the public
// registries. The worker binds them into the preparation request
// (`registries`, present only in that mode); its parser (code_packages.rs
// registry_host) has the same grammar.
export const PUBLIC_REGISTRIES = Object.freeze({
  npm: "https://registry.npmjs.org/",
  jsr: "https://jsr.io/",
});

/** A registry host: a lower-case DNS name, not an IP literal, no port. */
export function registryDnsHost(host) {
  if (typeof host !== "string" || !host || host.length > 253) return false;
  const labels = host.split(".");
  return labels.every((label) =>
    /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label)
  ) && !/^[0-9]+$/.test(labels[labels.length - 1]);
}

/** The host of `https://<host>/<path>/`, or null. */
export function registryHost(url) {
  if (typeof url !== "string" || url.length > 256 || !url.endsWith("/")) {
    return null;
  }
  if (!url.startsWith("https://")) return null;
  const rest = url.slice("https://".length);
  const slash = rest.indexOf("/");
  const host = rest.slice(0, slash);
  const path = rest.slice(slash + 1);
  if (!registryDnsHost(host)) return null;
  if (
    path && !path.slice(0, -1).split("/").every((segment) =>
      segment && segment !== "." && segment !== ".." &&
      /^[A-Za-z0-9._~-]+$/.test(segment)
    )
  ) return null;
  return host;
}

/**
 * The registries one preparation uses: the public ones when the request
 * carries none, else the mirrors it names. `npm`/`jsr` are the URLs (null
 * when mirror mode names none for that registry); `hosts` the host of each.
 */
export function parseRegistries(registries) {
  if (registries === undefined) {
    return {
      npm: PUBLIC_REGISTRIES.npm,
      jsr: PUBLIC_REGISTRIES.jsr,
      hosts: { npm: ["registry.npmjs.org"], jsr: ["jsr.io"] },
    };
  }
  if (
    !registries || typeof registries !== "object" ||
    Array.isArray(registries) ||
    Object.keys(registries).some((key) => !["npm", "jsr"].includes(key))
  ) throw new Error("Code package mirror registries are invalid");
  const hosts = { npm: [], jsr: [] };
  for (const key of ["npm", "jsr"]) {
    if (!Object.hasOwn(registries, key)) continue;
    const host = registryHost(registries[key]);
    if (!host) throw new Error("Code package mirror registries are invalid");
    hosts[key].push(host);
  }
  return {
    npm: registries.npm ?? null,
    jsr: registries.jsr ?? null,
    hosts,
  };
}

// Python mirror mode (#3666): the Pyodide package distribution and the PyPI
// simple index the worker binds into a Python preparation request
// (`registries`, both keys or none). The public ones otherwise.
export const PUBLIC_PYTHON_REGISTRIES = Object.freeze({
  pyodide: null,
  pypi: null,
  hosts: Object.freeze(["cdn.jsdelivr.net", "pypi.org", "files.pythonhosted.org"]),
  wheelHosts: Object.freeze(["files.pythonhosted.org"]),
});

/**
 * The registries one Python preparation uses: the public ones when the
 * request carries none, else the Pyodide and PyPI mirrors. `pyodide` is
 * Pyodide's `packageBaseUrl`, `pypi` micropip's index URL, `hosts` every
 * host the preparation may reach and `wheelHosts` the hosts a frozen wheel
 * may come from: the PyPI mirror host only, never files.pythonhosted.org.
 */
export function parsePythonRegistries(registries) {
  if (registries === undefined) return PUBLIC_PYTHON_REGISTRIES;
  if (
    !registries || typeof registries !== "object" ||
    Array.isArray(registries) ||
    Object.keys(registries).join(",") !== "pyodide,pypi"
  ) throw new Error("Python package mirror registries are invalid");
  const pyodide = registryHost(registries.pyodide);
  const pypi = registryHost(registries.pypi);
  if (!pyodide || !pypi) {
    throw new Error("Python package mirror registries are invalid");
  }
  return {
    pyodide: registries.pyodide,
    pypi: registries.pypi,
    hosts: [...new Set([pyodide, pypi])].sort(),
    wheelHosts: [pypi],
  };
}

// The author lock bound (#3493), the worker's author_lock_shape: 1 to 2048
// entries; a key is `<name>@<version>` or an https module URL of at most 512
// printable bytes, a value 1 to 256 printable bytes.
export function authorLockShape(lock) {
  if (!lock || typeof lock !== "object" || Array.isArray(lock)) return false;
  const entries = Object.entries(lock);
  const printable = (v, n) =>
    typeof v === "string" && v.length >= 1 && v.length <= n &&
    /^[\x21-\x7e]+$/.test(v);
  return entries.length >= 1 && entries.length <= 2048 &&
    entries.every(([key, value]) =>
      printable(key, 512) && printable(value, 256) &&
      (key.startsWith("https://") || key.slice(1).includes("@"))
    );
}
