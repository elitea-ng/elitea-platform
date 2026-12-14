// #3492 and #3493: the Python preparer's allowlist and author-lock checks,
// without Pyodide resolution.
import {
  admitPackages,
  admitResolved,
  declaredPython,
  parsePackages,
} from "./code_packages.mjs";
import {
  checkPythonAuthorLock,
  resolvedPython,
} from "./prepare_python_code.mjs";

function assert(value, message = "Assertion failed") {
  if (!value) throw new Error(message);
}
function refused(operation) {
  try {
    operation();
  } catch (error) {
    return error;
  }
  return null;
}

const LOCK = {
  packages: {
    micropip: { name: "micropip", version: "0.10.1", sha256: "a".repeat(64) },
    packaging: { name: "packaging", version: "24.2", sha256: "b".repeat(64) },
    humanize: { name: "humanize", version: "4.13.0", sha256: "c".repeat(64) },
    "python-dateutil": {
      name: "python-dateutil",
      version: "2.9.0",
      sha256: "d".repeat(64),
    },
  },
};

Deno.test("an unlisted Python requirement is refused before resolution; a listed one is admitted", () => {
  const allowlist = parsePackages(["pypi:humanize", "pypi:python-dateutil"]);
  assert(
    refused(() =>
      admitPackages(allowlist, ["humanize", "Python_Dateutil"].map(declaredPython))
    ) === null,
  );
  const error = refused(() =>
    admitPackages(allowlist, ["humanize", "requests"].map(declaredPython))
  );
  assert(error?.code === "package_not_allowed" && error.package === "pypi:requests");
});

Deno.test("a version on an entry admits only that exact declared text", () => {
  // An auto-loaded import declares no version, so a pinned entry does not
  // admit it; a literal micropip requirement with that text does.
  const allowlist = parsePackages(["pypi:humanize@==4.13.0"]);
  assert(
    refused(() =>
      admitPackages(allowlist, [declaredPython("humanize==4.13.0")])
    ) === null,
  );
  assert(
    refused(() => admitPackages(allowlist, [declaredPython("humanize")]))
      ?.code === "package_not_allowed",
  );
});

Deno.test("the resolved set is checked by name, without the preparer's tooling", () => {
  const resolved = resolvedPython(LOCK);
  assert(
    JSON.stringify(resolved.map((entry) => entry.name)) ===
      '["humanize","python-dateutil"]',
  );
  assert(
    refused(() =>
      admitResolved(parsePackages(["pypi:humanize@==4.13.0", "pypi:python_dateutil"]), resolved)
    ) === null,
  );
  assert(
    refused(() => admitResolved(parsePackages(["pypi:humanize"]), resolved))
      ?.package === "pypi:python-dateutil",
  );
});

Deno.test("a Python author lock fails on a digest or version mismatch", () => {
  checkPythonAuthorLock(LOCK, undefined);
  checkPythonAuthorLock(LOCK, { "humanize@4.13.0": "c".repeat(64) });
  checkPythonAuthorLock(LOCK, { "Python_Dateutil@2.9.0": "D".repeat(64) });
  for (
    const lock of [
      { "humanize@4.13.0": "0".repeat(64) },
      { "humanize@4.12.0": "c".repeat(64) },
      { "requests@2.32.0": "c".repeat(64) },
      {},
    ]
  ) {
    assert(
      refused(() => checkPythonAuthorLock(LOCK, lock)) !== null,
      JSON.stringify(lock),
    );
  }
});

// #3667: the preparers' refusals carry the typed codes the supervisor
// passes through; an invalid lock is not a mismatch.
Deno.test("preparer refusals are typed: package_not_allowed and author_lock_mismatch", async () => {
  const { preparerFailureCode } = await import("./code_packages.mjs");
  const { checkAuthorLock } = await import("./prepare_javascript_code.mjs");
  const notListed = refused(() =>
    admitPackages(parsePackages(["pypi:numpy"]), [declaredPython("requests")])
  );
  assert(preparerFailureCode(notListed) === "package_not_allowed");
  const transitive = refused(() =>
    admitResolved(parsePackages(["pypi:humanize"]), resolvedPython(LOCK))
  );
  assert(preparerFailureCode(transitive) === "package_not_allowed");
  const python = refused(() =>
    checkPythonAuthorLock(LOCK, { "humanize@4.13.0": "0".repeat(64) })
  );
  assert(preparerFailureCode(python) === "author_lock_mismatch");
  const javascript = refused(() =>
    checkAuthorLock(
      { npm: { "is-number@7.0.0": { integrity: "sha512-resolved" } } },
      { "is-number@7.0.0": "sha512-changed" },
    )
  );
  assert(preparerFailureCode(javascript) === "author_lock_mismatch");
  // An invalid lock shape is not a mismatch: it stays generic.
  assert(preparerFailureCode(refused(() => checkPythonAuthorLock(LOCK, {}))) === null);
  assert(preparerFailureCode(new Error("x")) === null);
});

// #3666: the Python mirrors, both or neither, in the worker's key order.
Deno.test("Python mirror registries parse as a pair and name their hosts", async () => {
  const { parsePythonRegistries, PUBLIC_PYTHON_REGISTRIES } = await import(
    "./code_packages.mjs"
  );
  assert(parsePythonRegistries(undefined) === PUBLIC_PYTHON_REGISTRIES);
  const mirror = parsePythonRegistries({
    pyodide: "https://mirror.example/pyodide/v0.29.0/full/",
    pypi: "https://pypi.mirror.example/simple/",
  });
  assert(
    JSON.stringify(mirror) ===
      '{"pyodide":"https://mirror.example/pyodide/v0.29.0/full/","pypi":"https://pypi.mirror.example/simple/","wheelHosts":["pypi.mirror.example"]}',
  );
  const shared = parsePythonRegistries({
    pyodide: "https://mirror.example/pyodide/",
    pypi: "https://mirror.example/pypi/simple/",
  });
  assert(JSON.stringify(shared.wheelHosts) === '["mirror.example"]');
  for (
    const bad of [
      null,
      [],
      {},
      { pypi: "https://pypi.mirror.example/simple/" },
      {
        pypi: "https://pypi.mirror.example/simple/",
        pyodide: "https://mirror.example/",
      },
      { pyodide: "https://mirror.example/", pypi: "https://pypi.org/simple" },
      { pyodide: "https://Mirror.example/", pypi: "https://pypi.mirror.example/" },
    ]
  ) {
    assert(refused(() => parsePythonRegistries(bad)) !== null, JSON.stringify(bad));
  }
});
