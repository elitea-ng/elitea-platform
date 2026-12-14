// Trusted image and on-demand preparation. Never execute user source here.
import { loadPyodide } from "npm:pyodide@0.29.0";
import { materializeWheels } from "./python_wheels.mjs";

export async function preparePythonPackages(
  packageCacheDir,
  requirements = [],
  {
    requireExactVersions = true,
    interpreter,
    // #3666: micropip's index URLs (the PyPI mirror in mirror mode; absent
    // for micropip's default, PyPI), and the hosts a frozen wheel may come
    // from.
    indexUrls,
    wheelHosts,
    // #3666: the Pyodide distribution mirror, for the verification
    // interpreter too (absent for the public distribution).
    packageBaseUrl,
  } = {},
) {
  if (
    !Array.isArray(requirements) || requirements.length > 128 ||
    requirements.some((entry) =>
      typeof entry !== "string" || entry.length === 0 || entry.length > 256 ||
      !/^[\x20-\x7e]+$/.test(entry)
    )
  ) {
    throw new Error(
      "Python package profile must contain at most 128 bounded ASCII requirements",
    );
  }
  await Deno.mkdir(packageCacheDir, { recursive: true });
  const python = interpreter ?? await loadPyodide({ packageCacheDir });
  await python.loadPackage(["micropip", "packaging"]);
  python.globals.set("_elitea_requirements_json", JSON.stringify(requirements));
  python.globals.set("_elitea_require_exact_versions", requireExactVersions);
  python.globals.set(
    "_elitea_index_urls_json",
    JSON.stringify(indexUrls ?? null),
  );
  const frozen = await python.runPythonAsync(`
import json
import micropip
from packaging.requirements import Requirement
requirements = json.loads(_elitea_requirements_json)
for raw in requirements:
    requirement = Requirement(raw)
    pins = list(requirement.specifier)
    if requirement.url or requirement.marker:
        raise ValueError('Package preparation requires registry names without URLs or markers')
    if (_elitea_require_exact_versions and (len(pins) != 1
        or pins[0].operator != '==' or '*' in pins[0].version)):
        raise ValueError('Package profiles require exact versions without URLs or markers')
index_urls = json.loads(_elitea_index_urls_json)
if index_urls is None:
    await micropip.install(requirements)
else:
    await micropip.install(requirements, index_urls=index_urls)
micropip.freeze()
`);
  // Reuse the native lock format, including resolved transitive dependencies.
  // Loading through a fresh interpreter populates Pyodide's wheel cache, unlike
  // micropip installation alone, which only populates its virtual filesystem.
  const lockPath = `${packageCacheDir}/elitea-python-lock.json`;
  const lock = JSON.parse(frozen);
  const packages = JSON.parse(
    python.runPython("json.dumps(list(micropip.list()))"),
  );
  // freeze() also retains the complete upstream catalogue. Only the installed
  // closure belongs to this approved offline profile.
  lock.packages = Object.fromEntries(
    packages.map((name) => [name, lock.packages[name]]),
  );
  await materializeWheels(lock, packageCacheDir, wheelHosts);
  await Deno.writeTextFile(lockPath, JSON.stringify(lock));
  const cached = await loadPyodide({
    packageCacheDir,
    lockFileURL: lockPath,
    ...(packageBaseUrl ? { packageBaseUrl } : {}),
  });
  await cached.loadPackage(packages);
  if (packages.some((name) => !Object.hasOwn(cached.loadedPackages, name))) {
    throw new Error("Prepared Python package set is incomplete");
  }
  return lock;
}

if (import.meta.main) {
  const [cache = "/opt/elitea-wheels", profile] = Deno.args;
  const requirements = profile
    ? JSON.parse(await Deno.readTextFile(profile))
    : [];
  await preparePythonPackages(cache, requirements);
}
