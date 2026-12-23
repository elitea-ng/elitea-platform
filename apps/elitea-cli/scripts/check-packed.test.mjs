import assert from "node:assert/strict";
import { test } from "node:test";
import { missingFromPack, relativeImports, unwanted } from "./check-packed.mjs";

test("relative imports are found in every form", () => {
  const text = `import "./a.js";\nimport { x } from "./b.js";\nexport * from "./c.js";\nconst d = await import("./d.js");\nimport fs from "node:fs";`;
  assert.deepEqual(relativeImports(text), ["./a.js", "./b.js", "./c.js", "./d.js"]);
});

test("a file that is reached but not packed is a problem; a packed closure is not", () => {
  const files = { "dist/cli.js": 'import "./main.js";', "dist/main.js": 'import "./core/x.js";', "dist/core/x.js": "" };
  const read = (f) => files[f];
  assert.deepEqual(missingFromPack({ entries: ["dist/cli.js"], packed: Object.keys(files), read }), []);
  assert.deepEqual(missingFromPack({ entries: ["dist/cli.js"], packed: ["dist/cli.js", "dist/main.js"], read }), ["dist/core/x.js is reached but not in the package"]);
});

test("sources, tests and credential-like files must not ship", () => {
  assert.deepEqual(unwanted(["dist/cli.js", "bin/elitea.mjs", "README.md"]), []);
  assert.deepEqual(unwanted(["src/main.ts", "tests/a.test.ts", ".env", "dist/session.json", "x/key.pem"]).length, 5);
});
