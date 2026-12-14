import plugin, {
  contentPath,
  prepareJavaScriptCodePackages,
  validateLock,
  verifyJavaScriptCodePackages,
} from "./prepare_javascript_code.mjs";
import {
  admitResolved,
  parsePackages,
  parseRegistries,
  registryHost,
  resolvedJavaScript,
} from "./code_packages.mjs";

const encoder = new TextEncoder();
const nativeTests = Deno.args.includes("--native");
function assert(value, message = "Assertion failed") {
  if (!value) throw new Error(message);
}
async function rejects(operation) {
  let rejected = false;
  try {
    await operation();
  } catch {
    rejected = true;
  }
  assert(rejected, "Unsafe preparation or reuse succeeded");
}
async function directoryTest(operation) {
  const directory = await Deno.makeTempDir({
    prefix: "elitea-javascript-preparation-test-",
  });
  try {
    await operation(directory);
  } finally {
    await Deno.remove(directory, { recursive: true });
  }
}
function inspect(source, language = "typescript") {
  const diagnostics = Deno.lint.runPlugin(
    plugin,
    language === "typescript" ? "source.ts" : "source.mjs",
    source,
  );
  assert(diagnostics.length === 1, "Native AST inspection marker is missing");
  assert(diagnostics[0].id === "elitea-dependencies/record");
  return JSON.parse(diagnostics[0].message);
}
async function sha256(bytes) {
  return Array.from(
    new Uint8Array(await crypto.subtle.digest("SHA-256", bytes)),
  )
    .map((byte) => byte.toString(16).padStart(2, "0")).join("");
}

Deno.test("native AST extracts static npm and JSR roots, subpaths, ranges, and type imports", () => {
  const record = inspect(`
    import number from 'npm:is-number';
    import type { X } from 'jsr:@std/bytes@^1.0.4';
    export { parse } from 'npm:csv-parse@5.6.0/sync';
    export * from 'npm:is-number';
    type Y = import('npm:@types/node@24.0.0').Buffer;
    import 'node:crypto';
    const marker = '💾 import("https://example.invalid/") deno-lint-ignore';
    // import("npm:unrequested")
    export default number;
  `);
  assert(record.rejected === false);
  assert(
    JSON.stringify(record.requirements) === JSON.stringify([
      "jsr:@std/bytes@^1.0.4",
      "npm:@types/node@24.0.0",
      "npm:csv-parse@5.6.0/sync",
      "npm:is-number",
    ]),
  );
});

Deno.test("native AST rejects dynamic, local, URL, bare, and registry configuration imports", () => {
  for (
    const source of [
      'import("npm:is-number@7.0.0");',
      "import(name);",
      'import("npm:" + name);',
      "import(`npm:${name}`);",
      "const f = () => import(name);",
      'import x = require("npm:is-number@7.0.0");',
      'require("npm:is-number@7.0.0");',
      'import "https://example.invalid/module.ts";',
      'export * from "file:///tmp/module.ts";',
      'import "data:text/javascript,export default 1";',
      'import "./local.mjs";',
      'import "is-number";',
      'import "npm:pkg@https://example.invalid/file.tgz";',
      'import "npm:pkg@1.0.0/../other";',
      'import "jsr:@std/bytes@1.0.4/../../other";',
      '// @deno-types="https://example.invalid/types.d.ts"\nexport default 1;',
      '/// <reference types="https://example.invalid/types.d.ts" />\nexport default 1;',
      "// @jsxImportSource https://example.invalid\nexport default 1;",
      Array.from({ length: 129 }, (_, n) => `import "npm:package-${n}@1.0.0";`)
        .join("\n"),
    ]
  ) assert(inspect(source).rejected === true, "Source policy was bypassed");
});

Deno.test("production CLI fails closed for disabled inspection and syntax errors", async () => {
  for (
    const source of [
      "// deno-lint-ignore-file\nimport(name);",
      "// deno-lint-ignore-file elitea-dependencies/record\nexport default 1;",
      "// deno-lint-ignore elitea-dependencies/record\nimport(name);",
      "/* deno-lint-ignore-file */\nimport(name);",
      "const broken = ;",
      'import "https://example.invalid/module.ts"; export default 1;',
    ]
  ) {
    await directoryTest(async (directory) => {
      await rejects(() => prepareJavaScriptCodePackages(directory, source));
      await rejects(() =>
        Deno.stat(`${directory}/elitea-javascript-bundle.json`)
      );
    });
  }
});

Deno.test("production CLI accepts Unicode and import text only as data without executing source", async () => {
  await directoryTest(async (directory) => {
    const marker = `${directory}/source-executed`;
    const source = `await Deno.writeTextFile(${
      JSON.stringify(marker)
    }, "executed");
      const text = '💾 import("https://example.invalid/") deno-lint-ignore';
      export default text;`;
    const bundle = await prepareJavaScriptCodePackages(directory, source);
    assert(bundle.requirements.length === 0);
    await rejects(() => Deno.stat(marker));
    const reused = await verifyJavaScriptCodePackages(directory, bundle.digest);
    assert(JSON.stringify(reused) === JSON.stringify(bundle));
    await rejects(() => Deno.stat(marker));
  });
});

Deno.test("source, language, deadline, staging, and byte limits reject before native resolution", async () => {
  for (
    const [source, language, options] of [
      ["", "javascript", {}],
      [" ", "typescript", {}],
      ["export default 1;", "python", {}],
      ["\ud800", "javascript", {}],
      ["💾".repeat(65537), "javascript", {}],
      ["export default 1;", "javascript", { timeoutSeconds: 0 }],
      ["export default 1;", "javascript", { timeoutSeconds: 121 }],
      ["export default 1;", "javascript", { timeoutSeconds: 1.5 }],
    ]
  ) {
    await directoryTest(async (directory) => {
      await rejects(() =>
        prepareJavaScriptCodePackages(directory, source, language, options)
      );
      let count = 0;
      for await (const _entry of Deno.readDir(directory)) count++;
      assert(count === 0);
    });
  }
  await directoryTest(async (directory) => {
    await Deno.chmod(directory, 0o755);
    await rejects(() =>
      prepareJavaScriptCodePackages(directory, "export default 1;")
    );
    await Deno.chmod(directory, 0o700);
    await Deno.writeTextFile(`${directory}/partial`, "partial");
    await rejects(() =>
      prepareJavaScriptCodePackages(directory, "export default 1;")
    );
  });
});

Deno.test("reuse rejects tampered bytes, symlinks, unrecorded files, and preparation in place", async () => {
  for (const mutation of ["tamper", "symlink", "extra", "oversize"]) {
    await directoryTest(async (directory) => {
      const bundle = await prepareJavaScriptCodePackages(
        directory,
        "export default 1;",
      );
      await rejects(() =>
        prepareJavaScriptCodePackages(directory, "export default 2;")
      );
      const path = `${directory}/elitea-javascript-dependencies.mjs`;
      if (mutation === "tamper") await Deno.writeTextFile(path, " ");
      if (mutation === "extra") {
        await Deno.writeTextFile(`${directory}/extra`, "extra");
      }
      if (mutation === "oversize") {
        using file = await Deno.open(`${directory}/large`, {
          createNew: true,
          write: true,
        });
        await file.truncate(32 * 1024 * 1024 + 1);
      }
      if (mutation === "symlink") {
        await Deno.rename(path, `${directory}/outside`);
        await Deno.symlink(`${directory}/outside`, path);
      }
      await rejects(() =>
        verifyJavaScriptCodePackages(directory, bundle.digest)
      );
    });
  }
});

Deno.test("reuse rejects unsafe hydration metadata even when its content root is recomputed", async () => {
  for (
    const name of [
      "deno-cache/npm/../../escape",
      "/absolute",
      "deno-cache/npm/link",
      "../escape",
    ]
  ) {
    await directoryTest(async (directory) => {
      const bundle = await prepareJavaScriptCodePackages(
        directory,
        "export default 1;",
      );
      bundle.files[0].name = name;
      const content = {
        revision: bundle.revision,
        runtime: bundle.runtime,
        requirements: bundle.requirements,
        files: bundle.files,
      };
      bundle.digest = await sha256(encoder.encode(JSON.stringify(content)));
      await Deno.writeTextFile(
        `${directory}/elitea-javascript-bundle.json`,
        JSON.stringify(bundle),
      );
      await rejects(() =>
        verifyJavaScriptCodePackages(directory, bundle.digest)
      );
    });
  }
});

Deno.test("job capacity bounds concurrent native children", async () => {
  const directories = await Promise.all(
    Array.from(
      { length: 3 },
      () => Deno.makeTempDir({ prefix: "elitea-javascript-capacity-test-" }),
    ),
  );
  try {
    const operations = directories.map((directory) =>
      prepareJavaScriptCodePackages(directory, "export default 1;")
    );
    const results = await Promise.allSettled(operations);
    assert(
      results.filter((result) => result.status === "fulfilled").length === 2,
    );
    assert(
      results[2].status === "rejected" &&
        results[2].reason.message.includes("capacity"),
    );
  } finally {
    for (const directory of directories) {
      await Deno.remove(directory, { recursive: true });
    }
  }
});

async function nativeRun(directory, args) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), 10000);
  try {
    return await new Deno.Command(Deno.execPath(), {
      args,
      cwd: directory,
      clearEnv: true,
      env: {
        DENO_DIR: `${directory}/deno-cache`,
        DENO_NO_UPDATE_CHECK: "1",
        NO_COLOR: "1",
      },
      signal: controller.signal,
    }).output();
  } finally {
    clearTimeout(timer);
  }
}

Deno.test({
  name:
    "native npm and JSR packages absent from the image profile prepare and execute offline",
  ignore: !nativeTests,
  async fn() {
    await directoryTest(async (directory) => {
      const profile = JSON.parse(
        await Deno.readTextFile(
          new URL("./javascript-packages.json", import.meta.url),
        ),
      );
      assert(
        !profile.some((value) =>
          value.startsWith("npm:is-number") ||
          value.startsWith("jsr:@std/bytes")
        ),
      );
      const source = `
        import isNumber from "npm:is-number@^7.0.0";
        import {concat} from "jsr:@std/bytes@1.0.4/concat";
        await Deno.writeTextFile(${
        JSON.stringify(`${directory}/executed`)
      }, "executed");
        const result: boolean = isNumber(concat([new Uint8Array([4,2])])[0]);
        console.log(JSON.stringify({result}));
        export default result;
      `;
      const empty = await Deno.makeTempDir({
        prefix: "elitea-javascript-cold-test-",
      });
      try {
        await Deno.writeTextFile(`${empty}/source.ts`, source);
        const miss = await nativeRun(empty, [
          "test",
          "--no-run",
          "--no-check",
          "--no-config",
          "--no-lock",
          "--cached-only",
          "--node-modules-dir=none",
          `${empty}/source.ts`,
        ]);
        assert(
          miss.code !== 0,
          "Package graph unexpectedly existed in the private cache",
        );
      } finally {
        await Deno.remove(empty, { recursive: true });
      }
      const bundle = await prepareJavaScriptCodePackages(
        directory,
        source,
        "typescript",
        { timeoutSeconds: 60 },
      );
      await rejects(() => Deno.stat(`${directory}/executed`));
      assert(bundle.requirements.length === 2);
      const lock = JSON.parse(
        await Deno.readTextFile(`${directory}/elitea-javascript-lock.json`),
      );
      assert(lock.npm["is-number@7.0.0"].integrity.startsWith("sha512-"));
      assert(lock.jsr["@std/bytes@1.0.4"].integrity.length === 64);
      const reuse = await verifyJavaScriptCodePackages(
        directory,
        bundle.digest,
      );
      assert(reuse.digest === bundle.digest);
      await rejects(() => Deno.stat(`${directory}/executed`));
      const execution = await Deno.makeTempDir({
        prefix: "elitea-javascript-execution-test-",
      });
      try {
        // This separate probe intentionally executes source only after preparation checks.
        await Deno.writeTextFile(
          `${execution}/source.ts`,
          source.replace("const result: boolean", "const result"),
        );
        const output = await nativeRun(directory, [
          "run",
          "--no-config",
          "--no-prompt",
          "--cached-only",
          "--frozen",
          "--node-modules-dir=none",
          "--deny-net",
          "--allow-write=" + `${directory}/executed`,
          "--lock=" + `${directory}/elitea-javascript-lock.json`,
          `${execution}/source.ts`,
        ]);
        assert(output.code === 0, new TextDecoder().decode(output.stderr));
        assert(
          JSON.parse(new TextDecoder().decode(output.stdout)).result === true,
        );
      } finally {
        await Deno.remove(execution, { recursive: true });
      }
    });
  },
});

Deno.test({
  name: "native preparation leaves npm lifecycle scripts unexecuted",
  ignore: !nativeTests,
  async fn() {
    await directoryTest(async (directory) => {
      const bundle = await prepareJavaScriptCodePackages(
        directory,
        'import esbuild from "npm:esbuild@0.25.10"; export default esbuild;',
        "javascript",
        { timeoutSeconds: 60 },
      );
      const packageDirectory =
        `${directory}/deno-cache/npm/registry.npmjs.org/esbuild/0.25.10`;
      const manifest = JSON.parse(
        await Deno.readTextFile(`${packageDirectory}/package.json`),
      );
      assert(manifest.scripts.postinstall === "node install.js");
      // The native postinstall replaces this JavaScript launcher with its executable.
      const launcher = await Deno.readTextFile(
        `${packageDirectory}/bin/esbuild`,
      );
      assert(launcher.startsWith("#!/usr/bin/env node\n"));
      assert(launcher.includes('"use strict"'));
      assert(!(await Deno.lstat(`${directory}/deno-cache/npm`)).isSymlink);
      assert(
        (await verifyJavaScriptCodePackages(directory, bundle.digest))
          .digest === bundle.digest,
      );
    });
  },
});

Deno.test({
  name:
    "an allowlist refuses an unlisted import before any registry is reached (#2969)",
  async fn() {
    await directoryTest(async (directory) => {
      let refused;
      try {
        await prepareJavaScriptCodePackages(
          directory,
          'import x from "npm:left-pad@1.3.0"; export default x;',
          "javascript",
          {
            timeoutSeconds: 30,
            packages: ["npm:is-number", "jsr:@std/bytes@1.0.4"],
          },
        );
      } catch (error) {
        refused = error;
      }
      assert(refused?.code === "package_not_allowed", String(refused));
      assert(refused.package === "npm:left-pad@1.3.0");
      // The refusal came before `deno cache`: no lock and no npm content.
      await rejects(() =>
        Deno.stat(`${directory}/elitea-javascript-lock.json`)
      );
      await rejects(() =>
        Deno.stat(`${directory}/deno-cache/npm/registry.npmjs.org/left-pad`)
      );
    });
  },
});

Deno.test({
  name:
    "an allowlist entry with a spec admits only that exact declared text (#2969)",
  async fn() {
    for (
      const [source, admitted] of [
        ['import "jsr:@std/bytes@^1.0.4";', false],
        ['import "npm:is-number@7.0.0";', false],
      ]
    ) {
      await directoryTest(async (directory) => {
        let error;
        try {
          await prepareJavaScriptCodePackages(directory, source, "javascript", {
            timeoutSeconds: 30,
            packages: ["jsr:@std/bytes@1.0.4", "npm:is-number@^7.0.0"],
          });
        } catch (caught) {
          error = caught;
        }
        assert((error?.code === "package_not_allowed") === !admitted, source);
      });
    }
  },
});

Deno.test("every resolved package, transitive ones too, must be listed by name (#2969)", () => {
  const lock = {
    version: "5",
    npm: { "is-number@7.0.0": {}, "@types/node@20.1.0": {} },
    jsr: { "@std/bytes@1.0.4": {} },
  };
  const resolved = resolvedJavaScript(lock);
  assert(
    JSON.stringify(resolved.map((p) => `${p.ecosystem}:${p.name}`)) ===
      '["npm:is-number","npm:@types/node","jsr:@std/bytes"]',
  );
  // A spec on the entry is for the declaration; a resolved package matches by name.
  admitResolved(
    parsePackages([
      "npm:is-number@^7.0.0",
      "npm:@types/node",
      "jsr:@std/bytes",
    ]),
    resolved,
  );
  admitResolved(null, resolved);
  let refused;
  try {
    admitResolved(parsePackages(["npm:is-number", "jsr:@std/bytes"]), resolved);
  } catch (error) {
    refused = error;
  }
  assert(refused?.code === "package_not_allowed");
  assert(refused.package === "npm:@types/node");
});

Deno.test({
  name: "a hash mismatch in an author lock fails preparation (#2969)",
  ignore: !nativeTests,
  async fn() {
    const source =
      'import isNumber from "npm:is-number@7.0.0"; export default isNumber(1);';
    let integrity;
    await directoryTest(async (directory) => {
      await prepareJavaScriptCodePackages(directory, source, "javascript", {
        timeoutSeconds: 60,
        packages: ["npm:is-number"],
      });
      const lock = JSON.parse(
        await Deno.readTextFile(`${directory}/elitea-javascript-lock.json`),
      );
      integrity = lock.npm["is-number@7.0.0"].integrity;
    });
    // The matching author lock prepares.
    await directoryTest(async (directory) => {
      await prepareJavaScriptCodePackages(directory, source, "javascript", {
        timeoutSeconds: 60,
        authorLock: { "is-number@7.0.0": integrity },
      });
    });
    // A changed hash fails, and so does a pin of a package that did not resolve.
    for (
      const authorLock of [
        { "is-number@7.0.0": "sha512-" + "A".repeat(86) + "==" },
        { "is-number@7.0.1": integrity },
        {},
      ]
    ) {
      await directoryTest(async (directory) => {
        await rejects(() =>
          prepareJavaScriptCodePackages(directory, source, "javascript", {
            timeoutSeconds: 60,
            authorLock,
          })
        );
      });
    }
  },
});

Deno.test("mirror mode: a lock from the mirror host validates, one from the public host does not (#3490)", () => {
  const mirror = parseRegistries({
    npm: "https://npm.mirror.example/repository/npm/",
    jsr: "https://jsr.mirror.example/",
  });
  assert(JSON.stringify(mirror.hosts) ===
    '{"npm":["npm.mirror.example"],"jsr":["jsr.mirror.example"]}');
  const lock = (host) => ({
    version: "5",
    specifiers: { "jsr:@std/bytes@1.0.4": "1.0.4" },
    jsr: { "@std/bytes@1.0.4": { integrity: "a".repeat(64) } },
    remote: { [`https://${host}/@std/bytes/1.0.4/concat.ts`]: "b".repeat(64) },
  });
  validateLock(lock("jsr.mirror.example"), mirror.hosts.jsr);
  let refused = false;
  try {
    validateLock(lock("jsr.io"), mirror.hosts.jsr);
  } catch {
    refused = true;
  }
  assert(refused, "a public-host lock validated in mirror mode");
  // A mirror path segment may hold `~`, as the registry grammar admits.
  const tilde = parseRegistries({ jsr: "https://jsr.mirror.example/~team/jsr/" });
  validateLock({
    version: "5",
    remote: {
      "https://jsr.mirror.example/~team/jsr/@std/bytes/1.0.4/concat.ts": "b".repeat(64),
    },
  }, tilde.hosts.jsr);
  // Without mirror mode the public host stays the only one.
  const open = parseRegistries(undefined);
  validateLock(lock("jsr.io"), open.hosts.jsr);
  refused = false;
  try {
    validateLock(lock("jsr.mirror.example"), open.hosts.jsr);
  } catch {
    refused = true;
  }
  assert(refused, "a mirror-host lock validated without mirror mode");
  // The cache layout follows the same hosts.
  const digest = "c".repeat(64);
  assert(contentPath(`deno-cache/remote/https/jsr.mirror.example/${digest}`, mirror.hosts));
  assert(contentPath("deno-cache/npm/npm.mirror.example/repository/npm/x/registry.json", mirror.hosts));
  assert(!contentPath(`deno-cache/remote/https/jsr.io/${digest}`, mirror.hosts));
  assert(!contentPath("deno-cache/npm/registry.npmjs.org/x/registry.json", mirror.hosts));
  assert(contentPath("deno-cache/npm/registry.npmjs.org/x/registry.json"));
  assert(contentPath("elitea-javascript-registries.json", mirror.hosts));
});

Deno.test("mirror registries take only https URLs on a DNS host (#3490)", () => {
  assert(registryHost("https://registry.internal/api/npm/npm-remote/") === "registry.internal");
  for (
    const url of [
      "http://npm.mirror.example/",
      "https://npm.mirror.example",
      "https://npm.mirror.example:8443/",
      "https://user:secret@npm.mirror.example/",
      "https://10.0.0.1/",
      "https://NPM.mirror.example/",
      "https://npm.mirror.example/a/../",
      "https://npm.mirror.example//",
      "sparse+https://npm.mirror.example/",
    ]
  ) assert(registryHost(url) === null, url);
  for (
    const registries of [
      null,
      [],
      { crates: "sparse+https://crates.mirror.example/" },
      { npm: "http://npm.mirror.example/" },
    ]
  ) {
    let refused = false;
    try {
      parseRegistries(registries);
    } catch {
      refused = true;
    }
    assert(refused, JSON.stringify(registries));
  }
  // Mirror mode with no npm or JSR mirror: no host at all.
  assert(JSON.stringify(parseRegistries({}).hosts) === '{"npm":[],"jsr":[]}');
});
