import assert from "node:assert/strict";
import { test } from "node:test";
import { missingFromPack, relativeImports } from "./check-packed.mjs";

test("relativeImports: static, type, export-from, dynamic and bare imports; packages are not listed", () => {
  const text = [
    'import { a } from "./a.ts";',
    'import type { B } from "./core/b.ts";',
    'export * from "./c.ts";',
    'import "./side.ts";',
    'const d = await import("./d.ts");',
    'import { x } from "node:fs";',
    'import { y } from "typebox";',
  ].join("\n");
  assert.deepEqual(relativeImports(text).sort(), ["./a.ts", "./c.ts", "./core/b.ts", "./d.ts", "./side.ts"]);
});

test("missingFromPack: follows imports through directories and names a file the package lacks", () => {
  const files = { "index.ts": 'import "./src/a.ts";', "src/a.ts": 'import { b } from "./core/b.ts";', "src/core/b.ts": 'import { c } from "./c.ts";', "src/core/c.ts": "" };
  const read = (f) => files[f];
  assert.deepEqual(missingFromPack({ entries: ["index.ts"], packed: Object.keys(files), read }), []);
  const without = Object.keys(files).filter((f) => f !== "src/core/c.ts");
  assert.deepEqual(missingFromPack({ entries: ["index.ts"], packed: without, read }), ["src/core/c.ts is reached but not in the package"]);
});
