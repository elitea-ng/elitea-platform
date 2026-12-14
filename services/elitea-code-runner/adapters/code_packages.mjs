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
